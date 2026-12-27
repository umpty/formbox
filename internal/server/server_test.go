package server_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	netmail "net/mail"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/mailtest"
	"github.com/umpty/formbox/internal/post"
	"github.com/umpty/formbox/internal/server"
	"github.com/umpty/formbox/internal/store"
)

const called = "Contact"

// running starts a server that looks after its data all the time, and returns its address.
func running(t *testing.T, change func(*server.Settings)) (string, *server.Settings) {
	t.Helper()

	settings := assert.Must(parse("data", t.TempDir(), listenOption, "127.0.0.1:0", urlOption, "http://127.0.0.1:0", "min-free", "0"))(t)
	settings.CleanEvery = 200 * time.Millisecond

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

	id := assert.Must(beside.CreateForm(t.Context(), &store.Form{Name: called, KeepDays: 30, Recipients: []string{"owner@example.org"}}))(t)
	made := assert.Must(beside.Form(t.Context(), id))(t)

	assert.Equal(t, "sent", status(t, address+post.Prefix+made.Key, url.Values{"name": {"Eve"}, post.TrapField: {"x"}}), http.StatusOK)

	_, content, _ := strings.Cut(<-fake.Mails, "DATA\n")
	summary := assert.Must(netmail.ReadMessage(strings.NewReader(content)))(t)
	text := assert.Must(io.ReadAll(base64.NewDecoder(base64.StdEncoding, summary.Body)))(t)
	assert.Contains(t, string(text), "1 suspected of spam", address+"/?form=1&state=suspected")
	assert.Lacks(t, string(text), "Eve")

	assert.OK(t, beside.DeleteForm(t.Context(), id))
	assert.Equal(t, "deleted", status(t, address+post.Prefix+made.Key, url.Values{"name": {"Eve"}}), http.StatusNotFound)
}

func says(t *testing.T, address string) string {
	t.Helper()

	request := assert.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, address, http.NoBody))(t)

	response, err := http.DefaultClient.Do(request)
	assert.OK(t, err)

	text := assert.Must(io.ReadAll(response.Body))(t)
	assert.OK(t, response.Body.Close())

	return strconv.Itoa(response.StatusCode) + " " + string(text)
}

func TestSaysWhenItIsNotReady(t *testing.T) {
	t.Parallel()

	address, _ := running(t, func(settings *server.Settings) { settings.MinFree = 1 << 60 })
	assert.Equal(t, "alive", status(t, address+"/healthz", nil), http.StatusOK)
	assert.Equal(t, "full", status(t, address+"/readyz", nil), http.StatusServiceUnavailable)

	address, settings := running(t, func(settings *server.Settings) { settings.MaxStorage = 64 << 20 })
	assert.Equal(t, "ready", says(t, address+"/readyz"), "200 ok\n")

	beside := assert.Must(store.Open(t.Context(), store.Options{Directory: settings.Data, Beside: true, MaxStorage: settings.MaxStorage}))(t)
	defer assert.Close(t, beside)

	fill := func(size int, until store.Level) {
		t.Helper()

		id := assert.Must(beside.CreateForm(t.Context(), &store.Form{Name: called}))(t)

		for usage := assert.Must(beside.Usage(t.Context()))(t); usage.Worst() < until; usage = assert.Must(beside.Usage(t.Context()))(t) {
			assert.Must(beside.Add(&store.Arrival{Form: &store.Form{ID: id}, Fields: []form.Field{{Name: "a", Value: strings.Repeat("x", size)}}}))(t)
		}
	}

	fill(200<<10, store.Tight)
	assert.Equal(t, "in time", says(t, address+"/readyz"), "200 ok, but the part of the storage for a form is almost full\n")
	assert.Equal(t, "too large", status(t, address+"/login", url.Values{"password": {strings.Repeat("x", 300<<10)}}), http.StatusRequestEntityTooLarge)
}

// begin sends the start of a request that is never finished by itself.
func begin(t *testing.T, address, head string) net.Conn {
	t.Helper()

	conn := assert.Must((&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(address, "http://")))(t)
	t.Cleanup(func() { assert.Close(t, conn) })

	_, err := io.WriteString(conn, head)
	assert.OK(t, err)

	return conn
}

func TestABodyOnItsWayKeepsItsConnection(t *testing.T) {
	t.Parallel()

	address, settings := running(t, func(settings *server.Settings) { settings.Connections = 4 })

	beside := assert.Must(store.Open(t.Context(), store.Options{Directory: settings.Data, Beside: true}))(t)
	defer assert.Close(t, beside)

	id := assert.Must(beside.CreateForm(t.Context(), &store.Form{Name: called, KeepDays: 30}))(t)
	made := assert.Must(beside.Form(t.Context(), id))(t)

	const large = 30000

	head := "POST " + post.Prefix + made.Key + " HTTP/1.1\r\nHost: x\r\nContent-Type: application/x-www-form-urlencoded\r\nContent-Length: "
	small := begin(t, address, head+"9\r\n\r\nname=")
	conn := begin(t, address, head+strconv.Itoa(large)+"\r\n\r\nname="+strings.Repeat("x", large-6))

	time.Sleep(time.Second)

	for range 8 {
		begin(t, address, "GET / HTTP/1.1\r\n")
	}

	time.Sleep(500 * time.Millisecond)

	assert.OK(t, small.SetReadDeadline(time.Now().Add(time.Minute)))

	_, err := small.Read(make([]byte, 1))
	assert.True(t, "half of a small one gave its place away", err != nil && !errors.Is(err, os.ErrDeadlineExceeded))

	_, err = io.WriteString(conn, "x")
	assert.OK(t, err)

	response, err := http.ReadResponse(bufio.NewReader(conn), nil)
	assert.OK(t, err)
	assert.OK(t, response.Body.Close())
	assert.Equal(t, "status", response.StatusCode, http.StatusSeeOther)
}

func TestTheOwnerHasPlacesOfHisOwn(t *testing.T) {
	t.Parallel()

	address, settings := running(t, func(settings *server.Settings) { settings.Connections = 16 })

	beside := assert.Must(store.Open(t.Context(), store.Options{Directory: settings.Data, Beside: true}))(t)
	defer assert.Close(t, beside)

	assert.OK(t, beside.SetPassword(t.Context(), "x"))

	secret := assert.Must(beside.NewSession(t.Context()))(t)

	for range 2 {
		begin(t, address, "POST /login HTTP/1.1\r\nHost: x\r\nContent-Length: 9\r\n\r\na")
	}

	request := assert.Must(http.NewRequestWithContext(t.Context(), http.MethodGet, address+"/", http.NoBody))(t)
	request.Header.Set("Cookie", "formbox="+secret)

	response, err := http.DefaultClient.Do(request)
	assert.OK(t, err)
	assert.OK(t, response.Body.Close())
	assert.Equal(t, "status", response.StatusCode, http.StatusOK)
}

func TestHalfRequestsOfAVisitorGiveWayToWhole(t *testing.T) {
	t.Parallel()

	address, _ := running(t, nil)
	conns := make([]net.Conn, 0, 17)

	for range cap(conns) {
		conns = append(conns, begin(t, address, "POST /login HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: 203.0.113.5\r\nContent-Length: 9\r\n\r\na"))
	}

	// Which one came first is for the server to say. The time for all of them ends at nearly the same moment.
	answered := map[int]bool{}
	look := func() int {
		for index, conn := range conns {
			assert.OK(t, conn.SetReadDeadline(time.Now().Add(time.Millisecond)))

			if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
				answered[index] = true
			}
		}

		return len(answered)
	}

	for deadline := time.Now().Add(time.Minute); look() == 0; {
		if time.Now().After(deadline) {
			t.Fatal("nobody had to go")
		}
	}

	time.Sleep(time.Second)
	assert.Equal(t, "one of seventeen had to go", look(), 1)
}

func TestNobodyWaitsForeverForABody(t *testing.T) {
	t.Parallel()

	address, _ := running(t, nil)
	conn := begin(t, address, "POST /static/nothing HTTP/1.1\r\nHost: x\r\nContent-Length: 9\r\n\r\na")

	assert.OK(t, conn.SetReadDeadline(time.Now().Add(time.Minute)))

	_, err := io.Copy(io.Discard, conn)
	assert.OK(t, err)
}
