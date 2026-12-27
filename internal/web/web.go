// Package web is the side of the server that only the owner sees.
package web

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/store"
	"github.com/umpty/formbox/internal/visible"
	"github.com/umpty/formbox/internal/visitor"
)

const (
	formBytes = 256 << 10
	// One visitor can guess this often at once, and as often again in that time.
	tries        = 10
	triesTime    = time.Minute
	tooSlow      = 5 * time.Second
	versionBytes = 6
	https        = "https"
	loginPath    = "/login"
	setupPath    = "/setup"
	formsPath    = "/forms"
	entriesPath  = "/entries"
	settingsPath = "/settings"
)

//go:embed pages/*.html
var pages embed.FS

//go:embed static/*
var static embed.FS

// Options are what the pages need to know about the installation.
type Options struct {
	// URL is the address of the server.
	URL *url.URL
	// Version is shown in the settings.
	Version string
	// SetupCode has to be entered to choose the first password.
	SetupCode string
	Log       *slog.Logger
	Now       func() time.Time
	// Mail is the mail server, or nil when none is set. Test sends a mail to see whether it arrives.
	Mail *mail.Server
	Test func(ctx context.Context, recipient, id string) error
	// Upload is the largest size of all files of an entry.
	Upload int64
	// Blind tells whether a proxy hides the visitors.
	Blind func() bool
	// Unanswered tells for how long the mail server has been busy with a mail.
	Unanswered func() time.Duration
}

// Web serves the pages.
type Web struct {
	store   *store.Store
	options *Options
	pages   map[string]*template.Template
	assets  map[string]asset
	handler http.Handler

	// tries is what everybody spends who enters a password or a code.
	tries *visitor.Purse
	// Strangers who guess wait for each other. Somebody who is signed in does not wait for them, and neither does who
	// signed in from the same network before.
	guessing, returning, changing turns
}

type asset struct {
	content []byte
	kind    string
	name    string
}

// New prepares the pages.
func New(storage *store.Store, options *Options) (*Web, error) {
	web := &Web{
		store: storage, options: options,
		pages: map[string]*template.Template{}, assets: map[string]asset{},
		tries: visitor.NewPurse(tries, triesTime),
	}

	if err := web.loadAssets(); err != nil {
		return nil, err
	}

	if err := web.loadPages(); err != nil {
		return nil, err
	}

	web.handler = web.routes()

	return web, nil
}

// Asset returns the path of a file that pages link to.
func (w *Web) Asset(name string) string { return w.assets[name].name }

func (w *Web) loadAssets() error {
	kinds := map[string]string{
		"css": "text/css; charset=utf-8", "js": "text/javascript; charset=utf-8", "svg": "image/svg+xml",
	}

	files, err := fs.ReadDir(static, "static")
	if err != nil {
		return fmt.Errorf("assets: %w", err)
	}

	for _, file := range files {
		content, err := static.ReadFile("static/" + file.Name())
		if err != nil {
			return fmt.Errorf("assets: %w", err)
		}

		sum := sha256.Sum256(content)
		base, extension, _ := strings.Cut(file.Name(), ".")
		name := "/static/" + base + "." + hex.EncodeToString(sum[:versionBytes]) + "." + extension
		w.assets[file.Name()] = asset{content: content, kind: kinds[extension], name: name}
	}

	return nil
}

func (w *Web) loadPages() error {
	functions := template.FuncMap{
		"asset":   w.Asset,
		"size":    size,
		"clock":   clockTime,
		"machine": machineTime,
		"spans":   func(text string) []visible.Span { return visible.Spans(text, "") },
		"value":   func(text string) []visible.Span { return visible.Spans(strings.ReplaceAll(text, "\r\n", "\n"), "\n\t") },
		"plain":   func(text string) string { return visible.Text(text, "") },
		"join":    strings.Join,
	}

	files, err := fs.ReadDir(pages, "pages")
	if err != nil {
		return fmt.Errorf("pages: %w", err)
	}

	for _, file := range files {
		if file.Name() == "layout.html" {
			continue
		}

		page, err := template.New("layout.html").Funcs(functions).ParseFS(pages, "pages/layout.html", "pages/"+file.Name())
		if err != nil {
			return fmt.Errorf("pages: %w", err)
		}

		w.pages[strings.TrimSuffix(file.Name(), ".html")] = page
	}

	return nil
}

func (w *Web) routes() http.Handler {
	owner := http.NewServeMux()

	for pattern, handler := range map[string]func(http.ResponseWriter, *http.Request) error{
		"GET /{$}":                      w.showEntries,
		"GET /entries/{uid}":            w.showEntry,
		"GET /entries/{uid}/files/{id}": w.sendFile,
		"POST /entries":                 w.changeEntries,
		"POST /entries/{uid}/retry":     w.retryEntry,
		"POST /delete":                  w.deleteEntries,
		"GET /export":                   w.export,
		"POST /retry":                   w.retry,
		"GET /forms":                    w.showForms,
		"POST /forms":                   w.saveForm,
		"GET /forms/new":                w.showNewForm,
		"GET /forms/{id}":               w.showForm,
		"POST /forms/{id}":              w.saveForm,
		"GET /forms/{id}/delete":        w.showDeleteForm,
		"POST /forms/{id}/delete":       w.deleteForm,
		"POST /forms/{id}/refused":      w.forgetRefusals,
		"POST /forms/{id}/secret":       w.newSecret,
		"GET /settings":                 w.showSettings,
		"POST /settings/password":       w.changePassword,
		"POST /settings/mail":           w.testMail,
		"POST /logout":                  w.logout,
	} {
		owner.HandleFunc(pattern, w.handle(handler))
	}

	owner.HandleFunc("/", w.handle(func(http.ResponseWriter, *http.Request) error { return store.ErrNotFound }))

	open := http.NewServeMux()
	open.HandleFunc("GET /setup", w.handle(w.showSetup))
	open.HandleFunc("POST /setup", w.handle(w.setup))
	open.HandleFunc("GET /login", w.handle(w.showLogin))
	open.HandleFunc("POST /login", w.handle(w.login))
	open.HandleFunc("GET /static/{name}", w.serveAsset)
	open.Handle("/", w.signedIn(owner))

	protection := http.NewCrossOriginProtection()
	protection.SetDenyHandler(w.handle(func(writer http.ResponseWriter, request *http.Request) error {
		return w.problem(writer, request, http.StatusForbidden, "The form was sent from another site")
	}))

	return w.headers(w.onlyHere(protection.Handler(open)))
}

// ServeHTTP serves the pages.
func (w *Web) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	w.handler.ServeHTTP(writer, request)
}

func (w *Web) headers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		header := writer.Header()
		header.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; "+
			"form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		header.Set("Cross-Origin-Opener-Policy", "same-origin")
		header.Set("Cross-Origin-Resource-Policy", "same-origin")
		header.Set("Permissions-Policy", "camera=(), geolocation=(), microphone=(), payment=(), usb=()")
		header.Set("Cache-Control", "no-store")

		if w.options.URL.Scheme == https {
			header.Set("Strict-Transport-Security", "max-age=63072000")
		}

		next.ServeHTTP(writer, request)
	})
}

// onlyHere refuses other host names. A foreign name that points to this address could otherwise read the pages
// in the browser of the owner.
func (w *Web) onlyHere(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if !sameHost(w.options.URL, request.Host) {
			writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
			writer.WriteHeader(http.StatusMisdirectedRequest)

			say(writer, "This host name is not the one in FORMBOX_URL.\n")

			return
		}

		next.ServeHTTP(writer, request)
	})
}

func sameHost(own *url.URL, host string) bool {
	if strings.EqualFold(own.Host, host) {
		return true
	}

	asked := url.URL{Scheme: own.Scheme, Host: host}

	return port(own) == port(&asked) && (strings.EqualFold(own.Hostname(), asked.Hostname()) || isLoopback(own.Hostname()) && isLoopback(asked.Hostname()))
}

func port(address *url.URL) string {
	switch {
	case address.Port() != "":
		return address.Port()
	case address.Scheme == https:
		return "443"
	default:
		return "80"
	}
}

func isLoopback(host string) bool {
	address := net.ParseIP(host)

	return strings.EqualFold(host, "localhost") || address != nil && address.IsLoopback()
}

func (w *Web) serveAsset(writer http.ResponseWriter, request *http.Request) {
	for _, one := range w.assets {
		if one.name == request.URL.Path {
			writer.Header().Set("Content-Type", one.kind)
			writer.Header().Set("Cache-Control", "public, max-age=31536000, immutable")

			say(writer, string(one.content))

			return
		}
	}

	http.NotFound(writer, request)
}

// handle turns errors into pages.
func (w *Web) handle(do func(http.ResponseWriter, *http.Request) error) http.HandlerFunc {
	return func(writer http.ResponseWriter, request *http.Request) {
		request.Body = http.MaxBytesReader(writer, request.Body, formBytes)

		err := do(writer, request)

		switch {
		case err == nil, errors.Is(err, context.Canceled):
		case errors.Is(err, store.ErrNotFound):
			err = w.problem(writer, request, http.StatusNotFound, "Not found")
		case errors.Is(err, store.ErrFull):
			w.options.Log.Error("a page failed", "error", err)
			err = w.problem(writer, request, http.StatusServiceUnavailable, "The disk is full")
		default:
			w.options.Log.Error("a page failed", "error", err)
			err = w.problem(writer, request, http.StatusInternalServerError, "That did not work")
		}

		if err != nil && !errors.Is(err, context.Canceled) {
			w.options.Log.Error("a page is not shown", "error", err)
		}
	}
}

func (w *Web) problem(writer http.ResponseWriter, request *http.Request, status int, text string) error {
	return w.showStatus(writer, request, status, "problem", &page{Title: text})
}

type page struct {
	Title string
	// Section marks the part of the navigation. Nothing means that nobody is signed in.
	Section string
	Public  string
	Trouble []store.Trouble
	Usage   store.Usage
	// Slow is for how many seconds the mail server has said nothing, when that is too long.
	Slow int
	Data any
}

func (w *Web) show(writer http.ResponseWriter, request *http.Request, name string, content *page) error {
	return w.showStatus(writer, request, http.StatusOK, name, content)
}

func (w *Web) showStatus(writer http.ResponseWriter, request *http.Request, status int, name string, content *page) error {
	content.Public = strings.TrimSuffix(w.options.URL.String(), "/")

	if content.Section != "" {
		trouble, err := w.store.Trouble(request.Context())
		if err != nil {
			return err //nolint:wrapcheck // the storage says what it was doing
		}

		usage, err := w.store.Usage(request.Context())
		if err != nil {
			return err //nolint:wrapcheck // the storage says what it was doing
		}

		content.Trouble, content.Usage = trouble, usage

		if silent := w.options.Unanswered(); silent >= tooSlow {
			content.Slow = int(silent.Seconds())
		}
	}

	var buffer strings.Builder
	if err := w.pages[name].Execute(&buffer, content); err != nil {
		return fmt.Errorf("page %s: %w", name, err)
	}

	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	writer.WriteHeader(status)

	say(writer, buffer.String())

	return nil
}

func say(writer io.Writer, text string) {
	if _, err := io.WriteString(writer, text); err != nil {
		// The browser is gone, and there is nobody else to tell.
		return
	}
}

func idOf(request *http.Request) int64 { return parseID(request.PathValue("id")) }

// parseID returns zero for everything that is no number, which nothing has.
func parseID(text string) int64 {
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil || id < 0 {
		return 0
	}

	return id
}

func redirect(writer http.ResponseWriter, request *http.Request, path string) error {
	http.Redirect(writer, request, path, http.StatusSeeOther) //nolint:gosec // localPath checks what comes from outside

	return nil
}
