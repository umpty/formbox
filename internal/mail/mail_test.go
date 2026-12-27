package mail_test

import (
	"context"
	"encoding/base64"
	"io"
	"net"
	netmail "net/mail"
	"strings"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/mailtest"
)

const (
	visitor  = "ann@example.org"
	password = "geheim"
)

func server(fake *mailtest.Server, security mail.Security) *mail.Server {
	return &mail.Server{
		Host: fake.Host, Port: fake.Port, Security: security, Roots: fake.Roots, From: netmail.Address{Name: "Forms", Address: "forms@example.org"},
	}
}

func message() *mail.Message {
	return &mail.Message{
		ID: "id1", To: "owner@example.org", ReplyTo: visitor, Subject: "Contact: Ann", Text: "one\n.\ntwo\n", Date: time.Unix(0, 0).UTC(),
	}
}

func received(t *testing.T, fake *mailtest.Server) (commands string, sent *netmail.Message, text string) {
	t.Helper()

	commands, content, found := strings.Cut(<-fake.Mails, "DATA\n")
	assert.True(t, "a mail came", found)

	sent = assert.Must(netmail.ReadMessage(strings.NewReader(content)))(t)
	body := assert.Must(io.ReadAll(base64.NewDecoder(base64.StdEncoding, sent.Body)))(t)

	return commands, sent, string(body)
}

func TestSendsOverEncryptedConnections(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "STARTTLS\nAUTH LOGIN PLAIN")
	sender := server(fake, mail.StartTLS)
	sender.User, sender.Password = "me", password

	assert.OK(t, sender.Send(t.Context(), message()))

	commands, sent, text := received(t, fake)
	assert.Contains(t, commands, "EHLO example.org\nSTARTTLS\nEHLO example.org\nAUTH LOGIN\nanswer me\nanswer geheim\n",
		"MAIL FROM:<forms@example.org>", "RCPT TO:<owner@example.org>")
	assert.Equal(t, "text", text, "one\r\n.\r\ntwo\r\n")
	assert.Equal(t, "headers", []string{
		sent.Header.Get("From"), sent.Header.Get("To"), sent.Header.Get("Reply-To"), sent.Header.Get("Subject"), sent.Header.Get("Message-Id"),
		sent.Header.Get("Auto-Submitted"),
	}, []string{`"Forms" <forms@example.org>`, "<owner@example.org>", visitor, "Contact: Ann", "<id1@example.org>", "auto-generated"})
}

func TestSignsInPlainly(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "STARTTLS\nAUTH PLAIN LOGIN")
	sender := server(fake, mail.StartTLS)
	sender.User, sender.Password = "me", password

	assert.OK(t, sender.Send(t.Context(), message()))

	commands, _, _ := received(t, fake)
	assert.Contains(t, commands, "AUTH PLAIN "+base64.StdEncoding.EncodeToString([]byte("\x00me\x00geheim")))
}

func TestNeverGoesOnWithoutEncryption(t *testing.T) {
	t.Parallel()

	bare := mailtest.Start(t, "AUTH PLAIN")
	assert.Contains(t, server(bare, mail.StartTLS).Send(t.Context(), message()).Error(), "no STARTTLS")

	stranger := server(mailtest.Start(t, "STARTTLS"), mail.StartTLS)
	stranger.Roots = nil
	assert.Contains(t, stranger.Send(t.Context(), message()).Error(), "certificate")

	assert.OK(t, server(bare, mail.Open).Send(t.Context(), message()))

	far := server(bare, mail.Open)
	far.Host, far.User = "mail.localhost", "me"
	assert.True(t, "a password over an open line", far.Send(t.Context(), message()) != nil)
	assert.Equal(t, "mails", len(bare.Mails), 1)
}

func TestSaysWhatTheServerSaid(t *testing.T) {
	t.Parallel()

	fake := mailtest.Start(t, "")
	sender := server(fake, mail.Open)

	for command, want := range map[string]string{"MAIL": "sender: 550", "RCPT": "recipient: 550 \"5.7.1 not wanted\"", "DATA": "content: 550"} {
		fake.Refuse(command)
		assert.Contains(t, sender.Send(t.Context(), message()).Error(), want)
	}

	fake.Refuse("QUIT")
	assert.OK(t, sender.Send(t.Context(), message()))

	sender.User = "me"
	assert.Contains(t, sender.Send(t.Context(), message()).Error(), "sign in: the mail server offers no way")

	assert.Is(t, "no server", (*mail.Server)(nil).Send(t.Context(), message()), mail.ErrNoServer)

	closed := &mail.Server{Host: "127.0.0.1", Port: "1", From: sender.From}
	assert.Contains(t, closed.Send(t.Context(), message()).Error(), "connect: ")
}

func TestStopsWhenItIsToldTo(t *testing.T) {
	t.Parallel()

	// It waits for encryption that never begins, and the connection ends only with the context.
	silent := assert.Must((&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0"))(t)
	defer assert.Close(t, silent)

	host, port, err := net.SplitHostPort(silent.Addr().String())
	assert.OK(t, err)

	for _, security := range []mail.Security{mail.TLS, mail.Open} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		started := time.Now()
		err := (&mail.Server{Host: host, Port: port, Security: security, From: netmail.Address{Address: visitor}}).Send(ctx, message())

		cancel()
		assert.Contains(t, err.Error(), "takes too long")
		assert.True(t, "it ends at once", time.Since(started) < time.Minute)
	}
}

func TestNothingBecomesAHeader(t *testing.T) {
	t.Parallel()

	for _, evil := range []string{
		"x\r\nBcc: victim@example.net", "x\nBcc: victim@example.net\n\nbody", "x\rBcc: a", "=?utf-8?q?x=0D=0ABcc:_a?=", "\u2028Bcc: a", "x\x00\u202ey",
		strings.Repeat("long ", 100), "Gr\u00fc\u00dfe \U0001f331",
	} {
		fake := mailtest.Start(t, "")
		evilMessage := message()
		evilMessage.Subject = evil
		assert.OK(t, server(fake, mail.Open).Send(t.Context(), evilMessage))

		_, sent, text := received(t, fake)
		assert.Equal(t, evil, len(sent.Header), 10)
		assert.Equal(t, evil, sent.Header.Get("Bcc"), "")
		assert.Equal(t, evil, text, "one\r\n.\r\ntwo\r\n")
	}
}

func TestKnowsAddresses(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]bool{
		visitor: true, " ann+x@mail.example.org ": true, "o'neil@example.org": true,
		"": false, "ann": false, "Ann <ann@example.org>": false, "a@b.example, c@d.example": false, "a@b.example\r\nBcc: c@d.example": false,
		"\"a b\"@example.org": false, "a@example.org;c@d.example": false, "j\u00f6rg@example.org": false, strings.Repeat("a", 250) + "@example.org": false,
		"a@[127.0.0.1]": false, "a(comment)@example.org": false,
	} {
		address, valid := mail.Address(text)
		assert.Equal(t, text, valid, want)
		assert.True(t, text, valid == (address == strings.TrimSpace(text) && address != ""))
	}
}
