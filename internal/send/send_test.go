package send_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	netmail "net/mail"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/mailtest"
	"github.com/umpty/formbox/internal/send"
	"github.com/umpty/formbox/internal/spam"
	"github.com/umpty/formbox/internal/store"
)

const (
	recipient = "owner@example.org"
	nameField = "name"
	ann       = "Ann"
)

const (
	patience = time.Minute
	page     = "https://forms.example.org"
	secret   = send.SecretPrefix + "MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"
)

type clock struct {
	mutex sync.Mutex
	at    time.Time
}

func (c *clock) now() time.Time {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	return c.at
}

func (c *clock) wait(duration time.Duration) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	c.at = c.at.Add(duration)
}

type world struct {
	store  *store.Store
	sender *send.Sender
	clock  *clock
	log    *strings.Builder
}

func start(t *testing.T, server *mail.Server) *world {
	t.Helper()

	return startWith(t, server, 0)
}

// startWith limits the storage.
func startWith(t *testing.T, server *mail.Server, storage int64) *world {
	t.Helper()

	world := &world{clock: &clock{at: time.Now()}, log: &strings.Builder{}}
	world.store = assert.Must(store.Open(t.Context(), store.Options{Directory: t.TempDir(), MaxStorage: storage, Now: world.clock.now}))(t)

	sender := send.New(world.store, &send.Options{Page: page, Server: server, Log: slog.New(slog.NewTextHandler(world.log, nil)), Now: world.clock.now})
	world.sender = sender
	ctx, stop := context.WithCancel(t.Context())

	var work sync.WaitGroup

	work.Go(func() { sender.Run(ctx) })

	t.Cleanup(func() {
		stop()
		work.Wait()
		assert.OK(t, world.store.Close())
	})

	return world
}

func (w *world) add(t *testing.T, owner *store.Form, fields ...form.Field) string {
	t.Helper()

	owner.Name, owner.KeepDays, owner.HookSecret = "Contact", 30, secret
	owner.ID = assert.Must(w.store.CreateForm(t.Context(), owner))(t)
	filled := form.Form{Fields: fields}
	title, _ := filled.Summary()

	return assert.Must(w.store.Add(&store.Arrival{
		Form: owner, ReceivedAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC), Fields: fields, Title: title, Digest: []byte(title),
		Files: []form.File{{Field: "doc", Name: "a.txt", Type: "text/plain", Content: []byte("abc")}},
	}))(t)
}

// until waits for the first delivery of an entry to reach a state.
func (w *world) until(t *testing.T, uid, state string, attempts int) store.Delivery {
	t.Helper()

	for deadline := time.Now().Add(patience); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if one := assert.Must(w.store.Entry(t.Context(), uid))(t).Deliveries[0]; one.State == state && one.Attempts == attempts {
			return one
		}
	}

	t.Fatalf("no delivery became %s: %+v", state, assert.Must(w.store.Entry(t.Context(), uid))(t).Deliveries)

	return store.Delivery{}
}

func server(fake *mailtest.Server) *mail.Server {
	return &mail.Server{Host: fake.Host, Port: fake.Port, Security: mail.Open, From: netmail.Address{Address: "forms@example.org"}}
}

func text(t *testing.T, sent string) (header netmail.Header, body string) {
	t.Helper()

	_, content, _ := strings.Cut(sent, "DATA\n")
	read := assert.Must(netmail.ReadMessage(strings.NewReader(content)))(t)

	return read.Header, string(assert.Must(io.ReadAll(base64.NewDecoder(base64.StdEncoding, read.Body)))(t))
}

func TestMailsAnEntry(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "")
	world := start(t, server(fake))
	uid := world.add(t, &store.Form{Recipients: []string{recipient}},
		form.Field{Name: nameField, Value: "Ann\r\nBcc: x@example.net"}, form.Field{Name: "E-Mail", Value: "ann@example.org"},
		form.Field{Name: "message", Value: "one\r\n\r\nemail\n    forged\u202e"})

	header, body := text(t, <-fake.Mails)
	assert.Equal(t, "subject", header.Get("Subject"), "Contact: Ann Bcc: x@example.net")
	assert.Equal(t, "reply", header.Get("Reply-To"), "ann@example.org")
	assert.Equal(t, "no more headers", header.Get("Bcc"), "")
	assert.Equal(t, "body", strings.ReplaceAll(body, "\r\n", "\n"), `Contact, 2026-05-01 12:00 UTC

name
    Ann
    Bcc: x@example.net

E-Mail
    ann@example.org

message
    one
    `+`
    email
        forged\u{202e}

doc
    file a.txt, 3 bytes

https://forms.example.org/entries/`+uid+"\n")

	world.until(t, uid, store.Sent, 1)
}

func TestTriesAgainAndSaysWhy(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "")
	fake.Refuse("RCPT")

	world := start(t, server(fake))
	uid := world.add(t, &store.Form{Recipients: []string{recipient}}, form.Field{Name: nameField, Value: ann})

	for attempt := 1; attempt < send.Attempts(); attempt++ {
		waiting := world.until(t, uid, store.Waiting, attempt)
		assert.Equal(t, "why", waiting.Error, "recipient: 550 \"5.7.1 not wanted\"")
		assert.True(t, "later", waiting.NextAt.After(world.clock.now()))
		world.clock.wait(30 * time.Hour)
		world.store.Queued.Raise()
	}

	world.until(t, uid, store.Failed, send.Attempts())
	fake.Refuse("")
	assert.OK(t, world.store.Retry(t.Context(), store.Mail, ""))
	world.until(t, uid, store.Sent, 1)
	<-fake.Mails
}

// A mail server that takes a connection and then says nothing is noticed long before the time for the mail is over.
func TestNoticesAServerThatHangs(t *testing.T) {
	t.Parallel()

	silent := assert.Must((&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0"))(t)

	host, port, err := net.SplitHostPort(silent.Addr().String())
	assert.OK(t, err)

	world := start(t, &mail.Server{Host: host, Port: port, Security: mail.Open, From: netmail.Address{Address: "forms@example.org"}})
	assert.Equal(t, "nothing to do", world.sender.Unanswered(), 0)
	uid := world.add(t, &store.Form{Recipients: []string{recipient}})

	for deadline := time.Now().Add(patience); world.sender.Unanswered() < 50*time.Millisecond; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nobody noticed")
		}
	}

	assert.OK(t, silent.Close())
	world.until(t, uid, store.Waiting, 1)
	assert.Equal(t, "it is over", world.sender.Unanswered(), 0)
}

func TestTriesForAboutThreeDays(t *testing.T) {
	t.Parallel()

	var total time.Duration

	for _, wait := range send.AllWaits() {
		total += wait
	}

	assert.True(t, "a weekend and more", total > 70*time.Hour && total < 80*time.Hour)
}

func TestSaysThatThereIsNoMailServer(t *testing.T) {
	t.Parallel()

	world := start(t, nil)
	uid := world.add(t, &store.Form{Recipients: []string{recipient}}, form.Field{Name: nameField, Value: ann})
	assert.Equal(t, "why", world.until(t, uid, store.Waiting, 1).Error, "no mail server is set")
}

func TestMailsSummaries(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "")
	world := start(t, server(fake))
	owner := store.Form{Name: "Contact", KeepDays: 30, Recipients: []string{recipient}}
	owner.ID = assert.Must(world.store.CreateForm(t.Context(), &owner))(t)

	assert.Must(world.store.Add(&store.Arrival{Form: &owner, Suspected: true, Clues: []spam.Clue{spam.Certain(spam.Trap)}, Digest: []byte("x")}))(t)
	assert.OK(t, world.store.Summarize(t.Context()))

	header, body := text(t, <-fake.Mails)
	assert.Equal(t, "subject", header.Get("Subject"), "Contact: 1 entries")
	assert.Equal(t, "body", strings.TrimSpace(body), "1 suspected of spam\r\nhttps://forms.example.org/?form=1&state=suspected")
}

type call struct {
	header http.Header
	body   string
}

// Whoever gets the entries learns that there is little room for them, before they are refused.
func TestMailsAboutTheStorage(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "")
	world := startWith(t, server(fake), 16<<20)
	owner := &store.Form{Recipients: []string{recipient}}
	world.add(t, owner)
	<-fake.Mails

	big := &store.Arrival{Form: owner, Files: []form.File{{Name: "a", Content: make([]byte, 6600<<10)}}}
	assert.Must(world.store.Add(big))(t)
	<-fake.Mails
	assert.OK(t, world.store.Summarize(t.Context()))

	header, content := text(t, <-fake.Mails)
	assert.Equal(t, "subject", header.Get("Subject"), "Contact: The storage for this form is almost full")
	assert.Contains(t, content, "The storage for this form is almost full", page+"/settings")
	assert.Lacks(t, content, "entries")
}

func TestCallsAWebhook(t *testing.T) {
	t.Parallel()

	calls := make(chan call, 10)
	app := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		assert.OK(t, err)

		calls <- call{request.Header, string(body)}

		if request.URL.Path == "/away" {
			http.Redirect(writer, request, "/", http.StatusFound)
		}
	}))
	defer app.Close()

	world := start(t, nil)
	uid := world.add(t, &store.Form{Hook: app.URL + "/ok?key=geheim", HookInternal: true}, form.Field{Name: nameField, Value: ann}, form.Field{Name: nameField, Value: "Lee"})
	got := <-calls

	var payload struct {
		ID     string              `json:"id"`
		Fields []map[string]string `json:"fields"`
		Files  []map[string]any    `json:"files"`
	}

	assert.OK(t, json.Unmarshal([]byte(got.body), &payload))
	assert.Equal(t, "payload", payload.Fields, []map[string]string{{nameField: nameField, "value": ann}, {nameField: nameField, "value": "Lee"}})
	assert.Equal(t, "file", payload.Files[0]["url"], any(page+"/entries/"+uid+"/files/1"))
	assert.Equal(t, "id", payload.ID, uid)

	signature := assert.Must(send.Sign(secret, got.header.Get("Webhook-Id"), got.header.Get("Webhook-Timestamp"), []byte(got.body)))(t)
	assert.Equal(t, "signature", got.header.Get("Webhook-Signature"), signature)
	world.until(t, uid, store.Sent, 1)

	away := world.add(t, &store.Form{Hook: app.URL + "/away", HookInternal: true}, form.Field{Name: "a", Value: "b"})
	assert.Equal(t, "a redirect is not followed", world.until(t, away, store.Waiting, 1).Error, "not taken: 302 Found")
	<-calls

	inside := world.add(t, &store.Form{Hook: app.URL + "/ok?key=geheim"}, form.Field{Name: "a", Value: "b"})
	refused := world.until(t, inside, store.Waiting, 1).Error
	assert.Contains(t, refused, "internal network")
	assert.Lacks(t, refused, "geheim")
	assert.Equal(t, "calls", len(calls), 0)
	assert.Lacks(t, world.log.String(), "geheim")
}

// The example of https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md and of its libraries.
func TestSignsLikeTheStandard(t *testing.T) {
	t.Parallel()

	const example = "msg_p5jXN8AQM9LWM0D4loKWxJek"

	signature := assert.Must(send.Sign(secret, example, "1614265330", []byte(`{"test": 2432232314}`)))(t)
	assert.Equal(t, "signature", signature, "v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=")

	_, err := send.Sign("whsec_%%", "", "", nil)
	assert.True(t, "a damaged secret", err != nil)
}

func TestSendsATest(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "")
	sender := send.New(nil, &send.Options{Page: page, Server: server(fake), Now: time.Now})
	assert.OK(t, sender.Test(t.Context(), recipient, "x"))

	header, _ := text(t, <-fake.Mails)
	assert.Equal(t, "subject", header.Get("Subject"), "formbox: test")
	assert.True(t, "without a server", errors.Is(send.New(nil, &send.Options{Now: time.Now}).Test(t.Context(), "a@example.org", "x"), mail.ErrNoServer))
}
