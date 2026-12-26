// Package mail writes mail and hands it to a mail server.
package mail

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"mime"
	"net/mail"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	lineLength     = 76
	longestMailbox = 254
	longSubject    = 120
)

// Message is a mail in plain text. Nothing of it can become a header by itself.
type Message struct {
	// ID is the same each time the same message is sent, so that a second copy can be recognized.
	ID      string
	To      string
	ReplyTo string
	Subject string
	Text    string
	Date    time.Time
}

// Address returns a mail address when a text is nothing but one that every mail server understands.
func Address(text string) (string, bool) {
	text = strings.TrimSpace(text)
	if len(text) > longestMailbox || strings.ContainsFunc(text, func(letter rune) bool { return letter <= ' ' || letter >= unicode.MaxASCII }) {
		return "", false
	}

	parsed, err := mail.ParseAddress(text)
	if err != nil || parsed.Address != text || strings.ContainsAny(text, "\"<>()[]\\,;:") {
		return "", false
	}

	return text, true
}

// line makes one line of a text that came from outside, without anything that cannot be seen.
func line(text string, length int) string {
	text = strings.Join(strings.FieldsFunc(text, func(letter rune) bool { return !unicode.IsPrint(letter) || letter == utf8.RuneError }), " ")
	if utf8.RuneCountInString(text) > length {
		text = string([]rune(text)[:length])
	}

	return text
}

func (m *Message) bytes(from mail.Address) []byte {
	var written bytes.Buffer

	domain := from.Address[strings.LastIndexByte(from.Address, '@')+1:]

	for _, header := range [][2]string{
		{"Date", m.Date.Format(time.RFC1123Z)},
		{"From", from.String()},
		{"To", "<" + m.To + ">"},
		{"Reply-To", m.ReplyTo},
		{"Subject", mime.QEncoding.Encode("utf-8", line(m.Subject, longSubject))},
		{"Message-ID", "<" + m.ID + "@" + domain + ">"},
		{"Auto-Submitted", "auto-generated"},
		{"MIME-Version", "1.0"},
		{"Content-Type", "text/plain; charset=utf-8"},
		{"Content-Transfer-Encoding", "base64"},
	} {
		if header[1] != "" {
			_, _ = fmt.Fprintf(&written, "%s: %s\r\n", header[0], header[1])
		}
	}

	written.WriteString("\r\n")

	text := strings.ReplaceAll(strings.ReplaceAll(m.Text, "\r\n", "\n"), "\n", "\r\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(text))

	for len(encoded) > lineLength {
		written.WriteString(encoded[:lineLength] + "\r\n")
		encoded = encoded[lineLength:]
	}

	written.WriteString(encoded + "\r\n")

	return written.Bytes()
}
