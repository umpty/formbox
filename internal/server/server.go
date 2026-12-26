// Package server puts the parts together, starts them and stops them in order.
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/umpty/formbox/internal/door"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/post"
	"github.com/umpty/formbox/internal/send"
	"github.com/umpty/formbox/internal/share"
	"github.com/umpty/formbox/internal/store"
	"github.com/umpty/formbox/internal/web"
)

const (
	headTime   = 10 * time.Second
	idleTime   = 60 * time.Second
	writeTime  = 60 * time.Second
	stopTime   = 8 * time.Second
	readyTime  = 2 * time.Second
	headBytes  = 16 << 10
	pageTime   = 10 * time.Second
	restTime   = time.Second
	pageBytes  = 256 << 10
	pageShare  = 8
	codeLength = 12
	pageMemory = 16 << 20
	bodyMemory = 128 << 20
	bodyTime   = 60 * time.Second
	bodySpeed  = 32 << 10
	bodyShare  = 4
	graceTime  = time.Second
	// formShare is the part of the places and of the memory for entries that one form gets.
	formShare = 2
	busy      = "too many visitors, try again later"
)

// Server is a running formbox.
type Server struct {
	settings *Settings
	version  string
	log      *slog.Logger
	notes    io.Writer
	now      func() time.Time

	store  *store.Store
	post   *post.Post
	sender *send.Sender
	web    *web.Web

	draining chan struct{}
}

// Run serves until the context ends. Notes for the person who starts it go to the writer.
func Run(ctx context.Context, settings *Settings, version string, log *slog.Logger, notes io.Writer) error {
	server := &Server{
		settings: settings, version: version, log: log, notes: notes, now: time.Now, draining: make(chan struct{}),
	}

	opened, err := store.Open(ctx, store.Options{
		Directory: settings.Data, MaxStorage: settings.MaxStorage, MinFree: settings.MinFree, Now: server.now,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", settings.Data, err)
	}

	server.store = opened

	return errors.Join(server.run(ctx), opened.Close())
}

func (s *Server) run(ctx context.Context) error {
	code, err := s.setupCode(ctx)
	if err != nil {
		return err
	}

	var config net.ListenConfig

	listener, err := config.Listen(ctx, "tcp", s.settings.Listen)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}

	s.settings.Public = withPort(s.settings.Public, listener)

	if err := s.assemble(code); err != nil {
		return errors.Join(err, listener.Close())
	}

	s.greet(code, listener)

	return s.serve(ctx, s.server(listener, s.route(s.health(s.orderly(s.web.Knows, s.web)))))
}

func (s *Server) assemble(code string) error {
	var mailer *mail.Server
	if s.settings.Mail.Host != "" {
		mailer = &s.settings.Mail
	}

	address := strings.TrimSuffix(s.settings.Public.String(), "/")
	s.sender = send.New(s.store, &send.Options{Page: address, Server: mailer, Log: s.log, Now: s.now})

	pages, err := web.New(s.store, &web.Options{
		URL: s.settings.Public, Version: s.version, SetupCode: code, Log: s.log, Now: s.now, Mail: mailer, Test: s.sender.Test,
		Upload: s.settings.MaxUpload, Blind: func() bool { return s.settings.Public.Scheme == secureScheme && s.post.Blind() },
	})
	if err != nil {
		return fmt.Errorf("pages: %w", err)
	}

	s.web = pages
	s.post, err = post.New(s.store, &post.Options{
		Limits: post.Limits{Upload: s.settings.MaxUpload, Rate: s.settings.Rate, Share: s.bodies()},
		Public: address, Tokens: pages.Asset("tokens.css"), Style: pages.Asset("style.css"), Log: s.log, Now: s.now,
	})
	if err != nil {
		return fmt.Errorf("answers: %w", err)
	}

	return nil
}

// bodies says how much entries may take while they arrive. A form gets a half, which holds the largest entry twice.
func (s *Server) bodies() share.Limits {
	largest := s.settings.MaxUpload + post.TextBytes
	places, memory := max(s.settings.Connections/formShare, formShare), max(bodyMemory, bodyShare*largest)

	return share.Limits{
		Places: places, Each: places / formShare, Memory: memory, EachMemory: memory / formShare,
		Time: bodyTime, Start: pageTime, Speed: bodySpeed, Grace: graceTime,
	}
}

type listening struct {
	server   *http.Server
	listener net.Listener
}

func withPort(address *url.URL, listener net.Listener) *url.URL {
	bound, ok := listener.Addr().(*net.TCPAddr)
	if !ok || address.Port() != "0" {
		return address
	}

	return &url.URL{Scheme: address.Scheme, Host: net.JoinHostPort(address.Hostname(), strconv.Itoa(bound.Port))}
}

func (s *Server) server(listener net.Listener, handler http.Handler) listening {
	return listening{
		listener: door.Listen(listener, s.settings.Connections),
		server: &http.Server{
			Handler:           s.prompt(handler),
			ConnContext:       door.Context,
			ConnState:         door.State,
			ReadHeaderTimeout: headTime,
			WriteTimeout:      writeTime + headTime + writeTime,
			IdleTimeout:       idleTime,
			MaxHeaderBytes:    headBytes,
			ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelDebug),
		},
	}
}

// orderly keeps strangers from holding what others need. Whoever is known has places of his own, and what nobody knows
// has to arrive in seconds and gives its place away when others wait.
func (s *Server) orderly(knows func(*http.Request) bool, next http.Handler) http.Handler {
	known, strangers := s.pageRoom(), s.pageRoom()

	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		room := strangers

		if knows(request) {
			room = known

			door.Claim(request.Context())
		}

		place, err := room.Enter(writer, 0, 0)
		if err != nil {
			turnAway(writer, http.StatusServiceUnavailable, busy)

			return
		}

		defer place.Leave()

		body, err := place.Read(http.MaxBytesReader(writer, request.Body, pageBytes), request.ContentLength, pageBytes)
		if err != nil {
			s.turnAwayFor(writer, err)

			return
		}

		if len(body) > 0 {
			request.Body = io.NopCloser(bytes.NewReader(body))
		}

		next.ServeHTTP(writer, request)
	})
}

func (s *Server) pageRoom() *share.Room {
	places := max(s.settings.Connections/pageShare, 1)

	return share.New(share.Limits{
		Places: places, Each: places, Memory: pageMemory, EachMemory: pageMemory, Time: pageTime, Start: pageTime, Grace: graceTime,
	})
}

func (*Server) turnAwayFor(writer http.ResponseWriter, err error) {
	if _, large := errors.AsType[*http.MaxBytesError](err); large {
		turnAway(writer, http.StatusRequestEntityTooLarge, "too large")

		return
	}

	if errors.Is(err, share.ErrBusy) {
		turnAway(writer, http.StatusServiceUnavailable, busy)

		return
	}

	turnAway(writer, http.StatusRequestTimeout, "the request did not arrive in time")
}

// hurry leaves little time for a body that nobody wants. The HTTP server reads it after the answer.
func hurry(writer http.ResponseWriter) {
	if err := http.NewResponseController(writer).SetReadDeadline(time.Now().Add(restTime)); err != nil {
		writer.Header().Set("Connection", "close")
	}
}

func turnAway(writer http.ResponseWriter, status int, text string) {
	hurry(writer)
	writer.Header().Set("Connection", "close")
	writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	writer.Header().Set("Retry-After", "10")
	writer.WriteHeader(status)
	say(writer, text+"\n")
}

// prompt gives every request a time to arrive, also the rest of a body that nobody wants to read.
// An entry gets more once its form is known.
func (s *Server) prompt(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		defer func() { s.reportPanic(recover()) }()

		if err := http.NewResponseController(writer).SetReadDeadline(time.Now().Add(pageTime)); err != nil {
			s.log.Error("a request has no limit in time", "error", err)
			turnAway(writer, http.StatusServiceUnavailable, "try again later")

			return
		}

		next.ServeHTTP(writer, request)
	})
}

// reportPanic writes down a bug. The HTTP server would do it with the address of the visitor.
func (s *Server) reportPanic(problem any) {
	switch problem {
	case nil:
	case http.ErrAbortHandler:
		panic(http.ErrAbortHandler)
	default:
		s.log.Error("a request ran into a bug", "problem", fmt.Sprint(problem), "stack", string(debug.Stack()))
		panic(http.ErrAbortHandler)
	}
}

// route takes entries out before anything else, because they have limits of their own.
func (s *Server) route(others http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.HasPrefix(request.URL.Path, post.Prefix) {
			s.post.ServeHTTP(writer, request)

			return
		}

		others.ServeHTTP(writer, request)
	})
}

func (s *Server) health(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(writer http.ResponseWriter, _ *http.Request) {
		hurry(writer)
		say(writer, "ok\n")
	})
	mux.HandleFunc("GET /readyz", s.ready)
	mux.Handle("/", next)

	return mux
}

func (s *Server) ready(writer http.ResponseWriter, request *http.Request) {
	hurry(writer)

	ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), readyTime)
	defer cancel()

	fail := func(text string) {
		writer.WriteHeader(http.StatusServiceUnavailable)

		say(writer, text+"\n")
	}

	select {
	case <-s.draining:
		fail("stopping")

		return
	default:
	}

	if err := s.store.Ready(ctx); err != nil {
		s.log.Error("not ready", "error", err)
		fail("the database does not answer")

		return
	}

	usage, err := s.store.Usage(ctx)

	switch {
	case err != nil:
		s.log.Error("not ready", "error", err)
		fail("the size of the storage is not known")
	case usage.Full:
		fail("the storage is full")
	default:
		say(writer, "ok\n")
	}
}

func (s *Server) serve(ctx context.Context, one listening) error {
	background, stop := context.WithCancel(context.WithoutCancel(ctx))
	defer stop()

	var work, accept sync.WaitGroup

	sending, stopSending := context.WithCancel(background)
	defer stopSending()

	work.Go(func() { s.post.Run(background) })
	work.Go(func() { s.sender.Run(sending) })
	work.Go(func() { s.clean(background) })

	failed := make(chan error, 1)

	accept.Go(func() {
		if err := one.server.Serve(one.listener); !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("serve: %w", err)
		}
	})

	var problem error

	select {
	case <-ctx.Done():
	case problem = <-failed:
	}

	close(s.draining)
	stopSending()

	ending, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTime)
	defer cancel()

	if err := one.server.Shutdown(ending); err != nil {
		s.log.Warn("some connections were cut", "error", err)

		problem = errors.Join(problem, one.server.Close())
	}

	accept.Wait()
	stop()
	work.Wait()

	return problem
}

// clean keeps the time and removes what is too old, in small steps, so that entries never wait long for the disk.
func (s *Server) clean(ctx context.Context) {
	ticker := time.NewTicker(s.settings.CleanEvery)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}

		drift, err := s.store.KeepTime(ctx)
		if err != nil && ctx.Err() == nil {
			s.log.Error("the time is not written down", "error", err)
		}

		if drift != 0 {
			s.log.Warn("the clock of the machine was set", "by", drift.String())
		}

		s.cleanAll(ctx)
	}
}

func (s *Server) cleanAll(ctx context.Context) {
	var unsent int64

	for more := true; more && ctx.Err() == nil; {
		cleaned, err := s.store.Clean(ctx)
		if err != nil && ctx.Err() == nil {
			s.log.Error("old entries are not deleted", "error", err)
		}

		unsent += cleaned.Unsent
		more = cleaned.More
	}

	if unsent > 0 {
		s.log.Warn("entries were deleted by age before they were sent or done", "count", unsent)
	}

	if err := s.store.Summarize(ctx); err != nil && ctx.Err() == nil {
		s.log.Error("summaries are not planned", "error", err)
	}
}

// setupCode returns a code that proves that somebody who reads the output of the server chooses the first password.
func (s *Server) setupCode(ctx context.Context) (string, error) {
	password, err := s.store.Password(ctx)
	if err != nil {
		return "", fmt.Errorf("password: %w", err)
	}

	if password != "" {
		return "", nil
	}

	return rand.Text()[:codeLength], nil
}

func (s *Server) greet(code string, listener net.Listener) {
	s.log.Info("listening", "address", listener.Addr().String(), "data", s.settings.Data, "version", s.version)

	if s.settings.Mail.Host == "" {
		s.log.Info("no mail server is set, entries are only on the pages")
	}

	if code == "" {
		return
	}

	say(s.notes, fmt.Sprintf("\nChoose a password at %s/setup\nSetup code: %s\n\n", s.settings.Public, code))
}

func say(writer io.Writer, text string) {
	if _, err := io.WriteString(writer, text); err != nil {
		// Whoever asked is gone, and there is nobody else to tell.
		return
	}
}
