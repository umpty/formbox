package web

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/visitor"
)

const (
	cookieLife  = 30 * 24 * time.Hour
	secureName  = "__Host-formbox"
	plainName   = "formbox"
	messageWait = "Too many attempts, wait a minute"
	signInTitle = "Sign in"
	setupTitle  = "Choose a password"
	loginPage   = "login"
	setupPage   = "setup"
	redirectKey = "to"
)

type signInForm struct {
	To    string
	Error string
	Field string
}

func (w *Web) cookie(secret string, life time.Duration) *http.Cookie {
	secure := w.options.URL.Scheme == https

	name := plainName
	if secure {
		name = secureName
	}

	return &http.Cookie{ //nolint:gosec // it is secure wherever the address is https, and plain only on this machine or when the owner says so
		Name: name, Value: secret, Path: "/", MaxAge: int(life.Seconds()),
		Secure: secure, HttpOnly: true, SameSite: http.SameSiteLaxMode,
	}
}

func (w *Web) secret(request *http.Request) string {
	found, err := request.Cookie(w.cookie("", 0).Name)
	if err != nil {
		return ""
	}

	return found.Value
}

func (w *Web) signedIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		w.handle(func(writer http.ResponseWriter, request *http.Request) error {
			valid, err := w.store.UseSession(request.Context(), w.secret(request))
			if err != nil {
				return err //nolint:wrapcheck // the storage says what it was doing
			}

			if !valid {
				return w.askToSignIn(writer, request)
			}

			next.ServeHTTP(writer, request)

			return nil
		})(writer, request)
	})
}

func (w *Web) askToSignIn(writer http.ResponseWriter, request *http.Request) error {
	password, err := w.store.Password(request.Context())
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if password == "" {
		return redirect(writer, request, setupPath)
	}

	if request.Method != http.MethodGet {
		return w.showStatus(writer, request, http.StatusUnauthorized, loginPage, &page{Title: signInTitle, Data: signInForm{Error: "Sign in again"}})
	}

	if request.URL.RequestURI() == "/" {
		return redirect(writer, request, loginPath)
	}

	return redirect(writer, request, loginPath+"?"+redirectKey+"="+url.QueryEscape(request.URL.RequestURI()))
}

func (w *Web) showSetup(writer http.ResponseWriter, request *http.Request) error {
	password, err := w.store.Password(request.Context())
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if password != "" {
		return redirect(writer, request, loginPath)
	}

	return w.show(writer, request, setupPage, &page{Title: setupTitle, Data: signInForm{}})
}

func (w *Web) setup(writer http.ResponseWriter, request *http.Request) error {
	password, err := w.store.Password(request.Context())
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if password != "" {
		return redirect(writer, request, loginPath)
	}

	again := func(status int, field, problem string) error {
		return w.showStatus(writer, request, status, setupPage, &page{Title: setupTitle, Data: signInForm{Field: field, Error: problem}})
	}

	if from := visitor.Of(request); !w.tries.Take(&from, 1, w.options.Now()) {
		return again(http.StatusTooManyRequests, "code", messageWait)
	}

	code := strings.ToUpper(strings.Join(strings.Fields(request.PostFormValue("code")), ""))
	if w.options.SetupCode == "" || subtle.ConstantTimeCompare([]byte(code), []byte(w.options.SetupCode)) != 1 {
		return again(http.StatusUnprocessableEntity, "code", "Not the code that formbox printed at its last start")
	}

	chosen := request.PostFormValue("password")
	if err := CheckPassword(chosen); err != nil {
		return again(http.StatusUnprocessableEntity, "password", sentence(err))
	}

	if err := w.store.SetPassword(request.Context(), HashPassword(chosen)); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return w.enter(writer, request, "/forms/new")
}

func (w *Web) showLogin(writer http.ResponseWriter, request *http.Request) error {
	valid, err := w.store.UseSession(request.Context(), w.secret(request))
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	to := request.URL.Query().Get(redirectKey)
	if valid {
		return redirect(writer, request, localPath(to))
	}

	password, err := w.store.Password(request.Context())
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if password == "" {
		return redirect(writer, request, setupPath)
	}

	return w.show(writer, request, loginPage, &page{Title: signInTitle, Data: signInForm{To: to}})
}

func (w *Web) login(writer http.ResponseWriter, request *http.Request) error {
	to := request.PostFormValue(redirectKey)
	again := func(status int, problem string) error {
		return w.showStatus(writer, request, status, loginPage, &page{Title: signInTitle, Data: signInForm{To: to, Error: problem}})
	}

	valid, err := w.guess(request)
	if errors.Is(err, errTurn) {
		return again(http.StatusTooManyRequests, messageWait)
	}

	if err != nil {
		return err
	}

	if !valid {
		return again(http.StatusUnprocessableEntity, "Wrong password")
	}

	return w.enter(writer, request, localPath(to))
}

// guess checks a password of somebody who is not signed in. Who signed in from the same network before has tries and
// turns that nobody else can use up.
func (w *Web) guess(request *http.Request) (bool, error) {
	from := visitor.Of(request)

	known, err := w.store.Remembers(request.Context(), from.Network)
	if err != nil {
		return false, err //nolint:wrapcheck // the storage says what it was doing
	}

	turns, take := &w.guessing, w.tries.Take
	if known {
		turns, take = &w.returning, w.tries.TakeAlone
	}

	now := w.options.Now()
	if !take(&from, 1, now) {
		return false, errTurn
	}

	return w.signIn(request.Context(), turns, w.tries.Spent(&from, now), request.PostFormValue("password"))
}

func (w *Web) enter(writer http.ResponseWriter, request *http.Request, to string) error {
	secret, err := w.store.NewSession(request.Context())
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if err := w.store.Remember(request.Context(), visitor.Of(request).Network); err != nil {
		w.options.Log.Error("the network of the owner is not remembered", "error", err)
	}

	http.SetCookie(writer, w.cookie(secret, cookieLife))

	return redirect(writer, request, to)
}

func (w *Web) logout(writer http.ResponseWriter, request *http.Request) error {
	if err := w.store.EndSession(request.Context(), w.secret(request)); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	http.SetCookie(writer, w.cookie("", -time.Second))

	return redirect(writer, request, loginPath)
}

// Knows tells whether a request comes from somebody who is signed in. It looks at nothing but the head.
func (w *Web) Knows(request *http.Request) bool {
	secret := w.secret(request)
	if secret == "" {
		return false
	}

	valid, err := w.store.UseSession(request.Context(), secret)
	if err != nil && request.Context().Err() == nil {
		w.options.Log.Error("a session is not looked up", "error", err)
	}

	return valid
}

// localPath only lets a path of this site through.
func localPath(path string) string {
	if len(path) < 2 || path[0] != '/' || path[1] == '/' || path[1] == '\\' || strings.ContainsAny(path, "\\\r\n\t") {
		return "/"
	}

	return path
}

// sentence turns the error of a field into text for the page.
func sentence(err error) string {
	for inner := errors.Unwrap(err); inner != nil; inner = errors.Unwrap(err) {
		err = inner
	}

	text := err.Error()

	return strings.ToUpper(text[:1]) + text[1:]
}
