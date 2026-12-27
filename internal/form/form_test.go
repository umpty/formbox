package form_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/url"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
)

const (
	parted  = "multipart/form-data; boundary=x"
	address = "a@example.org"
	onePair = "a=1"
)

const pairs = "application/x-www-form-urlencoded"

func limits() form.Limits { return form.Limits{Text: 1000, Fields: 10, Files: 2} }

func TestReadsPairs(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name, body string
		want       []form.Field
	}{
		{"nothing", "", nil},
		{"order and repeats", "b=2&a=1&b=3", []form.Field{{"b", "2"}, {"a", "1"}, {"b", "3"}}},
		{"spaces and codes", "a+b=c+d%26%3D%2B", []form.Field{{"a b", "c d&=+"}}},
		{"no value", "a&=b&&c=", []form.Field{{"a", ""}, {"", "b"}, {"c", ""}}},
		{"broken codes stay", "a=100%&b=%zz&c=%4", []form.Field{{"a", "100%"}, {"b", "%zz"}, {"c", "%4"}}},
		{"utf-8", "a=%C3%A9%F0%9F%8C%B1", []form.Field{{"a", "\u00e9\U0001f331"}}},
		{"an old western page", "a=caf%E9+%80%935", []form.Field{{"a", "caf\u00e9 \u20ac\u201c5"}}},
		{"semicolons are text", "a=1;b=2", []form.Field{{"a", "1;b=2"}}},
		{"line breaks", "a=1%0D%0A2", []form.Field{{"a", "1\r\n2"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			read := assert.Must(form.Read(pairs+"; charset=UTF-8", []byte(test.body), limits()))(t)
			assert.Equal(t, "fields", read.Fields, test.want)
		})
	}
}

func part(disposition, more, content string) string {
	return "--x\r\nContent-Disposition: " + disposition + "\r\n" + more + "\r\n" + content + "\r\n"
}

func TestReadsPartsTheWayBrowsersWriteThem(t *testing.T) {
	t.Parallel()

	body := part(`form-data; name="a"`, "", "one\r\ntwo") +
		part("form-data; name=\"na%22me%0D%0A\u00e9;=\"", "", "2") +
		part(`form-data; name="doc"; filename=""`, "Content-Type: application/octet-stream\r\n", "") +
		part("form-data; name=\"doc\"; filename=\"C:\\files\\r\u00e9sum\u00e9;v2.pdf\"", "Content-Type: application/pdf\r\n", "%PDF\x00\xff") +
		part(`form-data; name=doc; filename="../../etc/pass%22wd"`, "Content-Type: nonsense\r\n", "x") + "--x--\r\n"

	read := assert.Must(form.Read(`multipart/form-data; boundary=x`, []byte(body), limits()))(t)

	assert.Equal(t, "fields", read.Fields, []form.Field{{"a", "one\r\ntwo"}, {"na\"me\r\n\u00e9;=", "2"}})
	assert.Equal(t, "files", read.Files, []form.File{
		{Field: "doc", Name: "r\u00e9sum\u00e9;v2.pdf", Type: "application/pdf", Content: []byte("%PDF\x00\xff")},
		{Field: "doc", Name: "pass\"wd", Type: "application/octet-stream", Content: []byte("x")},
	})
}

func TestRefuses(t *testing.T) {
	t.Parallel()

	file := part(`form-data; name="f"; filename="f"`, "", "x")

	for _, test := range []struct {
		name, kind, body string
		want             error
	}{
		{"no type", "", onePair, form.ErrKind},
		{"json", "application/json", "{}", form.ErrKind},
		{"plain text", "text/plain", onePair, form.ErrKind},
		{"no boundary", "multipart/form-data", "--x--", form.ErrBroken},
		{"cut off", parted, "--x\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\nhalf", form.ErrBroken},
		{"cut off in the middle", parted, part(`form-data; name="a"`, "", "1"), form.ErrBroken},
		{"a part without a name", parted, part("form-data", "", "1") + "--x--", form.ErrBroken},
		{"a part of another kind", parted, part(`attachment; name="a"`, "", "1") + "--x--", form.ErrBroken},
		{"text", pairs, "a=" + strings.Repeat("x", 1000), form.ErrText},
		{"a long name", pairs, strings.Repeat("x", 1001), form.ErrText},
		{"fields", pairs, strings.Repeat("a=1&", 11), form.ErrFields},
		{"files", parted, file + file + file + "--x--", form.ErrFiles},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, err := form.Read(test.kind, []byte(test.body), limits())
			assert.Is(t, "answer", err, test.want)
		})
	}
}

func TestSavesTheTextOfWhatIsTooLarge(t *testing.T) {
	t.Parallel()

	file := part(`form-data; name="f"; filename="f"`, "", strings.Repeat("x", 5000))
	text := []form.Field{{"a", "1"}, {"b", "2"}}

	for _, test := range []struct {
		name, kind, body string
		want             []form.Field
	}{
		{"files", parted, part(`form-data; name="a"`, "", "1") + file + file + file + part(`form-data; name="b"`, "", "2") + "--x--", text},
		{"pairs", pairs, "a=1&b=2", text},
		{"too much text", parted, part(`form-data; name="a"`, "", strings.Repeat("x", 1001)) + "--x--", nil},
		{"too many pairs", pairs, "a=" + strings.Repeat("x", 5000), nil},
		{"pairs that go on", pairs, "a=1&b=2&c=" + strings.Repeat("x", 5000), text},
		{"cut off", parted, part(`form-data; name="a"`, "", "1") + part(`form-data; name="b"`, "", "2") + part(`form-data; name="c"`, "", "3"), text},
		{"cut off at the start", parted, part(`form-data; name="a"`, "", "1"), nil},
		{"json", "application/json", "{}", nil},
		{"no type", "", onePair, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			found := form.Salvage(test.kind, strings.NewReader(test.body), limits())
			if test.want == nil {
				assert.True(t, "nothing", found == nil)

				return
			}

			assert.Equal(t, "fields", found.Fields, test.want)
			assert.Equal(t, "files", len(found.Files), 0)
		})
	}
}

func TestSavesNoHalfOfAValue(t *testing.T) {
	t.Parallel()

	broken := io.MultiReader(strings.NewReader("a=1&b=hal"), iotest.ErrReader(io.ErrUnexpectedEOF))
	assert.Equal(t, "fields", form.Salvage(pairs, broken, limits()).Fields, []form.Field{{"a", "1"}})
}

func TestTakesTheFieldsThatAreNotForTheOwner(t *testing.T) {
	t.Parallel()

	filled := form.Form{Fields: []form.Field{{"a", "1"}, {"_next", "x"}, {"b", "2"}, {"_next", ""}}}

	assert.Equal(t, "value", filled.Take("_next"), "x")
	assert.Equal(t, "missing", filled.Take("_next"), "")
	assert.Equal(t, "rest", filled.Fields, []form.Field{{"a", "1"}, {"b", "2"}})
}

func TestKnowsAnEmptyForm(t *testing.T) {
	t.Parallel()

	blank := form.Form{Fields: []form.Field{{"a", " \r\n"}, {"b", ""}}}
	written := form.Form{Fields: []form.Field{{"a", ""}, {"b", "0"}}}
	attached := form.Form{Files: []form.File{{Name: "x"}}}

	assert.Equal(t, "empty", []bool{blank.Empty(), written.Empty(), attached.Empty()}, []bool{true, false, false})
}

func TestSummarizes(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		fields         []form.Field
		title, excerpt string
	}{
		{[]form.Field{{"Name", " Ann \n Lee "}, {"email", address}, {"message", "x\ny"}, {"topic", "z"}}, "Ann Lee", "x y"},
		{[]form.Field{{"email", address}, {"message", "x"}}, address, "x"},
		{[]form.Field{{"name", strings.Repeat("\u00e9", 90)}, {"m", strings.Repeat("\u00e9", 200)}}, strings.Repeat("\u00e9", 80), strings.Repeat("\u00e9", 160)},
		{nil, "", ""},
	} {
		filled := form.Form{Fields: test.fields}
		title, excerpt := filled.Summary()

		assert.Equal(t, "title", title, test.title)
		assert.Equal(t, "excerpt", excerpt, test.excerpt)
	}
}

func TestFieldIsStoredAsPair(t *testing.T) {
	t.Parallel()

	data := assert.Must(json.Marshal([]form.Field{{"a", "<\x00>"}}))(t)
	assert.Equal(t, "written", string(data), `[["a","\u003c\u0000\u003e"]]`)

	var read []form.Field

	assert.OK(t, json.Unmarshal(data, &read))
	assert.Equal(t, "read", read, []form.Field{{"a", "<\x00>"}})
	assert.True(t, "nonsense is refused", json.Unmarshal([]byte(`[{}]`), &read) != nil)
}

// FuzzReadsWhatIsWritten compares with the writers of the standard library.
func FuzzReadsWhatIsWritten(f *testing.F) {
	f.Add("name", "value\r\n", "file.txt", []byte("x"))
	f.Add("a&b=\"", "100% +", "a\"b", []byte{0, 255})

	f.Fuzz(func(t *testing.T, name, value, file string, content []byte) {
		if !utf8.ValidString(name) || !utf8.ValidString(value) || !utf8.ValidString(file) || strings.ContainsAny(name+file, "\\/\r\n\x00%") {
			return
		}

		wide := form.Limits{Text: 1 << 20, Fields: 10, Files: 10}

		read := assert.Must(form.Read(pairs, []byte(url.Values{name: {value}}.Encode()), wide))(t)
		assert.Equal(t, "pairs", read.Fields, []form.Field{{name, value}})

		if strings.ContainsFunc(name+file, func(letter rune) bool { return letter < ' ' || letter == 0x7f }) || file == "" {
			return
		}

		var body bytes.Buffer

		writer := multipart.NewWriter(&body)
		assert.OK(t, writer.WriteField(name, value))

		part := assert.Must(writer.CreateFormFile(name, file))(t)
		_, err := part.Write(content)
		assert.OK(t, errors.Join(err, writer.Close()))

		if strings.ContainsRune(name+file, '"') {
			// The standard library writes a backslash in front of a quote, which no browser does.
			return
		}

		read = assert.Must(form.Read(writer.FormDataContentType(), body.Bytes(), wide))(t)
		assert.Equal(t, "field", read.Fields, []form.Field{{name, value}})
		assert.True(t, "the content is the same", bytes.Equal(read.Files[0].Content, content))
	})
}

func FuzzAnythingIsReadOrRefused(f *testing.F) {
	f.Add(parted, []byte(part(`form-data; name="a"; filename="b"`, "", "1")+"--x--"))
	f.Add(pairs, []byte("a=%4&%&=+"))

	f.Fuzz(func(t *testing.T, kind string, body []byte) {
		read, err := form.Read(kind, body, limits())
		if err != nil {
			return
		}

		read.Summary()

		if len(read.Fields) > 10 || len(read.Files) > 2 {
			t.Errorf("%d fields and %d files", len(read.Fields), len(read.Files))
		}

		for _, field := range read.Fields {
			assert.True(t, "text is UTF-8", utf8.ValidString(field.Name) && utf8.ValidString(field.Value))
		}
	})
}
