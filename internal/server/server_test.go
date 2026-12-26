package server_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	netmail "net/mail"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/mailtest"
	"github.com/umpty/formbox/internal/post"
	"github.com/umpty/formbox/internal/server"
	"github.com/umpty/formbox/internal/store"
)

// running starts a server that looks after its data all the time, and returns its address.
func running(t *testing.T, change func(*server.Settings)) (string, *server.Settings) {
	t.Helper()

	settings := assert.Must(parse("data", t.TempDir(), listenOption, "127.0.0.1:0", urlOption, "http://127.0.0.1:0", "min-free", "0"))(t)
	settings.CleanEvery = 10 * time.Millisecond

	if change != nil {
		change(settings)
	}

	reader, writer := io.Pipe()
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() {
		done <- errors.Join(server.Run(ctx, settings, "v1", slog.New(slog.NewJSONHandler(writer, nil)), io.Discard), writer.Close())
	}()

	t.Cleanup(func() {
		stop()
		assert.OK(t, <-done)
	})

	lines := bufio.NewScanner(reader)
	assert.True(t, "it says where it listens", lines.Scan())

	var line struct {
		Address string `json:"address"`
	}

	assert.OK(t, json.Unmarshal(lines.Bytes(), &line))

	go func() {
		for lines.Scan() {
			t.Log(lines.Text())
		}
	}()

	return "http://" + line.Address, settings
}

func status(t *testing.T, address string, fields url.Values) int {
	t.Helper()

	method, body := http.MethodGet, io.Reader(http.NoBody)
	if fields != nil {
		method, body = http.MethodPost, strings.NewReader(fields.Encode())
	}

	request := assert.Must(http.NewRequestWithContext(t.Context(), method, address, body))(t)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	response, err := http.DefaultClient.Do(request)
	assert.OK(t, err)
	assert.OK(t, response.Body.Close())

	return response.StatusCode
}

func TestTellsAboutSuspectedEntries(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "")
	address, settings := running(t, func(settings *server.Settings) {
		settings.Mail = mail.Server{Host: fake.Host, Port: fake.Port, Security: mail.Open, From: netmail.Address{Address: "forms@example.org"}}
	})

	beside := assert.Must(store.Open(t.Context(), store.Options{Directory: settings.Data, Beside: true}))(t)
	defer assert.Close(t, beside)

	id := assert.Must(beside.CreateForm(t.Context(), &store.Form{Name: "Contact", KeepDays: 30, Recipients: []string{"owner@example.org"}}))(t)
	form := assert.Must(beside.Form(t.Context(), id))(t)

	assert.Equal(t, "sent", status(t, address+post.Prefix+form.Key, url.Values{"name": {"Eve"}, post.TrapField: {"x"}}), http.StatusOK)

	_, content, _ := strings.Cut(<-fake.Mails, "DATA\n")
	summary := assert.Must(netmail.ReadMessage(strings.NewReader(content)))(t)
	text := assert.Must(io.ReadAll(base64.NewDecoder(base64.StdEncoding, summary.Body)))(t)
	assert.Contains(t, string(text), "1 suspected of spam", address+"/?form=1&state=suspected")
	assert.Lacks(t, string(text), "Eve")

	assert.OK(t, beside.DeleteForm(t.Context(), id))
	assert.Equal(t, "deleted", status(t, address+post.Prefix+form.Key, url.Values{"name": {"Eve"}}), http.StatusNotFound)
}

func TestSaysWhenItIsNotReady(t *testing.T) {
	t.Parallel()

	address, _ := running(t, func(settings *server.Settings) { settings.MinFree = 1 << 60 })
	assert.Equal(t, "alive", status(t, address+"/healthz", nil), http.StatusOK)
	assert.Equal(t, "full", status(t, address+"/readyz", nil), http.StatusServiceUnavailable)

	address, _ = running(t, nil)
	assert.Equal(t, "ready", status(t, address+"/readyz", nil), http.StatusOK)
	assert.Equal(t, "too large", status(t, address+"/login", url.Values{"password": {strings.Repeat("x", 300<<10)}}), http.StatusRequestEntityTooLarge)
}
