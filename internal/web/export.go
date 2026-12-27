package web

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/umpty/formbox/internal/send"
	"github.com/umpty/formbox/internal/store"
)

const (
	partTime  = time.Minute
	partBytes = 256 << 10
	// manyColumns is how many names of fields get a column of their own.
	manyColumns = 200
	// byteOrder tells spreadsheets that the text is UTF-8.
	byteOrder = "\ufeff"
)

// patient gives every part of a long answer its own time. A large file over a slow line is not cut off then.
type patient struct {
	writer  io.Writer
	control *http.ResponseController
}

func (p *patient) Write(data []byte) (int, error) {
	written := 0

	for written < len(data) {
		if err := p.control.SetWriteDeadline(time.Now().Add(partTime)); err != nil {
			return written, fmt.Errorf("send: %w", err)
		}

		count, err := p.writer.Write(data[written:min(written+partBytes, len(data))])
		written += count

		if err != nil {
			return written, err //nolint:wrapcheck // the callers say what they were doing
		}
	}

	return written, nil
}

func download(writer http.ResponseWriter, kind, name string) *patient {
	header := writer.Header()
	header.Set("Content-Type", kind)
	header.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox")

	return &patient{writer: writer, control: http.NewResponseController(writer)}
}

// sendFile gives out an uploaded file, never in a way that the browser would show or run it.
func (w *Web) sendFile(writer http.ResponseWriter, request *http.Request) error {
	file, err := w.store.File(request.Context(), request.PathValue("uid"), idOf(request))
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	name := file.Name
	if name == "" {
		name = "file"
	}

	if _, err := download(writer, "application/octet-stream", name).Write(file.Content); err != nil {
		return w.cutOff(err)
	}

	return nil
}

// cutOff ends the connection, because an answer that is half there must not look complete.
func (w *Web) cutOff(err error) error {
	if failure, ok := errors.AsType[*net.OpError](err); ok {
		// The rest of it is the address of the reader.
		err = failure.Err
	}

	w.options.Log.Warn("a download was cut off", "error", err)
	panic(http.ErrAbortHandler)
}

func (w *Web) export(writer http.ResponseWriter, request *http.Request) error {
	view := filterOf(request.URL.Query())

	owner, err := w.store.Form(request.Context(), view.Form)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	switch request.URL.Query().Get("as") {
	case "csv":
		return w.exportCSV(request.Context(), writer, view.filter(), &owner)
	case "json":
		return w.exportJSON(request.Context(), writer, view.filter(), &owner)
	default:
		return store.ErrNotFound
	}
}

func (w *Web) exportCSV(ctx context.Context, writer http.ResponseWriter, filter *store.Filter, owner *store.Form) error {
	names, err := w.store.Names(ctx, filter)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	table := csv.NewWriter(download(writer, "text/csv; charset=utf-8", fileName(owner.Name)+".csv"))
	table.UseCRLF = true

	// Whoever sends entries chooses the names, and could make a table of millions of columns.
	names = names[:min(len(names), manyColumns)]

	first := []string{byteOrder + "received_at", "id", "state", "times"}
	for _, name := range names {
		first = append(first, cell(name))
	}

	err = table.Write(append(first, "files", "other fields"))
	if err != nil {
		return w.cutOff(err)
	}

	err = w.store.Export(ctx, filter, func(entry *store.Entry) error {
		return table.Write(row(entry, names))
	})
	table.Flush()

	if err = errors.Join(err, table.Error()); err != nil {
		return w.cutOff(err)
	}

	return nil
}

func row(entry *store.Entry, names []string) []string {
	cells := []string{machineTime(entry.ReceivedAt), entry.UID, entry.State, strconv.Itoa(entry.Copies)}
	values := map[string][]string{}

	for _, field := range entry.Fields {
		values[field.Name] = append(values[field.Name], field.Value)
	}

	for _, name := range names {
		cells = append(cells, cell(strings.Join(values[name], "\n")))
	}

	files := make([]string, 0, len(entry.Attached))
	for _, file := range entry.Attached {
		files = append(files, file.Name)
	}

	others := make([]string, 0)

	for _, field := range entry.Fields {
		if !slices.Contains(names, field.Name) {
			others = append(others, field.Name+": "+field.Value)
		}
	}

	return append(cells, cell(strings.Join(files, "\n")), cell(strings.Join(others, "\n")))
}

// cell keeps a spreadsheet from running what somebody wrote. A quote in front makes a text of it. Spreadsheets also
// look behind spaces and line breaks, and some take the letters in full width.
func cell(text string) string {
	start := strings.TrimLeft(text, " \t\r\n\u00a0")
	first, _ := utf8.DecodeRuneInString(start)
	if start != "" && strings.ContainsRune("=+-@\uff1d\uff0b\uff0d\uff20", first) || strings.HasPrefix(text, "\t") || strings.HasPrefix(text, "\r") {
		return "'" + text
	}

	return text
}

func (w *Web) exportJSON(ctx context.Context, writer http.ResponseWriter, filter *store.Filter, owner *store.Form) error {
	out := download(writer, "application/x-ndjson", fileName(owner.Name)+".jsonl")

	err := w.store.Export(ctx, filter, func(entry *store.Entry) error {
		body, err := send.Payload(strings.TrimSuffix(w.options.URL.String(), "/"), owner.Key, owner.Name, entry)
		if err != nil {
			return err //nolint:wrapcheck // it says what it was doing
		}

		_, err = out.Write(append(body, '\n'))

		return err
	})
	if err != nil {
		return w.cutOff(err)
	}

	return nil
}

// fileName makes a name for a file that every system takes.
func fileName(name string) string {
	name = strings.Trim(strings.Map(func(letter rune) rune {
		if letter >= 'a' && letter <= 'z' || letter >= 'A' && letter <= 'Z' || letter >= '0' && letter <= '9' {
			return letter
		}

		return '-'
	}, name), "-")
	if name == "" {
		return "entries"
	}

	return name
}
