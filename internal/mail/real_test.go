package mail_test

import (
	"crypto/x509"
	"encoding/base64"
	"fmt"
	"io"
	netmail "net/mail"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/mail"
)

// TestTalksToARealServer needs one, which scripts/mail-server.sh starts in a container. FORMBOX_MAIL_SERVER is the
// directory with its certificate and the mailbox of its only user.
func TestTalksToARealServer(t *testing.T) { //nolint:paralleltest // one mailbox
	directory := os.Getenv("FORMBOX_MAIL_SERVER")
	if directory == "" {
		t.Skip("FORMBOX_MAIL_SERVER is not set")
	}

	read := func(name string) string {
		content, err := os.ReadFile(directory + "/" + name) //nolint:gosec // whoever runs the test chooses the path
		if err != nil {
			return ""
		}

		return string(content)
	}

	roots := x509.NewCertPool()
	assert.True(t, "a certificate", roots.AppendCertsFromPEM([]byte(read("cert.pem"))))

	const plain, starting, encrypted = "2525", "2587", "2465"

	number := 0

	for _, test := range []struct {
		name, host, port, password string
		security                   mail.Security
		roots                      *x509.CertPool
		problem                    string
	}{
		{"STARTTLS", "localhost", starting, "geheim", mail.StartTLS, roots, ""},
		{"TLS", "localhost", encrypted, "geheim", mail.TLS, roots, ""},
		{"a wrong password", "localhost", starting, "wrong", mail.StartTLS, roots, "sign in: 535"},
		{"a wrong password over TLS", "localhost", encrypted, "wrong", mail.TLS, roots, "sign in: 535"},
		{"no password", "localhost", starting, "", mail.StartTLS, roots, "recipient: "},
		{"a certificate that nobody signed", "localhost", starting, "geheim", mail.StartTLS, nil, "encryption: tls: failed to verify certificate"},
		{"a certificate that nobody signed over TLS", "localhost", encrypted, "geheim", mail.TLS, nil, "tls: failed to verify certificate"},
		{"a certificate for another name", "127.0.0.1", starting, "geheim", mail.StartTLS, roots, "encryption: tls: failed to verify certificate"},
		{"no STARTTLS", "localhost", plain, "geheim", mail.StartTLS, roots, "offers no STARTTLS"},
	} {
		number++

		before, id := read("log"), fmt.Sprintf("id%d-%d", number, time.Now().UnixNano())
		server := &mail.Server{
			Host: test.host, Port: test.port, Security: test.security, Password: test.password, Roots: test.roots, From: netmail.Address{Name: "Forms", Address: "forms@localhost"},
		}

		if test.password != "" {
			server.User = "ann"
		}

		// With no user of ours the mail would be passed on, which only those may ask for who signed in.
		to := "ann@localhost"
		if test.password == "" {
			to = "somebody@example.org"
		}

		err := server.Send(t.Context(), &mail.Message{
			ID: id, To: to, ReplyTo: visitor, Subject: "Contact: J\u00f3zef \u2713", Text: ".\n..\none\n.\n\u017c\u00f3\u0142w\n" + strings.Repeat("x", 2000) + "\n", Date: time.Now(),
		})

		if test.problem == "" {
			assert.OK(t, err)
			arrives(t, id, func() string { return read("mailbox") })

			continue
		}

		if err == nil {
			t.Errorf("%s: nothing was wrong", test.name)

			continue
		}

		t.Logf("%s: %v", test.name, err)
		assert.Contains(t, err.Error(), test.problem)
		assert.Lacks(t, read("mailbox"), id)

		if test.roots == nil || test.name == "no STARTTLS" {
			assert.Lacks(t, strings.TrimPrefix(read("log"), before), "ann", base64.StdEncoding.EncodeToString([]byte("\x00ann\x00geheim")))
		}
	}
}

func arrives(t *testing.T, id string, mailbox func() string) {
	t.Helper()

	var content string

	for deadline := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		if _, found, there := strings.Cut(mailbox(), id); there && strings.Contains(found, "\n\n") {
			content = mailbox()

			break
		}

		if time.Now().After(deadline) {
			t.Fatal("no mail came")
		}
	}

	parts := strings.Split("\n"+content, "\nFrom ")
	_, last, _ := strings.Cut(parts[len(parts)-1], "\n")
	sent := assert.Must(netmail.ReadMessage(strings.NewReader(last)))(t)
	text := assert.Must(io.ReadAll(base64.NewDecoder(base64.StdEncoding, sent.Body)))(t)

	assert.Contains(t, sent.Header.Get("Message-Id"), id)
	assert.Equal(t, "reply to", sent.Header.Get("Reply-To"), visitor)
	assert.Equal(t, "text", strings.ReplaceAll(string(text), "\r\n", "\n"), ".\n..\none\n.\n\u017c\u00f3\u0142w\n"+strings.Repeat("x", 2000)+"\n")
}
