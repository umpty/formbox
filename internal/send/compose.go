package send

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/store"
	"github.com/umpty/formbox/internal/visible"
)

// SecretPrefix is the start of every signing secret, as Standard Webhooks wants it.
const SecretPrefix = "whsec_"

// Text writes an entry as plain text. Names start at the margin and values do not, so that no value looks like a field.
func Text(formName string, entry *store.Entry, page string) string {
	var text strings.Builder

	_, _ = fmt.Fprintf(&text, "%s, %s\n", visible.Text(formName, ""), entry.ReceivedAt.UTC().Format("2006-01-02 15:04 UTC"))

	if entry.Copies > 1 {
		_, _ = fmt.Fprintf(&text, "sent %d times\n", entry.Copies)
	}

	for _, field := range entry.Fields {
		_, _ = fmt.Fprintf(&text, "\n%s\n", visible.Text(field.Name, ""))

		value := strings.ReplaceAll(strings.ReplaceAll(field.Value, "\r\n", "\n"), "\r", "\n")
		for row := range strings.SplitSeq(strings.TrimRight(value, "\n"), "\n") {
			_, _ = fmt.Fprintf(&text, "    %s\n", visible.Text(row, "\t"))
		}
	}

	for _, file := range entry.Attached {
		_, _ = fmt.Fprintf(&text, "\n%s\n    file %s, %d bytes\n", visible.Text(file.Field, ""), visible.Text(file.Name, ""), file.Size)
	}

	_, _ = fmt.Fprintf(&text, "\n%s\n", page)

	return text.String()
}

func (s *Sender) mailOf(owner *store.Form, entry *store.Entry, delivery *store.Delivery) *mail.Message {
	subject := owner.Name
	if entry.Title != "" {
		subject += ": " + entry.Title
	}

	return &mail.Message{
		ID: delivery.UID, To: delivery.Target, ReplyTo: replyTo(entry.Fields), Subject: subject,
		Text: Text(owner.Name, entry, s.options.Page+"/entries/"+entry.UID), Date: s.options.Now(),
	}
}

// replyTo finds the address of the visitor, so that the owner can answer.
func replyTo(fields []form.Field) string {
	for _, field := range fields {
		switch strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(field.Name)) {
		case "email", "mail", "emailaddress", "mailaddress", "youremail", "emailadres", "correo", "replyto", "courriel":
			if address, valid := mail.Address(field.Value); valid {
				return address
			}
		}
	}

	return ""
}

func (s *Sender) summaryOf(owner *store.Form, delivery *store.Delivery) *mail.Message {
	var text strings.Builder

	for _, one := range []struct {
		count int64
		what  string
		state string
	}{{delivery.Summary.New, "new, not mailed one by one", store.New}, {delivery.Summary.Suspected, "suspected of spam", store.Suspected}} {
		if one.count > 0 {
			_, _ = fmt.Fprintf(&text, "%d %s\n%s/?form=%d&state=%s\n\n", one.count, one.what, s.options.Page, owner.ID, one.state)
		}
	}

	subject := fmt.Sprintf("%s: %d entries", owner.Name, delivery.Summary.New+delivery.Summary.Suspected)

	if storage := storageText(delivery.Summary.Storage); storage != "" {
		_, _ = fmt.Fprintf(&text, "%s\n%s/settings\n\n", storage, s.options.Page)

		if delivery.Summary.New+delivery.Summary.Suspected == 0 {
			subject = owner.Name + ": " + storage
		}
	}

	return &mail.Message{ID: delivery.UID, To: delivery.Target, Subject: subject, Text: text.String(), Date: s.options.Now()}
}

func storageText(level store.Level) string {
	switch level {
	case store.Tight:
		return "The storage for this form is almost full"
	case store.Full:
		return "The storage for this form is full, entries are refused"
	case store.Roomy:
	}

	return ""
}

type hookFile struct {
	Field string `json:"field"`
	Name  string `json:"name"`
	Type  string `json:"type"`
	Size  int64  `json:"size"`
	URL   string `json:"url"`
}

type hookField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type hookEntry struct {
	ID         string      `json:"id"`
	Form       string      `json:"form"`
	FormName   string      `json:"form_name"`
	ReceivedAt time.Time   `json:"received_at"`
	Times      int         `json:"times"`
	URL        string      `json:"url"`
	Fields     []hookField `json:"fields"`
	Files      []hookFile  `json:"files"`
}

// Payload is what a webhook gets. The export writes the same.
func Payload(page, key, name string, entry *store.Entry) ([]byte, error) {
	address := page + "/entries/" + entry.UID
	payload := hookEntry{
		ID: entry.UID, Form: key, FormName: name, ReceivedAt: entry.ReceivedAt.UTC(), Times: entry.Copies, URL: address, Fields: []hookField{}, Files: []hookFile{},
	}

	for _, field := range entry.Fields {
		payload.Fields = append(payload.Fields, hookField{field.Name, field.Value})
	}

	for _, file := range entry.Attached {
		payload.Files = append(payload.Files, hookFile{file.Field, file.Name, file.Type, file.Size, address + "/files/" + strconv.Itoa(file.Position)})
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("payload: %w", err)
	}

	return body, nil
}

// Sign returns the signature of Standard Webhooks.
func Sign(secret, id, at string, body []byte) (string, error) {
	key, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(secret, SecretPrefix))
	if err != nil {
		return "", fmt.Errorf("signing secret: %w", err)
	}

	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(id + "." + at + "."))
	mac.Write(body)

	return "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil)), nil
}
