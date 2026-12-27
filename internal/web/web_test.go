package web_test

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	netmail "net/mail"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/spam"
	"github.com/umpty/formbox/internal/store"
	"github.com/umpty/formbox/internal/web"
)

const (
	nameField = "name"
)

const (
	keepField  = "keep"
	formsPath  = "/forms"
	noSite     = "Needs addresses"
	sitesField = "sites"
	tooMany    = "At most 50"
)

const (
	phrase       = "a quiet lamp in june"
	code         = "ABCDEFGHIJKL"
	uidOf        = "uid"
	settingsPath = "/settings"
)

var errRefused = errors.New("connect: refused")

type world struct {
	pages   *web.Web
	store   *store.Store
	client  *http.Client
	address string
	mutex   sync.Mutex
	passed  time.Duration
	mail    error
	sent    []string
	blind   bool
	silent  time.Duration
	number  int
}

func start(t *testing.T, server *mail.Server) *world {
	t.Helper()

	return startWith(t, server, 0)
}

// startWith limits the storage.
func startWith(t *testing.T, server *mail.Server, storage int64) *world {
	t.Helper()

	world := &world{}
	world.store = assert.Must(store.Open(t.Context(), store.Options{Directory: t.TempDir(), MaxStorage: storage, Passed: func() time.Duration {
		world.mutex.Lock()
		defer world.mutex.Unlock()

		return world.passed
	}}))(t)

	// Tries come back with time, and on a busy machine much of it goes by.
	now := time.Now()
	listener := httptest.NewUnstartedServer(nil)
	world.address = "http://" + listener.Listener.Addr().String()
	pages := assert.Must(web.New(world.store, &web.Options{
		URL: assert.Must(url.Parse(world.address))(t), Version: "v1", SetupCode: code, Log: slog.New(slog.DiscardHandler), Now: func() time.Time { return now }, Mail: server,
		Test: func(_ context.Context, to, _ string) error {
			world.sent = append(world.sent, to)

			return world.mail
		}, Upload: 1 << 20, Blind: func() bool { return world.blind }, Unanswered: func() time.Duration { return world.silent },
	}))(t)
	world.pages = pages
	listener.Config.Handler = pages
	listener.Start()

	world.client = &http.Client{Jar: assert.Must(cookiejar.New(nil))(t)}

	t.Cleanup(func() {
		listener.Close()
		assert.OK(t, world.store.Close())
	})

	return world
}

type answer struct {
	status int
	path   string
	header http.Header
	body   string
}

func (w *world) call(t *testing.T, method, path string, fields url.Values, headers ...string) answer {
	t.Helper()

	request := assert.Must(http.NewRequestWithContext(t.Context(), method, w.address+path, strings.NewReader(fields.Encode())))(t)
	if method == http.MethodPost {
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	for index := 0; index+1 < len(headers); index += 2 {
		request.Header.Set(headers[index], headers[index+1])

		if headers[index] == "Host" {
			request.Host = headers[index+1]
		}
	}

	response, err := w.client.Do(request)
	assert.OK(t, err)

	body, err := io.ReadAll(response.Body)
	assert.OK(t, errors.Join(err, response.Body.Close()))

	return answer{response.StatusCode, response.Request.URL.RequestURI(), response.Header, string(body)}
}

func (w *world) get(t *testing.T, path string) string {
	t.Helper()

	got := w.call(t, http.MethodGet, path, nil)
	assert.Equal(t, path, got.status, http.StatusOK)

	return got.body
}

func (w *world) post(t *testing.T, path string, pairs ...string) answer {
	t.Helper()

	fields := url.Values{}
	for index := 0; index+1 < len(pairs); index += 2 {
		fields.Add(pairs[index], pairs[index+1])
	}

	return w.call(t, http.MethodPost, path, fields)
}

func (w *world) enter(t *testing.T) *world {
	t.Helper()
	assert.Equal(t, "setup", w.post(t, "/setup", "code", " abcdef ghijkl ", "password", phrase).path, "/forms/new")

	return w
}

func (w *world) form(t *testing.T, pairs ...string) string {
	t.Helper()

	got := w.post(t, formsPath, append([]string{nameField, "Contact", keepField, "90", "judge", "yes"}, pairs...)...)
	assert.Equal(t, "created", got.status, http.StatusOK)

	return got.path
}

func (w *world) add(t *testing.T, change func(*store.Arrival)) string {
	t.Helper()

	w.number++
	one := &store.Arrival{
		Form: &store.Form{ID: 1}, ReceivedAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC), Title: "Ann", Excerpt: "Hello",
		Fields: []form.Field{{Name: nameField, Value: "Ann"}, {Name: "message", Value: fmt.Sprintf("Hello %d", w.number)}}, Digest: []byte(strconv.Itoa(w.number)),
	}

	if change != nil {
		change(one)
	}

	return assert.Must(w.store.Add(one))(t)
}

func TestChoosesAPasswordOnce(t *testing.T) {
	t.Parallel()

	world := start(t, nil)
	assert.Equal(t, "first visit", world.call(t, http.MethodGet, "/", nil).path, "/setup")
	assert.Contains(t, world.post(t, "/setup", "code", "x", "password", phrase).body, "Not the code")

	for password, says := range map[string]string{"short": "At least 15", "passwordpassword1234": "Too easy", strings.Repeat("ab", 200): "At most 256"} {
		assert.Contains(t, world.post(t, "/setup", "code", code, "password", password).body, says)
	}

	world.enter(t)
	assert.Equal(t, "again", world.post(t, "/setup", "code", code, "password", phrase).path, "/")
	assert.Equal(t, "again", world.call(t, http.MethodGet, "/setup", nil).path, "/")

	world.post(t, "/logout")

	signIn := world.call(t, http.MethodGet, "/forms?x=1", nil)
	assert.Equal(t, "signed out", signIn.path, "/login?to=%2Fforms%3Fx%3D1")
	assert.Contains(t, signIn.body, `name="to" value="/forms?x=1"`)
	assert.Equal(t, "a post", world.post(t, formsPath, nameField, "x").status, http.StatusUnauthorized)
	assert.Equal(t, "wrong", world.post(t, "/login", "password", "x").status, http.StatusUnprocessableEntity)
	assert.Equal(t, "right", world.post(t, "/login", "password", phrase, "to", formsPath).path, formsPath)
	assert.Equal(t, "other sites", world.post(t, "/login", "password", phrase, "to", "//evil.example").path, "/")

	for range 12 {
		world.post(t, "/login", "password", "x")
	}

	assert.Equal(t, "too often", world.post(t, "/login", "password", phrase).status, http.StatusTooManyRequests)
}

func TestLetsNobodyElseIn(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.form(t)
	uid := world.add(t, func(one *store.Arrival) { one.Files = []form.File{{Name: "a"}} })
	owner := world.client
	stranger := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	for _, path := range []string{"/", "/entries/" + uid, "/entries/" + uid + "/files/1", "/export?form=1&as=csv", formsPath, "/forms/1", "/forms/1/delete", settingsPath, "/nothing"} {
		world.client = stranger
		got := world.call(t, http.MethodGet, path, nil)
		assert.Equal(t, path, got.status, http.StatusSeeOther)
		assert.True(t, path, strings.HasPrefix(got.header.Get("Location"), "/login"))
	}

	for _, path := range []string{"/entries", "/entries/" + uid + "/retry", "/delete", "/retry", formsPath, "/forms/1", "/forms/1/delete", "/forms/1/refused", "/forms/1/secret", "/settings/password", "/settings/mail", "/logout"} {
		world.client = stranger
		assert.Equal(t, path, world.call(t, http.MethodPost, path, nil).status, http.StatusUnauthorized)

		world.client = owner
		assert.Equal(t, "from another site "+path, world.call(t, http.MethodPost, path, nil, "Sec-Fetch-Site", "cross-site").status, http.StatusForbidden)
		assert.Equal(t, "with a foreign origin "+path, world.call(t, http.MethodPost, path, nil, "Origin", "https://evil.example").status, http.StatusForbidden)
	}

	assert.Equal(t, "a foreign name", world.call(t, http.MethodGet, "/", nil, "Host", "evil.example").status, http.StatusMisdirectedRequest)
	assert.Contains(t, world.get(t, "/entries/"+uid), "Ann")
}

func TestShowsEntriesWithoutBelievingThem(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.form(t, "recipients", "owner@example.org")

	uid := world.add(t, func(one *store.Arrival) {
		one.Title, one.Excerpt = "<script>1</script>", "<img src=x>"
		one.Fields = []form.Field{{Name: "<b>", Value: "</dd><script>2</script>\r\nline\x00\u202e"}}
		one.Files = []form.File{{Field: "doc", Name: "a\"<b>\r\n.html", Type: "text/html", Content: []byte("<script>3</script>")}}
		one.Address, one.Site = "192.0.2.1", "https://www.example.com"
	})

	page := world.get(t, "/entries/"+uid)
	assert.Contains(t, page, "&lt;script&gt;2&lt;/script&gt;\nline", `<b class="mark">\x00</b><b class="mark">\u{202e}</b>`, "192.0.2.1", "https://www.example.com", "owner@example.org",
		"in 90 days")
	assert.Lacks(t, page, "<script>1", "<script>2", "<img src=x")
	assert.Contains(t, world.get(t, "/"), "&lt;script&gt;1", "/entries/"+uid)

	file := world.call(t, http.MethodGet, "/entries/"+uid+"/files/1", nil)
	assert.Equal(t, "file", []string{file.body, file.header.Get("Content-Type"), file.header.Get("X-Content-Type-Options")},
		[]string{"<script>3</script>", "application/octet-stream", "nosniff"})
	assert.Contains(t, file.header.Get("Content-Disposition"), "attachment;")
	assert.Contains(t, file.header.Get("Content-Security-Policy"), "sandbox")
	assert.Equal(t, "no such file", world.call(t, http.MethodGet, "/entries/"+uid+"/files/2", nil).status, http.StatusNotFound)
	assert.Equal(t, "no such entry", world.call(t, http.MethodGet, "/entries/x", nil).status, http.StatusNotFound)
}

func TestMovesAndDeletesEntries(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	assert.Contains(t, world.get(t, "/"), "No forms yet")
	world.form(t)
	assert.Contains(t, world.get(t, "/"), "Nothing here")

	one, two, three := world.add(t, nil), world.add(t, nil), world.add(t, nil)
	suspect := world.add(t, func(one *store.Arrival) { one.Suspected, one.Clues = true, []spam.Clue{spam.Certain(spam.Trap)} })

	has := func(path string, uids ...string) {
		t.Helper()

		page := world.get(t, path)

		for _, uid := range []string{one, two, three, suspect} {
			wanted := false
			for _, each := range uids {
				wanted = wanted || each == uid
			}

			assert.Equal(t, path, strings.Contains(page, "/entries/"+uid), wanted)
		}
	}

	has("/", one, two, three)
	has("/?state=suspected", suspect)
	has("/?state=all", one, two, three, suspect)
	has("/?q=hello+2", two)
	assert.Contains(t, world.get(t, "/entries/"+suspect), spam.Trap, "No spam")

	assert.Equal(t, "nothing chosen", world.post(t, "/entries", "do", "done").path, "/")
	assert.Equal(t, "back", world.post(t, "/entries", "do", "done", uidOf, one, "form", "1", "q", "x y").path, "/?form=1&q=x+y")
	world.post(t, "/entries", "do", "good", uidOf, suspect)
	world.post(t, "/entries", "do", "spam", uidOf, two, uidOf, three)
	has("/?state=done", one)
	has("/", suspect)
	has("/?state=suspected", two, three)
	assert.Equal(t, "nonsense", world.post(t, "/entries", "do", "x", uidOf, two).status, http.StatusBadRequest)

	sure := world.post(t, "/entries?do=delete", "all", "yes", "state", "suspected")
	assert.Contains(t, sure.body, "Delete 2 entries", `name="latest" value="3"`, `name="state" value="suspected"`)

	late := world.add(t, func(one *store.Arrival) { one.Suspected = true })
	assert.Equal(t, "deleted", world.post(t, "/delete", "latest", "3", "state", "suspected").path, "/?state=suspected")
	has("/?state=all", one, suspect)
	assert.Contains(t, world.get(t, "/?state=suspected"), late)

	sure = world.post(t, "/entries", "do", "delete", uidOf, one)
	assert.Contains(t, sure.body, "Delete 1 entry", `name="uid" value="`+one+`"`)
	world.post(t, "/delete", "latest", "99", uidOf, one)
	has("/?state=all", suspect)
	assert.Equal(t, "nothing to delete", world.post(t, "/entries", "do", "delete", uidOf, one).path, "/")
}

func TestPagesThroughTheList(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.form(t)

	for range 53 {
		world.add(t, nil)
	}

	page := world.get(t, "/")
	assert.Equal(t, "first page", strings.Count(page, `class="line"`), 50)

	older := regexp.MustCompile(`href="(/\?before=\d+)">Older`).FindStringSubmatch(page)
	assert.Equal(t, "second page", strings.Count(world.get(t, older[1]), `class="line"`), 3)
}

func TestSettingsOfAForm(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	path := world.form(t, sitesField, "https://WWW.example.com/\nhttps://www.example.com\nhttps://a.example\n", "thanks", "https://www.example.com/ok", "recipients", "a@example.org\nb@example.org",
		"hook", "https://hook.example/x", "internal", "yes", "address", "yes", "uploads", "yes", "words", "casino")

	saved := assert.Must(world.store.Form(t.Context(), 1))(t)
	assert.Equal(t, "lists", [][]string{saved.Sites, saved.Recipients, saved.Words},
		[][]string{{"https://www.example.com", "https://a.example"}, {"a@example.org", "b@example.org"}, {"casino"}})
	assert.True(t, "switches", saved.HookInternal && saved.KeepAddress && saved.Uploads && saved.JudgeText)

	page := world.get(t, path)
	assert.Contains(t, page, "/f/"+saved.Key, "multipart/form-data", "_website", "No mail server is set")
	assert.Lacks(t, page, saved.HookSecret)

	fresh := world.post(t, path+"/secret").body
	replaced := assert.Must(world.store.Form(t.Context(), 1))(t).HookSecret
	assert.True(t, "a new secret", replaced != saved.HookSecret && strings.Contains(fresh, strings.ReplaceAll(replaced, "+", "&#43;")))

	for _, test := range []struct{ field, value, says string }{
		{nameField, " ", "Needs a name"},
		{nameField, strings.Repeat("x", 81), "Needs a name"},
		{sitesField, "www.example.com", noSite},
		{sitesField, "https://a.example/path", noSite},
		{sitesField, "https://a;b.example", noSite},
		{sitesField, "https://m\u00fcnchen.example", noSite},
		{sitesField, strings.Repeat("https://a.example\n", 1) + many("https://%d.example"), tooMany},
		{"thanks", "https://evil.example/", "one of the sites"},
		{"recipients", "a@example.org\r\nBcc: x", "Needs mail addresses"},
		{"recipients", many("a%d@example.org"), tooMany},
		{"hook", "ftp://x", "Needs an address that starts"},
		{keepField, "12", "Needs one of the times"},
		{keepField, "x", "Needs one of the times"},
		{"words", many("%d"), tooMany},
	} {
		fields := map[string]string{nameField: "Contact", keepField: "90", sitesField: "https://a.example"}
		fields[test.field] = test.value

		pairs := make([]string, 0, 2*len(fields))
		for name, value := range fields {
			pairs = append(pairs, name, value)
		}

		got := world.post(t, path, pairs...)
		assert.Equal(t, test.field, got.status, http.StatusUnprocessableEntity)
		assert.Contains(t, got.body, test.says, `id="`+test.field+`-error"`)
	}

	assert.Contains(t, world.post(t, path, nameField, "Other", keepField, "0").body, "Saved")
	assert.Equal(t, "no such form", world.post(t, "/forms/9", nameField, "x", keepField, "0").status, http.StatusNotFound)
	assert.Contains(t, world.get(t, formsPath), "Other")

	assert.OK(t, world.store.Refuse(t.Context(), 1, "too large", 3))
	assert.Contains(t, world.get(t, path), "too large", "Refused")
	assert.Lacks(t, world.post(t, path+"/refused").body, "Refused")
}

func many(format string) string {
	var lines strings.Builder
	for number := range 51 {
		_, _ = fmt.Fprintf(&lines, format+"\n", number)
	}

	return lines.String()
}

func TestAsksBeforeAShorterTimeDeletes(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	path := world.form(t)
	world.add(t, nil)
	world.mutex.Lock()
	world.passed = 40 * 24 * time.Hour
	world.mutex.Unlock()

	asked := world.post(t, path, nameField, "Contact", keepField, "30", "words", "a\nb")
	assert.Contains(t, asked.body, "Delete 1 entry", "Older than 30 days", `name="sure" value="yes"`, "name=\"words\" value=\"a\nb\"")
	assert.Equal(t, "not yet", assert.Must(world.store.Form(t.Context(), 1))(t).KeepDays, 90)
	assert.Contains(t, world.post(t, path, nameField, "Contact", keepField, "30", "sure", "yes").body, "Saved")
	assert.Equal(t, "now", assert.Must(world.store.Form(t.Context(), 1))(t).KeepDays, 30)
}

func TestDeletesAFormWithItsEntries(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	path := world.form(t)
	world.add(t, nil)
	assert.Contains(t, world.get(t, path+"/delete"), "With 1 entry")
	assert.Equal(t, "deleted", world.post(t, path+"/delete").path, formsPath)
	assert.Equal(t, "gone", world.call(t, http.MethodGet, path, nil).status, http.StatusNotFound)
	assert.Equal(t, "gone", world.call(t, http.MethodGet, path+"/delete", nil).status, http.StatusNotFound)
	assert.Equal(t, "gone", world.post(t, path+"/secret").status, http.StatusNotFound)
	assert.Equal(t, "gone", world.post(t, path+"/delete").status, http.StatusNotFound)
}

func TestExports(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.form(t)
	world.add(t, func(one *store.Arrival) {
		one.Fields = []form.Field{{Name: nameField, Value: "=cmd|'/c calc'!A1"}, {Name: "@x", Value: "a,\"b\"\r\nc"}, {Name: nameField, Value: "second"}}
		one.Files = []form.File{{Name: "-a.txt"}}
	})
	world.add(t, nil)

	got := world.call(t, http.MethodGet, "/export?form=1&as=csv", nil)
	assert.Contains(t, got.header.Get("Content-Disposition"), "Contact.csv")

	table := assert.Must(csv.NewReader(strings.NewReader(strings.TrimPrefix(got.body, "\ufeff"))).ReadAll())(t)
	assert.Equal(t, "names", table[0], []string{"received_at", "id", "state", "times", nameField, "'@x", "message", "files", "other fields"})
	assert.Equal(t, "values", table[1][4:], []string{"'=cmd|'/c calc'!A1\nsecond", "a,\"b\"\nc", "", "'-a.txt", ""})
	assert.Equal(t, "rows", len(table), 3)

	lines := strings.Split(strings.TrimSpace(world.get(t, "/export?form=1&as=json")), "\n")
	assert.Equal(t, "lines", len(lines), 2)
	assert.Contains(t, lines[0], `{"name":"name","value":"=cmd|'/c calc'!A1"}`, "/files/1", `"times":1`)
	assert.Equal(t, "nothing", world.call(t, http.MethodGet, "/export?form=1", nil).status, http.StatusNotFound)
	assert.Equal(t, "no form", world.call(t, http.MethodGet, "/export?as=csv", nil).status, http.StatusNotFound)
}

// Whoever clicked twice is one entry, and everything that shows it says so.
func TestSaysHowOftenAnEntryCame(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.form(t)

	click := func(one *store.Arrival) { one.Digest, one.Again = []byte("same"), time.Minute }
	uid := world.add(t, click)
	assert.Lacks(t, world.get(t, "/")+world.get(t, "/entries/"+uid), "times")
	world.add(t, click)
	world.add(t, click)

	assert.Contains(t, world.get(t, "/"), "sent 3 times")
	assert.Contains(t, world.get(t, "/entries/"+uid), "sent 3 times</dd>")
	assert.Contains(t, world.get(t, "/export?form=1&as=csv"), ","+uid+",new,3,")
	assert.Contains(t, world.get(t, "/export?form=1&as=json"), `"times":3`)
}

func TestSaysOnEveryPageWhenThereIsLittleRoom(t *testing.T) {
	t.Parallel()

	world := startWith(t, nil, 64<<20).enter(t)
	world.form(t)
	world.form(t)
	assert.Lacks(t, world.get(t, "/"), "the storage", "Storage almost")

	fill := func(formID int64, size int) {
		t.Helper()

		for number := range 1000 {
			one := &store.Arrival{Form: &store.Form{ID: formID}, Fields: []form.Field{{Name: "a", Value: strings.Repeat(strconv.Itoa(number%10), size)}}}
			if _, err := world.store.Add(one); err != nil {
				return
			}

			if usage := assert.Must(world.store.Usage(t.Context()))(t); size == small && usage.Worst() > store.Roomy {
				return
			}
		}
	}

	fill(1, small)

	for _, path := range []string{"/", formsPath, settingsPath} {
		assert.Contains(t, world.get(t, path), `<a href="/?form=1&amp;state=all">Contact</a>: part of the storage almost full`)
	}

	fill(1, 250<<10)
	assert.Contains(t, world.get(t, "/"), "</a>: part of the storage full, entries are refused")
	fill(2, 250<<10)
	assert.Contains(t, world.get(t, "/"), "Storage full, entries are refused")
}

const small = 200 << 10

func TestStrangersDoNotMakeTheTableWide(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.form(t)

	for entry := range 3 {
		world.add(t, func(one *store.Arrival) {
			for number := range 150 {
				one.Fields = append(one.Fields, form.Field{Name: fmt.Sprintf("%d-%d", entry, number), Value: "v"})
			}
		})
	}

	got := strings.TrimPrefix(world.get(t, "/export?form=1&as=csv"), "\ufeff")
	table := assert.Must(csv.NewReader(strings.NewReader(got)).ReadAll())(t)
	assert.Equal(t, "columns", len(table[0]), 4+200+2)
	assert.Contains(t, table[3][205], "2-0: v", "2-149: v")
}

func TestCellsAreNoFormulas(t *testing.T) {
	t.Parallel()

	for text, want := range map[string]string{
		"=1+1": "'=1+1", "+31 6 12345678": "'+31 6 12345678", "-1": "'-1", "@SUM(A1)": "'@SUM(A1)", " =1": "' =1", "\t=1": "'\t=1", "\r=1": "'\r=1", "\n=1": "'\n=1",
		"\uff1d1": "'\uff1d1", "\u00a0=1": "'\u00a0=1", "a=1": "a=1", "": "", " ": " ", "1-2": "1-2", "'=1": "'=1", "\tx": "'\tx",
	} {
		assert.Equal(t, "cell", web.CellOf(text), want)
	}
}

func TestSaysWhenMailDoesNotArrive(t *testing.T) {
	t.Parallel()

	server := &mail.Server{Host: "mail.example.org", Port: "587", Security: mail.StartTLS, From: netmail.Address{Address: "forms@example.org"}, Password: "geheim"}
	world := start(t, server).enter(t)
	world.form(t, "recipients", "owner@example.org", "hook", "https://hook.example")
	uid := world.add(t, nil)
	assert.Lacks(t, world.get(t, "/"), "does not arrive")
	assert.Contains(t, world.get(t, "/entries/"+uid), "on its way")

	later := time.Now().Add(time.Hour)
	assert.OK(t, world.store.Settle(t.Context(), 1, store.Result{Error: "550 <b>no</b>", Next: &later}))
	assert.OK(t, world.store.Settle(t.Context(), 2, store.Result{Error: "x"}))

	for _, path := range []string{"/", formsPath, settingsPath, "/entries/" + uid} {
		assert.Contains(t, world.get(t, path), "Mail does not arrive", "1 waiting", "550 &lt;b&gt;no&lt;/b&gt;", "Webhooks do not arrive", "1 given up")
	}

	assert.Contains(t, world.get(t, "/entries/"+uid), "waiting, next", "given up after 1 attempts")
	assert.Equal(t, "retry", world.post(t, "/retry", "kind", "mail").path, "/")
	assert.Equal(t, "nonsense", world.post(t, "/retry", "kind", "x").status, http.StatusBadRequest)

	due, _, err := world.store.Due(t.Context(), store.Mail)
	assert.OK(t, err)
	assert.Equal(t, "due", len(due), 1)
	assert.Equal(t, "one entry", world.post(t, "/entries/"+uid+"/retry").status, http.StatusOK)
	assert.Equal(t, "no entry", world.post(t, "/entries/x/retry").status, http.StatusNotFound)
	assert.Lacks(t, world.get(t, "/entries/"+uid), "given up")

	page := world.get(t, settingsPath)
	assert.Contains(t, page, "mail.example.org:587", "starttls", "forms@example.org")
	assert.Lacks(t, page, "geheim", "X-Forwarded-For")
	assert.Contains(t, world.post(t, "/settings/mail", "to", "me@example.org").body, "The mail server took it")
	assert.Contains(t, world.post(t, "/settings/mail", "to", "x\r\nBcc: y").body, "Needs a mail address")

	assert.Lacks(t, page, "has not answered")

	world.silent = 42 * time.Second
	assert.Contains(t, world.get(t, "/"), "The mail server has not answered for 42 seconds")

	world.mail, world.blind = errRefused, true
	assert.Contains(t, world.post(t, "/settings/mail", "to", "me@example.org").body, "connect: refused", "X-Forwarded-For")
	assert.Equal(t, "sent to", world.sent, []string{"me@example.org", "me@example.org"})
}

func TestChangesThePassword(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	assert.Contains(t, world.post(t, "/settings/password", "old", "x", "password", phrase+"!").body, "Wrong password")
	assert.Contains(t, world.post(t, "/settings/password", "old", phrase, "password", "x").body, "At least 15")
	assert.Equal(t, "changed", world.post(t, "/settings/password", "old", phrase, "password", phrase+"!").status, http.StatusOK)
	world.post(t, "/logout")
	assert.Equal(t, "the new one works", world.post(t, "/login", "password", phrase+"!").status, http.StatusOK)

	for range 12 {
		world.post(t, "/settings/password", "old", "x", "password", phrase)
	}

	assert.Equal(t, "too often", world.post(t, "/settings/password", "old", "x", "password", phrase).status, http.StatusTooManyRequests)
}

func TestServesItsFiles(t *testing.T) {
	t.Parallel()

	world := start(t, nil)
	page := world.get(t, "/setup")

	for _, path := range regexp.MustCompile(`/static/[a-z.0-9]+`).FindAllString(page, -1) {
		got := world.call(t, http.MethodGet, path, nil)
		assert.Equal(t, path, got.status, http.StatusOK)
		assert.Contains(t, got.header.Get("Cache-Control"), "immutable")
	}

	assert.Equal(t, "no such file", world.call(t, http.MethodGet, "/static/x", nil).status, http.StatusNotFound)
}

func TestSmallThings(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "local", []string{web.LocalPathOf("/a?b"), web.LocalPathOf("//a"), web.LocalPathOf(`/\a`), web.LocalPathOf("https://a"), web.LocalPathOf("/\ta")}, []string{"/a?b", "/", "/", "/", "/"})
	assert.Equal(t, "names", []string{web.FileNameOf("My form!"), web.FileNameOf("\u4f60"), web.FileNameOf("../x")}, []string{"My-form", "entries", "x"})

	hash := web.HashPassword(phrase)
	assert.True(t, "matches", assert.Must(web.PasswordFits(hash, phrase))(t) && !assert.Must(web.PasswordFits(hash, "x"))(t))

	for _, damaged := range []string{"", "x$y$z", "argon2id-19456-2-1$!$!", "argon2id-19456-2-1$AAAA$!"} {
		_, err := web.PasswordFits(damaged, phrase)
		assert.True(t, "a damaged hash", err != nil)
	}
}
