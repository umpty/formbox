// Package form reads what a browser sends when somebody submits an HTML form, in the order of the fields.
package form

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"strings"
	"unicode/utf8"
)

// The reasons to refuse what was sent.
var (
	ErrKind   = errors.New("this is not the kind of content that a form sends")
	ErrBroken = errors.New("the form is damaged")
	ErrText   = errors.New("too much text")
	ErrFields = errors.New("too many fields")
	ErrFiles  = errors.New("too many files")
)

const (
	fieldParts = 2
	hexBase    = 16
	hexTen     = 10
	hexLength  = 3
	mostSizes  = 1000
	longName   = 255
	unknown    = "application/octet-stream"
)

// Field is a field with its value. A name can occur more than once.
type Field struct {
	Name  string
	Value string
}

// MarshalJSON writes a field as a pair, which keeps the order and costs little.
func (f Field) MarshalJSON() ([]byte, error) {
	return json.Marshal([fieldParts]string{f.Name, f.Value}) //nolint:wrapcheck // two strings
}

// UnmarshalJSON reads a pair.
func (f *Field) UnmarshalJSON(data []byte) error {
	var pair [fieldParts]string
	if err := json.Unmarshal(data, &pair); err != nil {
		return fmt.Errorf("field: %w", err)
	}

	f.Name, f.Value = pair[0], pair[1]

	return nil
}

// File is an uploaded file.
type File struct {
	Field   string
	Name    string
	Type    string
	Content []byte
}

// Form is what somebody filled in.
type Form struct {
	Fields []Field
	Files  []File
}

// Limits say how much one form may hold.
type Limits struct {
	// Text is how many bytes all names and values have together.
	Text int
	// Fields and Files are how many there may be.
	Fields, Files int
}

// Read takes a body apart. The type is the header Content-Type of the request.
func Read(kind string, body []byte, limits Limits) (*Form, error) {
	media, parameters, err := mime.ParseMediaType(kind)
	if err != nil {
		return nil, ErrKind
	}

	reading := reader{limits: limits, form: &Form{}, sizes: sizes(body, parameters["boundary"])}

	return reading.read(media, bytes.NewReader(body), parameters["boundary"])
}

// Salvage takes only the text out of a form that is not stored, so that the visitor gets it back. Of one that ends
// early or is too large it takes the fields that are complete. It returns nothing when there are none.
func Salvage(kind string, body io.Reader, limits Limits) *Form {
	media, parameters, err := mime.ParseMediaType(kind)
	if err != nil {
		return nil
	}

	reading := reader{limits: limits, form: &Form{}, textOnly: true}

	// The error is why it was not stored in the first place.
	_, _ = reading.read(media, body, parameters["boundary"]) //nolint:errcheck // see above
	if len(reading.form.Fields) == 0 {
		return nil
	}

	reading.form.decode()

	return reading.form
}

type reader struct {
	limits Limits
	form   *Form
	text   int
	// textOnly leaves the files out.
	textOnly bool
	// sizes are how large the parts are at most, so that a large file is read into a buffer that fits.
	sizes []int
}

// sizes finds what lies between the boundaries. It is only a hint: where the parts begin and end is for the reader to say.
func sizes(body []byte, boundary string) []int {
	var found []int

	if boundary == "" {
		return nil
	}

	between := []byte("--" + boundary)
	for start := bytes.Index(body, between); start >= 0 && len(found) < mostSizes; {
		rest := body[start+len(between):]

		length := bytes.Index(rest, between)
		if length < 0 {
			return found
		}

		found = append(found, length)
		start += len(between) + length
	}

	return found
}

// expected is the size of the next part, or nothing when it is not known.
func (r *reader) expected() int {
	if len(r.sizes) == 0 {
		return 0
	}

	next := r.sizes[0]
	r.sizes = r.sizes[1:]

	return next
}

func (r *reader) read(media string, body io.Reader, boundary string) (*Form, error) {
	// A byte takes up to three on its way, and names and values have signs between them.
	const encoded = 4

	var err error

	switch media {
	case "application/x-www-form-urlencoded":
		var all []byte

		all, err = io.ReadAll(io.LimitReader(body, int64(r.limits.Text)*encoded+1))
		if len(all) > r.limits.Text*encoded {
			err = ErrText
		}

		if err != nil {
			all = all[:bytes.LastIndexByte(all, '&')+1]
		}

		if err == nil || r.textOnly {
			err = errors.Join(err, r.pairs(string(all)))
		}
	case "multipart/form-data":
		err = r.parts(body, boundary)
	default:
		err = ErrKind
	}

	if err != nil {
		return nil, err
	}

	r.form.decode()

	return r.form, nil
}

func (r *reader) pairs(body string) error {
	for pair := range strings.SplitSeq(body, "&") {
		if pair == "" {
			continue
		}

		name, value, _ := strings.Cut(pair, "=")
		if err := r.add(unescape(name), unescape(value)); err != nil {
			return err
		}
	}

	return nil
}

func (r *reader) add(name, value string) error {
	if len(r.form.Fields) >= r.limits.Fields {
		return ErrFields
	}

	if err := r.weigh(len(name) + len(value)); err != nil {
		return err
	}

	r.form.Fields = append(r.form.Fields, Field{Name: name, Value: value})

	return nil
}

func (r *reader) weigh(count int) error {
	r.text += count
	if r.text > r.limits.Text {
		return ErrText
	}

	return nil
}

func (r *reader) parts(body io.Reader, boundary string) error {
	if boundary == "" {
		return ErrBroken
	}

	parts := multipart.NewReader(body, boundary)

	for {
		part, err := parts.NextRawPart()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("%w: %w", ErrBroken, err)
		}

		if err := r.part(part, r.expected()); err != nil {
			return err
		}
	}
}

func (r *reader) part(part *multipart.Part, size int) error {
	about, valid := names(part.Header.Get("Content-Disposition"))
	if !valid {
		return ErrBroken
	}

	name, file := about.field, about.file

	if about.isFile && r.textOnly {
		return nil
	}

	content, err := r.content(part, about.isFile, size)
	if err != nil {
		return err
	}

	if !about.isFile {
		return r.add(name, string(content))
	}

	// A browser sends this for a file input that was left empty.
	if file == "" && len(content) == 0 {
		return nil
	}

	if len(r.form.Files) >= r.limits.Files {
		return ErrFiles
	}

	if err := r.weigh(len(name) + len(file)); err != nil {
		return err
	}

	r.form.Files = append(r.form.Files, File{Field: name, Name: file, Type: mediaType(part.Header.Get("Content-Type")), Content: content})

	return nil
}

// content reads a part. Of a text no more than what is refused anyway.
func (r *reader) content(part io.Reader, file bool, size int) ([]byte, error) { //nolint:revive // it is what the part is
	limit := int64(r.limits.Text-r.text) + 1
	if file {
		limit = math.MaxInt64
	}

	content := bytes.NewBuffer(make([]byte, 0, min(int64(size), limit)+bytes.MinRead))
	if _, err := content.ReadFrom(io.LimitReader(part, limit)); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBroken, err)
	}

	return content.Bytes(), nil
}

// about is what the header of a part says.
type about struct {
	field, file string
	isFile      bool
}

// names reads the header of a part the way browsers write it, with quotes and line breaks as percent codes and
// everything else as it is. The rules of mail headers would damage a backslash or a letter outside of ASCII.
func names(disposition string) (found about, valid bool) {
	kind, rest, _ := strings.Cut(disposition, ";")
	if !strings.EqualFold(strings.TrimSpace(kind), "form-data") {
		return found, false
	}

	for rest = strings.TrimLeft(rest, " \t"); rest != ""; rest = strings.TrimLeft(rest, "; \t") {
		key, after, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}

		var value string

		value, rest = parameter(after)

		switch strings.ToLower(strings.TrimSpace(key)) {
		case "name":
			found.field, valid = value, true
		case "filename":
			found.file, found.isFile = baseName(value), true
		default:
		}
	}

	return found, valid
}

func parameter(text string) (value, rest string) {
	quoted, found := strings.CutPrefix(text, `"`)
	if !found {
		end := strings.IndexByte(text, ';')
		if end < 0 {
			end = len(text)
		}

		return strings.TrimSpace(text[:end]), text[end:]
	}

	value, rest, _ = strings.Cut(quoted, `"`)

	return strings.NewReplacer("%22", `"`, "%0D", "\r", "%0A", "\n").Replace(value), rest
}

// baseName leaves out the directories that some programs send along.
func baseName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	for len(name) > longName {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}

	return name
}

func mediaType(kind string) string {
	media, _, err := mime.ParseMediaType(kind)
	if err != nil || len(media) > longName || !strings.Contains(media, "/") {
		return unknown
	}

	return media
}

// unescape does what the standard of the browsers says: a percent sign that starts no code stays as it is.
func unescape(text string) string {
	if !strings.ContainsAny(text, "+%") {
		return text
	}

	var plain strings.Builder

	for index := 0; index < len(text); index++ {
		switch letter := text[index]; {
		case letter == '+':
			plain.WriteByte(' ')
		case letter == '%' && index+hexLength <= len(text) && isHex(text[index+1]) && isHex(text[index+2]):
			plain.WriteByte(hexValue(text[index+1])*hexBase + hexValue(text[index+2]))

			index += hexLength - 1
		default:
			plain.WriteByte(letter)
		}
	}

	return plain.String()
}

func isHex(letter byte) bool {
	return letter >= '0' && letter <= '9' || letter|' ' >= 'a' && letter|' ' <= 'f'
}

func hexValue(letter byte) byte {
	if letter <= '9' {
		return letter - '0'
	}

	return letter | ' ' - 'a' + hexTen
}

// decode makes UTF-8 of everything. A page in an old encoding sends its text in it without a word about that, and
// browsers take all of the western ones for Windows 1252.
func (f *Form) decode() {
	for index := range f.Fields {
		f.Fields[index].Name = western(f.Fields[index].Name)
		f.Fields[index].Value = western(f.Fields[index].Value)
	}

	for index := range f.Files {
		f.Files[index].Field = western(f.Files[index].Field)
		f.Files[index].Name = western(f.Files[index].Name)
	}
}

func western(text string) string {
	if utf8.ValidString(text) {
		return text
	}

	// The codes from 0x80 to 0x9f.
	special := []rune("\u20ac\u0081\u201a\u0192\u201e\u2026\u2020\u2021\u02c6\u2030\u0160\u2039\u0152\u008d\u017d\u008f" +
		"\u0090\u2018\u2019\u201c\u201d\u2022\u2013\u2014\u02dc\u2122\u0161\u203a\u0153\u009d\u017e\u0178")

	var decoded strings.Builder

	for index := range len(text) {
		letter := rune(text[index])
		if position := int(letter) - utf8.RuneSelf; position >= 0 && position < len(special) {
			letter = special[position]
		}

		decoded.WriteRune(letter)
	}

	return decoded.String()
}

// Take removes the fields with a name and returns the last value that was not empty.
func (f *Form) Take(name string) string {
	var taken string

	rest := f.Fields[:0]

	for _, field := range f.Fields {
		if field.Name != name {
			rest = append(rest, field)
		} else if field.Value != "" {
			taken = field.Value
		}
	}

	f.Fields = rest

	return taken
}

// Empty tells whether nobody filled in anything.
func (f *Form) Empty() bool {
	for _, field := range f.Fields {
		if strings.TrimSpace(field.Value) != "" {
			return false
		}
	}

	return len(f.Files) == 0
}

const (
	longTitle   = 80
	longExcerpt = 160
)

// Summary returns who wrote, as far as the names of the fields tell, and the start of the longest text.
func (f *Form) Summary() (title, excerpt string) {
	var other string

	for _, field := range f.Fields {
		value := strings.Join(strings.Fields(field.Value), " ")

		switch strings.ToLower(field.Name) {
		case "name", "naam", "nom", "nombre", "nome", "fullname", "full_name", "full-name", "your-name", "your_name", "imie", "vorname", "firstname",
			"first_name", "first-name", "voornaam":
			if title == "" {
				title = value
			}
		case "email", "e-mail", "mail", "email-address", "your-email", "e-mailadres":
			other = value
		default:
			if len(value) > len(excerpt) {
				excerpt = value
			}
		}
	}

	if title == "" {
		title = other
	}

	return cut(title, longTitle), cut(excerpt, longExcerpt)
}

func cut(text string, length int) string {
	count := 0

	for index := range text {
		if count == length {
			return text[:index]
		}

		count++
	}

	return text
}
