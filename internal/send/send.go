// Package send brings entries to mail addresses and webhooks, and tries again until they arrive.
package send

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/umpty/formbox/internal/guard"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/store"
)

const (
	mailsAtOnce  = 4
	hooksAtOnce  = 8
	hookTime     = 15 * time.Second
	stopTime     = 5 * time.Second
	recheck      = time.Minute
	afterTrouble = 5 * time.Second
	answerBytes  = 4 << 10
	spread       = 5
	longestWait  = 24 * time.Hour
)

var errStatus = errors.New("not taken")

// waits lists the time after each attempt that failed. One more attempt follows the last of them. Together they are
// about three days, so that a mail server may be down for a weekend.
func waits() []time.Duration {
	return []time.Duration{
		time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 12 * time.Hour, 20 * time.Hour, longestWait,
	}
}

// Attempts is how often something is tried before it counts as failed.
func Attempts() int { return len(waits()) + 1 }

// Options are what the sender needs to know.
type Options struct {
	// Page is the address of the pages, which mails link to.
	Page string
	// Server takes the mail. It is nil when none is set.
	Server *mail.Server
	Log    *slog.Logger
	Now    func() time.Time
}

// Sender empties the queue.
type Sender struct {
	store   *store.Store
	options *Options
	clients map[guard.Reach]*http.Client

	mutex sync.Mutex
	// talking are the mails on their way, with when they began.
	talking map[*store.Delivery]time.Time
}

// New makes a sender.
func New(storage *store.Store, options *Options) *Sender {
	return &Sender{store: storage, options: options, talking: map[*store.Delivery]time.Time{}, clients: map[guard.Reach]*http.Client{
		guard.Public: client(guard.Public), guard.Internal: client(guard.Internal),
	}}
}

func client(reach guard.Reach) *http.Client {
	return &http.Client{
		Timeout: hookTime,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			// A proxy from the environment would connect in our place, and nobody would check where to.
			Proxy:                  nil,
			DialContext:            guard.Dialer(reach).DialContext,
			ForceAttemptHTTP2:      true,
			DisableKeepAlives:      true,
			TLSHandshakeTimeout:    hookTime,
			MaxResponseHeaderBytes: answerBytes,
		},
	}
}

// Run works until the context ends. What is on its way then gets a few seconds to arrive.
func (s *Sender) Run(ctx context.Context) {
	var queues sync.WaitGroup

	queues.Go(func() { s.work(ctx, store.Mail, mailsAtOnce, s.mail) })
	queues.Go(func() { s.work(ctx, store.Hook, hooksAtOnce, s.hook) })
	queues.Wait()
}

type attempt func(ctx context.Context, delivery *store.Delivery) error

// queue is what is on its way of one kind of delivery.
type queue struct {
	kind   string
	atOnce int
	do     attempt
	// running are the forms that have something on its way.
	running map[int64]bool
	ended   chan int64
	calls   sync.WaitGroup
}

// work sends one kind of delivery. Each form has one on its way at most, so that a slow target only holds up its own form.
func (s *Sender) work(ctx context.Context, kind string, atOnce int, do attempt) {
	queue := &queue{kind: kind, atOnce: atOnce, do: do, running: map[int64]bool{}, ended: make(chan int64, atOnce)}
	calling, cut := context.WithCancel(context.WithoutCancel(ctx))

	defer cut()
	defer queue.calls.Wait()
	defer time.AfterFunc(stopTime, cut)

	for {
		queued := s.store.Queued.Next()
		timer := time.NewTimer(s.start(ctx, calling, queue))

		select {
		case <-ctx.Done():
			timer.Stop()

			return
		case form := <-queue.ended:
			delete(queue.running, form)
		case <-queued:
		case <-timer.C:
		}

		timer.Stop()
	}
}

// start sends what is due and has a place, and tells when to look again.
func (s *Sender) start(ctx, calling context.Context, queue *queue) time.Duration {
	due, next, err := s.store.Due(ctx, queue.kind)
	if err != nil {
		if ctx.Err() == nil {
			s.options.Log.Error("the queue is not read", "kind", queue.kind, "error", err)
		}

		return afterTrouble
	}

	for index := range due {
		one := &due[index]
		if len(queue.running) >= queue.atOnce || queue.running[one.FormID] {
			continue
		}

		queue.running[one.FormID] = true

		queue.calls.Go(func() {
			s.attempt(calling, one, queue.do)

			queue.ended <- one.FormID
		})
	}

	if next.IsZero() {
		return recheck
	}

	return min(recheck, max(next.Sub(s.options.Now()), 0))
}

func (s *Sender) attempt(ctx context.Context, delivery *store.Delivery, do attempt) {
	err := do(ctx, delivery)
	if errors.Is(err, store.ErrNotFound) {
		// It was deleted, or is no longer to be sent.
		return
	}

	if err != nil && ctx.Err() != nil {
		// The server stops. The attempt does not count.
		return
	}

	result := s.plan(delivery.Attempts, err)

	if err != nil {
		s.options.Log.Warn("an entry is not sent", "form", delivery.FormID, "delivery", delivery.UID, "kind", delivery.Kind,
			"attempt", delivery.Attempts+1, "last", result.Next == nil, "error", result.Error)
	}

	s.settle(ctx, delivery, result)
}

// settle writes down how an attempt went, however long the disk is full. Otherwise the same mail would go out again
// and again.
func (s *Sender) settle(ctx context.Context, delivery *store.Delivery, result store.Result) {
	for {
		err := s.store.Settle(context.WithoutCancel(ctx), delivery.ID, result)
		if err == nil {
			return
		}

		s.options.Log.Error("the result of an attempt is not written down", "delivery", delivery.UID, "error", err)

		select {
		case <-ctx.Done():
			return
		case <-time.After(afterTrouble):
		}
	}
}

func (s *Sender) plan(attempts int, err error) store.Result {
	if err == nil {
		return store.Result{}
	}

	result := store.Result{Error: reason(err)}

	if attempts < len(waits()) {
		wait := waits()[attempts]
		next := s.options.Now().Add(wait + rand.N(wait/spread)) //nolint:gosec // it only spreads what failed together
		result.Next = &next
	}

	return result
}

// reason leaves out the address of a webhook, which can hold a secret.
func reason(err error) string {
	if failure, ok := errors.AsType[*url.Error](err); ok {
		err = failure.Err
	}

	const longest = 500

	text := err.Error()

	return text[:min(len(text), longest)]
}

func (s *Sender) mail(ctx context.Context, delivery *store.Delivery) error {
	owner, err := s.store.Form(ctx, delivery.FormID)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if delivery.Summary != nil {
		return s.talk(ctx, delivery, s.summaryOf(&owner, delivery))
	}

	entry, err := s.store.EntryOf(ctx, delivery)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return s.talk(ctx, delivery, s.mailOf(&owner, &entry, delivery))
}

// Unanswered tells for how long the mail server has been busy with a mail. One that takes a mail and says nothing more
// would only be noticed when the time for it is over.
func (s *Sender) Unanswered() time.Duration {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	var longest time.Duration
	for _, began := range s.talking {
		longest = max(longest, time.Since(began))
	}

	return longest
}

func (s *Sender) talk(ctx context.Context, delivery *store.Delivery, message *mail.Message) error {
	s.mutex.Lock()
	s.talking[delivery] = time.Now()
	s.mutex.Unlock()

	defer func() {
		s.mutex.Lock()
		defer s.mutex.Unlock()

		delete(s.talking, delivery)
	}()

	return s.options.Server.Send(ctx, message) //nolint:wrapcheck // the mail says what it was doing
}

// Test sends a mail that says nothing, to see whether mail arrives.
func (s *Sender) Test(ctx context.Context, recipient, id string) error {
	return s.options.Server.Send(ctx, &mail.Message{ //nolint:wrapcheck // the mail says what it was doing
		ID: id, To: recipient, Subject: "formbox: test", Text: s.options.Page + "\n", Date: s.options.Now(),
	})
}

func (s *Sender) hook(ctx context.Context, delivery *store.Delivery) error {
	owner, err := s.store.Form(ctx, delivery.FormID)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	entry, err := s.store.EntryOf(ctx, delivery)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	body, err := Payload(s.options.Page, owner.Key, owner.Name, &entry)
	if err != nil {
		return err
	}

	at := strconv.FormatInt(s.options.Now().Unix(), 10)

	signature, err := Sign(owner.HookSecret, delivery.UID, at, body)
	if err != nil {
		return err
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, delivery.Target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("webhook: %w", err)
	}

	for name, value := range map[string]string{
		"Content-Type": "application/json", "User-Agent": "formbox",
		"Webhook-Id": delivery.UID, "Webhook-Timestamp": at, "Webhook-Signature": signature,
	} {
		request.Header.Set(name, value)
	}

	reach := guard.Public
	if owner.HookInternal {
		reach = guard.Internal
	}

	return s.call(reach, request)
}

func (s *Sender) call(reach guard.Reach, request *http.Request) error {
	response, err := s.clients[reach].Do(request)
	if err != nil {
		return err //nolint:wrapcheck // reason looks into it
	}

	_, reading := io.Copy(io.Discard, io.LimitReader(response.Body, answerBytes))
	if err := errors.Join(reading, response.Body.Close()); err != nil {
		s.options.Log.Debug("the answer of a webhook is cut off", "error", err)
	}

	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%w: %d %s", errStatus, response.StatusCode, http.StatusText(response.StatusCode))
	}

	return nil
}
