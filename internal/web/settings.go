package web

import (
	"crypto/rand"
	"errors"
	"net/http"
	"strings"

	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/store"
	"github.com/umpty/formbox/internal/visitor"
)

const (
	settingsPage  = "settings"
	settingsTitle = "Settings"
)

type settingsContent struct {
	Usage   store.Usage
	Version string
	Mail    *mail.Server
	To      string
	Sent    bool
	Blind   bool
	Upload  int64
	Field   string
	Error   string
}

func (w *Web) settings(request *http.Request) (settingsContent, error) {
	usage, err := w.store.Usage(request.Context())

	return settingsContent{
		Usage: usage, Version: w.options.Version, Mail: w.options.Mail, Blind: w.options.Blind(), Upload: w.options.Upload,
	}, err //nolint:wrapcheck // the storage says what it was doing
}

// testMail sends a mail while the page waits, so that a wrong setting shows at once.
func (w *Web) testMail(writer http.ResponseWriter, request *http.Request) error {
	content, err := w.settings(request)
	if err != nil {
		return err
	}

	content.To = strings.TrimSpace(request.PostFormValue("to"))
	content.Field = "to"
	status := http.StatusUnprocessableEntity

	if recipient, valid := mail.Address(content.To); !valid {
		content.Error = "Needs a mail address"
	} else if err := w.options.Test(request.Context(), recipient, strings.ToLower(rand.Text())); err != nil {
		content.Error = err.Error()
	} else {
		content.Field, content.Sent = "", true
		status = http.StatusOK
	}

	return w.showStatus(writer, request, status, settingsPage, &page{Title: settingsTitle, Section: settingsPage, Data: content})
}

func (w *Web) showSettings(writer http.ResponseWriter, request *http.Request) error {
	content, err := w.settings(request)
	if err != nil {
		return err
	}

	return w.show(writer, request, settingsPage, &page{Title: settingsTitle, Section: settingsPage, Data: content})
}

func (w *Web) changePassword(writer http.ResponseWriter, request *http.Request) error {
	content, err := w.settings(request)
	if err != nil {
		return err
	}

	again := func(status int, field, problem string) error {
		content.Field, content.Error = field, problem

		return w.showStatus(writer, request, status, settingsPage, &page{Title: settingsTitle, Section: settingsPage, Data: content})
	}

	session, now := &visitor.Visitor{Network: w.secret(request)}, w.options.Now()
	if !w.tries.Take(session, 1, now) {
		return again(http.StatusTooManyRequests, "old", messageWait)
	}

	valid, err := w.signIn(request.Context(), &w.changing, w.tries.Spent(session, now), request.PostFormValue("old"))
	if errors.Is(err, errTurn) {
		return again(http.StatusTooManyRequests, "old", messageWait)
	}

	if err != nil {
		return err
	}

	if !valid {
		return again(http.StatusUnprocessableEntity, "old", "Wrong password")
	}

	chosen := request.PostFormValue("password")
	if err := CheckPassword(chosen); err != nil {
		return again(http.StatusUnprocessableEntity, "password", sentence(err))
	}

	if err := w.store.SetPassword(request.Context(), HashPassword(chosen)); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return w.enter(writer, request, settingsPath)
}
