package post_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/post"
	"github.com/umpty/formbox/internal/share"
	"github.com/umpty/formbox/internal/spam"
	"github.com/umpty/formbox/internal/store"
)

const (
	originHeader = "Origin"
)

const (
	agent        = "User-Agent"
	languages    = "Accept-Language"
	acceptHeader = "Accept"
	kindHeader   = "Content-Type"
	cameFor      = "X-Forwarded-For"
	okPath       = "/ok"
	evil         = "https://evil.example"
	evilPage     = "https://evil.example/"
	noForm       = "no form at this address"
	jsonKind     = "application/json"
	tooLarge     = "too large"
)

const (
	site    = "https://www.example.com"
	public  = "https://forms.example.org"
	pairs   = "application/x-www-form-urlencoded"
	firefox = "Mozilla/5.0 (X11; Linux x86_64; rv:140.0) Gecko/20100101 Firefox/140.0"
)

var errOther = errors.New("something else")

type world struct {
	*httptest.Server

	store  *store.Store
	post   *post.Post
	mutex  sync.Mutex
	now    time.Time
	fail   error
	number int
}

// next counts, so that no two entries are the same.
func (w *world) next() int {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.number++

	return w.number
}

func (w *world) clock() time.Time {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	return w.now
}

func (w *world) wait(duration time.Duration) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.now = w.now.Add(duration)
}

// failing is a storage that cannot store when the test wants that.
type failing struct {
	*store.Store

	world *world
}

func (f failing) Add(arrival *store.Arrival) (string, error) {
	f.world.mutex.Lock()
	fail := f.world.fail
	f.world.mutex.Unlock()

	if fail != nil {
		return "", fail
	}

	return f.Store.Add(arrival) //nolint:wrapcheck // passed through
}

func bodies() share.Limits {
	return share.Limits{
		Small: 16 << 10, Least: 128 << 10, Memory: 64 << 20, Each: 48 << 20, Visitor: 32 << 20,
		Time: time.Minute, Wait: time.Minute, Start: time.Minute, Speed: 1 << 10, Pause: time.Second,
	}
}

func start(t *testing.T, rate int) *world {
	t.Helper()

	limits := bodies()

	return startWith(t, rate, post.Usual, &limits)
}

// startWith sets what a visitor can store in a day, and how the memory is divided.
func startWith(t *testing.T, rate int, budget int64, limits *share.Limits) *world {
	t.Helper()

	world := &world{now: time.Now()}
	world.store = assert.Must(store.Open(t.Context(), store.Options{Directory: t.TempDir(), Now: world.clock}))(t)
	//nolint:gosec // these tokens are colors
	world.post = assert.Must(post.New(failing{world.store, world}, &post.Options{
		Limits: post.Limits{Upload: 1 << 20, Rate: rate, Visitor: budget, Share: *limits},
		Public: public, Tokens: "/static/tokens.css", Style: "/static/style.css", Log: slog.New(slog.DiscardHandler), Now: world.clock,
	}))(t)
	world.store.Deleted = world.post.Deleted
	world.Server = httptest.NewServer(world.post)

	t.Cleanup(func() {
		world.Close()
		assert.OK(t, world.store.Close())
	})

	return world
}

func (w *world) form(t *testing.T, change func(*store.Form)) *store.Form {
	t.Helper()

	made := &store.Form{Name: "Contact", KeepDays: 30, JudgeText: true, Sites: []string{site}}
	if change != nil {
		change(made)
	}

	id := assert.Must(w.store.CreateForm(t.Context(), made))(t)
	found := assert.Must(w.store.Form(t.Context(), id))(t)

	return &found
}

type answer struct {
	status int
	header http.Header
	body   string
}

func (w *world) call(t *testing.T, method, path string, headers map[string]string, body string) answer {
	t.Helper()

	request := assert.Must(http.NewRequestWithContext(t.Context(), method, w.URL+path, strings.NewReader(body)))(t)

	for name, value := range map[string]string{
		kindHeader: pairs, originHeader: site, agent: firefox, languages: "en-US,en;q=0.5", acceptHeader: "text/html,*/*;q=0.8",
		cameFor: "198.51.100.7",
	} {
		request.Header.Set(name, value)
	}

	for name, value := range headers {
		request.Header.Set(name, value)

		if value == "" {
			request.Header.Del(name)
		}
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	assert.OK(t, err)

	content, err := io.ReadAll(response.Body)
	assert.OK(t, errors.Join(err, response.Body.Close()))

	return answer{response.StatusCode, response.Header, string(content)}
}

func (w *world) send(t *testing.T, owner *store.Form, headers map[string]string, fields ...string) answer {
	t.Helper()

	var body strings.Builder

	for index := 0; index+1 < len(fields); index += 2 {
		body.WriteString("&" + url.QueryEscape(fields[index]) + "=" + url.QueryEscape(fields[index+1]))
	}

	return w.call(t, http.MethodPost, post.Prefix+owner.Key, headers, body.String())
}

func (w *world) latest(t *testing.T) store.Entry {
	t.Helper()

	lines := assert.Must(w.store.List(t.Context(), &store.Filter{}, 0, 1))(t)
	if len(lines) == 0 {
		t.Fatal("nothing is stored")
	}

	return assert.Must(w.store.Entry(t.Context(), lines[0].UID))(t)
}

func (w *world) refused(t *testing.T) string {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	w.post.Run(ctx)

	var found []string

	forms := assert.Must(w.store.Forms(t.Context()))(t)
	for index := range forms {
		for _, refusal := range forms[index].Refused {
			found = append(found, fmt.Sprintf("%s %d", refusal.Reason, refusal.Count))
		}
	}

	return strings.Join(found, ", ")
}

func TestTakesAnEntryAndThanks(t *testing.T) {
	t.Parallel()

	world := start(t, 10)
	owner := world.form(t, nil)
	got := world.send(t, owner, map[string]string{languages: "nl-NL,nl;q=0.9,en;q=0.8"}, "name", "Ann", "message", "Is the lamp still there?", "_website", "", "_lang", "")

	assert.Equal(t, "status", got.status, http.StatusSeeOther)
	assert.Equal(t, "to", got.header.Get("Location"), post.Prefix+owner.Key+"/sent?lang=nl")

	entry := world.latest(t)
	assert.Equal(t, "fields", entry.Fields, []form.Field{{Name: "name", Value: "Ann"}, {Name: "message", Value: "Is the lamp still there?"}})
	assert.Equal(t, "rest", []any{entry.State, entry.Address, entry.Site, len(entry.Clues)}, []any{store.New, "", site, 0})

	thanks := world.call(t, http.MethodGet, got.header.Get("Location"), nil, "")
	assert.Contains(t, thanks.body, `<html lang="nl">`, "Bedankt, je bericht is verstuurd", `<a href="https://www.example.com">Terug naar www.example.com</a>`)
	assert.Contains(t, thanks.header.Get("Content-Security-Policy"), "default-src 'none'", "form-action 'self' "+site)
	assert.Lacks(t, thanks.body, "<script", "style=")
}

func TestGoesWhereTheOwnerAllows(t *testing.T) {
	t.Parallel()

	world := start(t, 1000)
	plain := world.form(t, nil)
	set := world.form(t, func(one *store.Form) { one.Thanks = site + "/thanks" })
	anywhere := world.form(t, func(one *store.Form) { one.Sites = nil })
	own := func(owner *store.Form) string { return post.Prefix + owner.Key + "/sent?lang=en" }

	number := 0

	for _, test := range []struct {
		owner            *store.Form
		next, origin, to string
	}{
		{plain, "https://www.example.com/a?b#c", site, "https://www.example.com/a?b#c"},
		{plain, "https://WWW.example.com/a", site, "https://WWW.example.com/a"},
		{plain, okPath, site, site + okPath},
		{plain, okPath, evil, own(plain)},
		{plain, okPath, "", own(plain)},
		{plain, evilPage, site, own(plain)},
		{plain, "//evil.example/", site, own(plain)},
		{plain, "///evil.example/", site, own(plain)},
		{plain, `/\evil.example/`, site, own(plain)},
		{plain, "/\t/evil.example/", site, own(plain)},
		{plain, "https://www.example.com@evil.example/", site, own(plain)},
		{plain, "https://www.example.com.evil.example/", site, own(plain)},
		{plain, `https://evil.example\@www.example.com/`, site, own(plain)},
		{plain, "http://www.example.com/", site, own(plain)},
		{plain, "https://example.com/a", site, "https://example.com/a"},
		{plain, okPath, "https://example.com", "https://example.com" + okPath},
		{plain, "https://www.www.example.com/", site, own(plain)},
		{plain, "https://www.example.com:8443/", site, own(plain)},
		{plain, "javascript:alert(1)", site, own(plain)},
		{plain, "https:www.example.com", site, own(plain)},
		{plain, "https://www.example.com/\r\nSet-Cookie: a=b", site, own(plain)},
		{plain, "next", site, own(plain)},
		{set, "", site, site + "/thanks"},
		{set, evilPage, site, site + "/thanks"},
		{anywhere, evilPage, evil, own(anywhere)},
		{anywhere, okPath, evil, own(anywhere)},
	} {
		number++
		got := world.send(t, test.owner, map[string]string{originHeader: test.origin, cameFor: fmt.Sprintf("198.51.100.%d", number)},
			"n", strconv.Itoa(number), "_next", test.next)
		assert.Equal(t, test.next+" from "+test.origin, got.header.Get("Location"), test.to)
	}
}

func TestSuspectsAndSaysWhy(t *testing.T) {
	t.Parallel()

	world := start(t, 1000)
	owner := world.form(t, func(one *store.Form) { one.Words = []string{"Kr\u00e9dit"} })
	anywhere := world.form(t, func(one *store.Form) { one.Sites = nil })
	number := 0

	for _, test := range []struct {
		name    string
		owner   *store.Form
		headers map[string]string
		fields  []string
		want    []string
	}{
		{"the hidden field", owner, nil, []string{"_website", "http://x"}, []string{spam.Trap}},
		{"the hidden field of others", owner, nil, []string{"_gotcha", "x"}, []string{spam.Trap}},
		{"another site", owner, map[string]string{originHeader: evil}, nil, []string{spam.Elsewhere}},
		{"without www", owner, map[string]string{originHeader: "https://example.com"}, nil, nil},
		{"without encryption", owner, map[string]string{originHeader: "http://www.example.com"}, nil, nil},
		{"a part of the site", owner, map[string]string{originHeader: "https://shop.example.com"}, nil, []string{spam.Elsewhere}},
		{"another port", owner, map[string]string{originHeader: site + ":8443"}, nil, []string{spam.Elsewhere}},
		{"a referrer only", owner, map[string]string{originHeader: "null", "Referer": "https://evil.example/x"}, nil, []string{spam.Elsewhere}},
		{"any site", anywhere, map[string]string{originHeader: evil}, nil, nil},
		{"a word of the owner", owner, nil, []string{"m", "KREDIT jetzt"}, []string{spam.Word}},
		{"no browser", owner, map[string]string{originHeader: "", agent: "curl/8", languages: ""}, nil, []string{spam.NoOrigin, spam.NoSpeech, spam.Program}},
		{"a browser that hides the site", owner, map[string]string{originHeader: "null"}, nil, []string{spam.NoOrigin}},
		{"the page that gives entries back", owner, map[string]string{originHeader: public}, nil, nil},
	} {
		number++

		got := world.send(t, test.owner, with(test.headers, number), append(test.fields, "n", strconv.Itoa(number))...)
		assert.Equal(t, test.name, got.status, http.StatusSeeOther)

		entry := world.latest(t)

		kinds := make([]string, 0, len(entry.Clues))
		for _, clue := range entry.Clues {
			kinds = append(kinds, clue.Kind)
		}

		assert.Equal(t, test.name, strings.Join(kinds, ", "), strings.Join(test.want, ", "))
		assert.Equal(t, test.name, entry.State == store.Suspected, spam.Sum(entry.Clues) >= spam.Enough)
	}
}

// with gives every entry a visitor of its own.
func with(headers map[string]string, visitor int) map[string]string {
	all := map[string]string{cameFor: fmt.Sprintf("198.51.%d.%d", visitor/250, visitor%250)}
	maps.Copy(all, headers)

	return all
}

func TestGivesBackWhatCannotBeStored(t *testing.T) {
	t.Parallel()

	world := start(t, 10)
	owner := world.form(t, nil)
	world.fail = errors.Join(store.ErrFull, errOther)

	got := world.send(t, owner, nil, "na\"me", `"><script>x</script>`, "message", "one\r\ntwo</textarea><b>", "_next", site+okPath, "_lang", "de")
	assert.Equal(t, "status", got.status, http.StatusServiceUnavailable)
	assert.Contains(t, got.body, `<html lang="de">`, "Nicht gesendet", `action="`+post.Prefix+owner.Key+`"`,
		`name="na&#34;me" value="&#34;&gt;&lt;script&gt;x&lt;/script&gt;"`, ">\none\r\ntwo&lt;/textarea&gt;&lt;b&gt;</textarea>",
		`<input type="hidden" name="_next" value="https://www.example.com/ok">`, `<input type="hidden" name="_lang" value="de">`, `<label for="f0">na&#34;me</label>`)
	assert.Lacks(t, got.body, "<script>")
	assert.Equal(t, "retry", got.header.Get("Retry-After"), "60")
	assert.Equal(t, "nothing stored", len(assert.Must(world.store.List(t.Context(), &store.Filter{}, 0, 9))(t)), 0)

	for fail, reason := range map[error]string{store.ErrPart: post.Part, errOther: post.Broken} {
		world.mutex.Lock()
		world.fail = fail
		world.mutex.Unlock()
		assert.Equal(t, reason, world.send(t, owner, nil, "a", reason).status, http.StatusServiceUnavailable)
	}

	assert.Equal(t, "the owner sees it", len(strings.Split(world.refused(t), ", ")), 3)
	assert.Contains(t, world.refused(t), "storage full 1")
}

func TestRefusesWhatIsNoEntry(t *testing.T) {
	t.Parallel()

	world := start(t, 1000)
	owner := world.form(t, nil)
	path := post.Prefix + owner.Key

	var files bytes.Buffer

	writer := multipart.NewWriter(&files)
	part := assert.Must(writer.CreateFormFile("doc", "a.txt"))(t)
	assert.Must(part.Write([]byte("abc")))(t)
	assert.OK(t, writer.Close())

	long := strings.Repeat("x", 300<<10)

	for _, test := range []struct {
		name, method, path, kind, body string
		status                         int
		says                           string
	}{
		{"nothing filled in", http.MethodPost, path, pairs, "a=&b=+", http.StatusUnprocessableEntity, "nothing was filled in"},
		{"an unknown form", http.MethodPost, post.Prefix + "nothing", pairs, "a=1", http.StatusNotFound, noForm},
		{"another path", http.MethodPost, path + "/x", pairs, "a=1", http.StatusNotFound, noForm},
		{"a visit", http.MethodGet, path, pairs, "", http.StatusMethodNotAllowed, "only takes what a form sends"},
		{"json", http.MethodPost, path, jsonKind, "{}", http.StatusBadRequest, "arrived damaged"},
		{"too much text", http.MethodPost, path, pairs, "a=" + long, http.StatusRequestEntityTooLarge, tooLarge},
		{"which goes back", http.MethodPost, path, pairs, "a=" + long, http.StatusRequestEntityTooLarge, ">\n" + long + "</textarea>"},
		{"too much of anything", http.MethodPost, path, pairs, "b=mine&a=" + long + long + long, http.StatusRequestEntityTooLarge, `value="mine"`},
		{"much too much", http.MethodPost, path, pairs, "b=mine&a=" + strings.Repeat(long, 20), http.StatusRequestEntityTooLarge, `value="mine"`},
		{"too many fields", http.MethodPost, path, pairs, strings.Repeat("a=1&", 201), http.StatusRequestEntityTooLarge, tooLarge},
		{"files", http.MethodPost, path, writer.FormDataContentType(), files.String(), http.StatusUnprocessableEntity, "takes no files"},
	} {
		got := world.call(t, test.method, test.path, map[string]string{kindHeader: test.kind}, test.body)
		assert.Equal(t, test.name, got.status, test.status)
		assert.Contains(t, got.body, test.says)
	}

	assert.Equal(t, "nothing stored", len(assert.Must(world.store.List(t.Context(), &store.Filter{}, 0, 9))(t)), 0)
	assert.Contains(t, world.refused(t), post.Files+" 1", post.TooLarge+" 5", post.Damaged+" 1")
}

func TestTakesFilesWhenTheFormDoes(t *testing.T) {
	t.Parallel()

	world := start(t, 1000)
	owner := world.form(t, func(one *store.Form) { one.Uploads = true })

	send := func(count, size int) answer {
		var body bytes.Buffer

		writer := multipart.NewWriter(&body)
		assert.OK(t, writer.WriteField("name", "Ann"))

		for number := range count {
			part := assert.Must(writer.CreateFormFile("doc", fmt.Sprintf("%d.bin", number)))(t)
			assert.Must(part.Write(make([]byte, size)))(t)
		}

		assert.OK(t, writer.Close())

		return world.call(t, http.MethodPost, post.Prefix+owner.Key, map[string]string{kindHeader: writer.FormDataContentType()}, body.String())
	}

	assert.Equal(t, "two files", send(2, 100<<10).status, http.StatusSeeOther)
	assert.Equal(t, "stored", len(world.latest(t).Attached), 2)
	assert.Equal(t, "too many", send(21, 1).status, http.StatusRequestEntityTooLarge)
	large := send(1, 2<<20)
	assert.Equal(t, tooLarge, large.status, http.StatusRequestEntityTooLarge)
	assert.Contains(t, large.body, `value="Ann"`)

	world.mutex.Lock()
	world.fail = store.ErrFull
	world.mutex.Unlock()
	assert.Contains(t, send(1, 1).body, "Files have to be chosen again")
}

func TestAnswersScripts(t *testing.T) {
	t.Parallel()

	world := start(t, 1000)
	owner := world.form(t, nil)
	anywhere := world.form(t, func(one *store.Form) { one.Sites = nil })

	got := world.send(t, owner, map[string]string{acceptHeader: jsonKind}, "a", "1")
	assert.Equal(t, "answer", []any{got.status, got.body, got.header.Get("Access-Control-Allow-Origin")}, []any{http.StatusOK, "{\"ok\":true}\n", site})

	got = world.send(t, owner, map[string]string{acceptHeader: "*/*", "Sec-Fetch-Mode": "cors"}, "a", "0")
	assert.Equal(t, "a script that asks for nothing", got.body, "{\"ok\":true}\n")

	got = world.send(t, owner, map[string]string{acceptHeader: jsonKind}, "a", "")
	assert.Equal(t, "type", got.header.Get(kindHeader), "application/problem+json")

	var problem map[string]any

	assert.OK(t, json.Unmarshal([]byte(got.body), &problem))
	assert.Equal(t, "status", problem["status"], any(float64(http.StatusUnprocessableEntity)))

	got = world.send(t, owner, map[string]string{originHeader: evil, acceptHeader: jsonKind}, "a", "2")
	assert.Equal(t, "another site may not read it", got.header.Get("Access-Control-Allow-Origin"), "")

	got = world.send(t, anywhere, map[string]string{originHeader: "https://any.example"}, "a", "3")
	assert.Equal(t, "without sites", got.header.Get("Access-Control-Allow-Origin"), "https://any.example")
}

func TestOneVisitorCannotUseUpAForm(t *testing.T) {
	t.Parallel()

	world := start(t, 10)
	owner := world.form(t, nil)
	statuses := map[int]int{}

	for number := range 40 {
		statuses[world.send(t, owner, nil, "n", strconv.Itoa(number)).status]++
	}

	assert.Equal(t, "one visitor", statuses, map[int]int{http.StatusSeeOther: 10, http.StatusTooManyRequests: 30})
	assert.Equal(t, "another one", world.send(t, owner, with(nil, 1), "n", "x").status, http.StatusSeeOther)
	assert.Equal(t, "and he is not suspected", world.latest(t).State, store.New)
	assert.Contains(t, world.refused(t), post.Alone+" 30")
	assert.True(t, "the proxy says who it is", !world.post.Blind())

	world.wait(20 * time.Second)
	assert.Equal(t, "a little later", world.send(t, owner, nil, "n", "y").status, http.StatusSeeOther)
}

// Half an entry holds nothing that somebody else needs, not even of the visitor himself.
func TestHalfEntriesAreInNobodysWay(t *testing.T) {
	t.Parallel()

	world := start(t, 10)
	owner := world.form(t, nil)

	for range 200 {
		conn := assert.Must((&net.Dialer{}).DialContext(t.Context(), "tcp", world.Listener.Addr().String()))(t)
		t.Cleanup(func() { assert.Close(t, conn) })

		_, err := io.WriteString(conn, "POST "+post.Prefix+owner.Key+" HTTP/1.1\r\nHost: x\r\nX-Forwarded-For: 198.51.100.7\r\nContent-Length: 9\r\n\r\na=")
		assert.OK(t, err)
	}

	assert.Equal(t, "the same visitor", world.send(t, owner, nil, "a", "1").status, http.StatusSeeOther)
	assert.Equal(t, "another one", world.send(t, owner, with(nil, 1), "a", "2").status, http.StatusSeeOther)
}

func TestAFloodIsSuspectedAndThenRefused(t *testing.T) {
	t.Parallel()

	world := start(t, 1)
	owner, other := world.form(t, nil), world.form(t, nil)
	count := map[string]int{}

	// Thirty visitors take turns. The first entries of each are his own, and the others share what the form gets.
	for number := range 180 {
		if got := world.send(t, owner, with(nil, number%30*250), "n", strconv.Itoa(number)); got.status != http.StatusSeeOther {
			assert.Contains(t, got.body, "too many messages at once", `value="`+strconv.Itoa(number)+`"`)
			count["refused"]++

			continue
		}

		count[world.latest(t).State]++
	}

	assert.Equal(t, "flood", count, map[string]int{store.New: 60 + 6, store.Suspected: 60, "refused": 54})
	assert.Equal(t, "another form", world.send(t, other, with(nil, 1), "n", "x").status, http.StatusSeeOther)
	assert.Equal(t, "is not touched", world.latest(t).State, store.New)
}

// A few visitors who send as much as they may do not take the form from the others.
func TestABusyFormDoesNotSuspectSomebodyNew(t *testing.T) {
	t.Parallel()

	world := start(t, 10)
	owner := world.form(t, nil)

	for number := range 390 {
		world.send(t, owner, with(nil, number%3*250), "n", strconv.Itoa(number))
		world.wait(3 * time.Second)
	}

	suspected, _, err := world.store.Count(t.Context(), &store.Filter{State: store.Suspected})
	assert.OK(t, err)
	assert.True(t, "many of the busy ones are suspected", suspected > 100)

	for number := range 30 {
		assert.Equal(t, "status", world.send(t, owner, with(nil, 1000+number*250), "n", "honest").status, http.StatusSeeOther)
		assert.Equal(t, "somebody new", world.latest(t).State, store.New)
		world.wait(time.Second)
	}
}

// Somebody with a whole network of IPv6 is still one visitor, or a few.
func TestOneNetworkDoesNotTakeAForm(t *testing.T) {
	t.Parallel()

	for name, address := range map[string]string{"56 bits": "2001:db8:1:%x::1", "48 bits": "2001:db8:1:%x00::1"} {
		world := start(t, 10)
		owner := world.form(t, nil)

		for number := range 1200 {
			world.send(t, owner, map[string]string{cameFor: fmt.Sprintf(address, number%256)}, "n", strconv.Itoa(number))
			world.wait(250 * time.Millisecond)
		}

		for number := range 30 {
			assert.Equal(t, name, world.send(t, owner, with(nil, number*250), "n", "honest").status, http.StatusSeeOther)
			assert.Equal(t, name, world.latest(t).State, store.New)
		}
	}
}

func TestWhatIsSuspectedAnywayDoesNotUseTheRate(t *testing.T) {
	t.Parallel()

	world := start(t, 1)
	owner := world.form(t, nil)

	for number := range 50 {
		world.send(t, owner, with(nil, number%5*250), "n", strconv.Itoa(number), "_website", "x")
	}

	for number := range 9 {
		world.send(t, owner, with(nil, 100*250), "honest", strconv.Itoa(number))
		assert.Equal(t, "the entries of somebody who sends some", world.latest(t).State, store.New)
	}
}

// Whoever has to go because of others sees that, and what he wrote, after all that he sent.
func TestAnswersWhenThereIsNoMemory(t *testing.T) {
	t.Parallel()

	limits := bodies()
	limits.Memory, limits.Wait = 100<<10, time.Millisecond

	world := startWith(t, 10, post.Usual, &limits)
	owner := world.form(t, func(one *store.Form) { one.Uploads = true })

	for range 10 {
		var body bytes.Buffer

		writer := multipart.NewWriter(&body)
		assert.OK(t, writer.WriteField("name", "Ann"))

		part := assert.Must(writer.CreateFormFile("doc", "a.bin"))(t)
		assert.Must(part.Write(make([]byte, 1<<20+500<<10)))(t)
		assert.OK(t, writer.Close())

		// A browser reads nothing before it has sent everything.
		conn := assert.Must((&net.Dialer{}).DialContext(t.Context(), "tcp", world.Listener.Addr().String()))(t)
		_, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: x\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n%s",
			post.Prefix+owner.Key, writer.FormDataContentType(), body.Len(), body.String())
		assert.OK(t, err)

		response, err := http.ReadResponse(bufio.NewReader(conn), nil)
		assert.OK(t, err)

		text := assert.Must(io.ReadAll(response.Body))(t)
		assert.OK(t, errors.Join(response.Body.Close(), conn.Close()))
		assert.Equal(t, "status", response.StatusCode, http.StatusTooManyRequests)
		assert.Contains(t, string(text), `value="Ann"`)
	}

	assert.Contains(t, world.refused(t), post.TooMany+" 10")
}

// upload sends an entry with a file. No two sizes are the same entry.
func (w *world) upload(t *testing.T, owner *store.Form, headers map[string]string, size int) answer {
	t.Helper()

	var body bytes.Buffer

	writer := multipart.NewWriter(&body)
	part := assert.Must(writer.CreateFormFile("doc", "a.bin"))(t)
	assert.Must(part.Write(make([]byte, size)))(t)
	assert.OK(t, writer.WriteField("n", strconv.Itoa(size)))
	assert.OK(t, writer.Close())

	all := map[string]string{kindHeader: writer.FormDataContentType()}
	maps.Copy(all, headers)

	return w.call(t, http.MethodPost, post.Prefix+owner.Key, all, body.String())
}

func takesFiles(one *store.Form) { one.Uploads = true }

// Whoever stored too much learns when there is room again, and then there is.
func TestSaysHowLongTheBudgetOfAVisitorTakes(t *testing.T) {
	t.Parallel()

	limits := bodies()
	world := startWith(t, 1000, 10<<20, &limits)
	owner := world.form(t, takesFiles)

	for _, from := range []string{"198.51.100.7", "2001:db8:1:2::1"} {
		headers := map[string]string{cameFor: from, languages: "nl"}

		var refused answer

		for number := range 40 {
			if refused = world.upload(t, owner, headers, 1<<20-number); refused.status != http.StatusSeeOther {
				break
			}

			world.wait(10 * time.Second)
		}

		assert.Equal(t, "too much", refused.status, http.StatusTooManyRequests)

		seconds := assert.Must(strconv.Atoi(refused.header.Get("Retry-After")))(t)
		assert.True(t, "some minutes, and not a day", seconds > 60 && seconds < 9000)

		minutes := (seconds + 59) / 60
		assert.Contains(t, refused.body, fmt.Sprintf("Probeer het over %d:%02d uur opnieuw", minutes/60, minutes%60), `value="10`)

		world.wait(time.Duration(seconds-30) * time.Second)
		assert.Equal(t, "not before", world.upload(t, owner, headers, 1<<20).status, http.StatusTooManyRequests)
		world.wait(30 * time.Second)
		assert.Equal(t, "but then", world.upload(t, owner, headers, 1<<20).status, http.StatusSeeOther)
	}
}

func TestDeletingGivesRoomBackToTheVisitor(t *testing.T) {
	t.Parallel()

	limits := bodies()
	world := startWith(t, 1000, 10<<20, &limits)
	owner := world.form(t, takesFiles)

	fill := func() (taken int) {
		t.Helper()

		for world.upload(t, owner, nil, 1<<20-world.next()).status == http.StatusSeeOther {
			taken++

			world.wait(10 * time.Second)
		}

		return taken
	}

	first := fill()
	assert.Equal(t, "nearly ten, with what is around the files", first, 9)
	assert.Must(world.store.Delete(t.Context(), &store.Filter{Chosen: []string{world.latest(t).UID}}, 1<<40))(t)
	assert.Equal(t, "one was deleted", fill(), 1)
	assert.Must(world.store.Delete(t.Context(), &store.Filter{}, 1<<40))(t)
	assert.Equal(t, "all were deleted", fill(), first)

	assert.OK(t, world.store.DeleteForm(t.Context(), owner.ID))
	owner = world.form(t, takesFiles)
	assert.Equal(t, "with their form", fill(), first)

	// Half a day later half of the room came back by itself, so deleting gives the other half and no more.
	_, latest, err := world.store.Count(t.Context(), &store.Filter{})
	assert.OK(t, err)
	world.wait(12 * time.Hour)

	later := fill()
	assert.True(t, fmt.Sprintf("half: %d", later), later == 4 || later == 5)
	assert.Must(world.store.Delete(t.Context(), &store.Filter{}, latest))(t)

	later = fill()
	assert.True(t, fmt.Sprintf("the other half: %d", later), later == 4 || later == 5)
}

func TestASecondClickTakesNoRoom(t *testing.T) {
	t.Parallel()

	limits := bodies()
	world := startWith(t, 1000, 10<<20, &limits)
	owner := world.form(t, takesFiles)

	for number := range 9 {
		for range 3 {
			assert.Equal(t, "status", world.upload(t, owner, nil, 1<<20-number).status, http.StatusSeeOther)
		}

		world.wait(time.Minute)
	}

	assert.Equal(t, "entries", world.count(t), 9)
}

func TestTheBudgetOfAVisitorIsASetting(t *testing.T) {
	t.Parallel()

	limits := bodies()

	for budget, want := range map[int64]int{0: 30, 1: 1, 5 << 20: 4} {
		world := startWith(t, 1000, budget, &limits)
		owner := world.form(t, takesFiles)
		taken := 0

		for number := range 30 {
			if world.upload(t, owner, nil, 1<<20-number).status == http.StatusSeeOther {
				taken++
			}

			world.wait(10 * time.Second)
		}

		assert.Equal(t, fmt.Sprintf("%d bytes", budget), taken, want)
	}
}

func TestOneVisitorDoesNotFillTheStorage(t *testing.T) {
	t.Parallel()

	world := start(t, 1000)
	owner := world.form(t, takesFiles)
	send := func(visitor, size int) int { return world.upload(t, owner, with(nil, visitor), size).status }

	taken := 0

	for number := range 40 {
		if send(1, 1<<20-number) == http.StatusSeeOther {
			taken++
		}

		world.wait(time.Minute)
	}

	assert.Equal(t, "the largest ones of a visitor", taken, 17)
	assert.Contains(t, world.refused(t), post.Greedy+" 23")
	assert.Equal(t, "a small one still fits", send(1, 1), http.StatusSeeOther)
	assert.Equal(t, "another visitor", send(251, 1<<20), http.StatusSeeOther)

	world.mutex.Lock()
	world.fail = store.ErrFull
	world.mutex.Unlock()

	for range 20 {
		assert.Equal(t, "what is not stored", send(251, 1<<20), http.StatusServiceUnavailable)
		world.wait(time.Minute)
	}

	world.mutex.Lock()
	world.fail = nil
	world.mutex.Unlock()
	assert.Equal(t, "is not counted", send(251, 1<<20-1), http.StatusSeeOther)
}

func TestAProxyThatHidesVisitorsDoesNotLockThemOut(t *testing.T) {
	t.Parallel()

	world := start(t, 100)
	owner := world.form(t, func(one *store.Form) { one.KeepAddress = true })

	for number := range 30 {
		assert.Equal(t, "status", world.send(t, owner, map[string]string{cameFor: ""}, "n", strconv.Itoa(number)).status, http.StatusSeeOther)
	}

	assert.Equal(t, "the address of a proxy is of no use", world.latest(t).Address, "")
	assert.True(t, "it is noticed", world.post.Blind())
	world.send(t, owner, nil, "n", "with")
	assert.Equal(t, "address", world.latest(t).Address, "198.51.100.7")
}

func (w *world) count(t *testing.T) int {
	t.Helper()

	return len(assert.Must(w.store.List(t.Context(), &store.Filter{}, 0, 1000))(t))
}

// Two people who answer the same are two entries, also when they sit next to each other.
func TestTheSameAnswerIsNotTheSameEntry(t *testing.T) {
	t.Parallel()

	const answers = "coming=yes&day=2026-12-27&agree=I+have+read+the+rules+of+the+house+and+will+follow+them+as+long+as+I+am+there&to=info%40example.org"

	world := start(t, 1000)
	owner := world.form(t, nil)
	send := func(body string, headers map[string]string) {
		t.Helper()
		assert.Equal(t, "status", world.call(t, http.MethodPost, post.Prefix+owner.Key, headers, body).status, http.StatusSeeOther)
	}

	for range 3 {
		send(answers, nil)
	}

	assert.Equal(t, "a poll", world.count(t), 3)

	const written = "message=Hello&email=ann%40example.org"

	send(written, nil)
	send(written, with(nil, 1))
	send(written, map[string]string{agent: firefox + " x"})
	send(written, map[string]string{cameFor: ""})
	send(written, map[string]string{cameFor: ""})
	assert.Equal(t, "other visitors, and those who nobody can tell apart", world.count(t), 8)
	send(written+"&_website=x", nil)
	assert.Equal(t, "a program that sends the same", world.latest(t).State, store.Suspected)
	assert.Equal(t, "is another entry", world.count(t), 9)
}

func TestASecondClickIsOneEntry(t *testing.T) {
	t.Parallel()

	world := start(t, 1000)
	owner := world.form(t, nil)

	for range 2 {
		world.send(t, owner, nil, "message", "Hello", "email", "ann@example.org")
	}

	assert.Equal(t, "with a mail address", []int{world.count(t), world.latest(t).Copies}, []int{1, 2})

	for range 2 {
		world.send(t, owner, nil, "coming", "yes", "_once", "k3v9")
	}

	assert.Equal(t, "with a value of its own", []int{world.count(t), world.latest(t).Copies}, []int{2, 2})
	assert.Equal(t, "which the owner does not see", len(world.latest(t).Fields), 1)
	world.send(t, owner, nil, "coming", "no", "_once", "k3v9")
	world.send(t, owner, nil, "coming", "yes", "_once", "k3v8")
	assert.Equal(t, "something else in it, or another page", world.count(t), 4)

	world.mutex.Lock()
	world.fail = store.ErrFull
	world.mutex.Unlock()

	once := regexp.MustCompile(`name="_once" value="([^"]+)"`)
	given := once.FindStringSubmatch(world.send(t, owner, nil, "coming", "yes").body)
	other := once.FindStringSubmatch(world.send(t, owner, nil, "coming", "yes").body)
	assert.True(t, "what goes back has a value of its own", len(given) == 2 && len(other) == 2 && given[1] != other[1])
	assert.Equal(t, "and keeps one", once.FindStringSubmatch(world.send(t, owner, nil, "coming", "yes", "_once", "k3v7").body)[1], "k3v7")
}

func TestKnowsEveryLanguage(t *testing.T) {
	t.Parallel()

	world := start(t, 10)
	owner := world.form(t, nil)

	for accepted, want := range map[string]string{
		"nl": "nl", "de-CH": "de", "fr;q=0.9": "fr", "es": "es", "it": "it", "pt-BR,en": "pt", "pl": "pl", "": "en", "xx,yy-ZZ,*": "en", "ja,FR": "fr",
	} {
		got := world.call(t, http.MethodGet, post.Prefix+owner.Key+"/sent", map[string]string{languages: accepted}, "")
		assert.Contains(t, got.body, `<html lang="`+want+`">`)
	}
}

func FuzzAnyEntryIsStoredOrRefused(f *testing.F) {
	f.Add(pairs, []byte("a=1&_next=//x"), site)
	f.Add("multipart/form-data; boundary=x", []byte("--x\r\nContent-Disposition: form-data; name=\"a\"\r\n\r\n1\r\n--x--"), "null")

	storage := assert.Must(store.Open(f.Context(), store.Options{Directory: f.TempDir()}))(f)
	f.Cleanup(func() { assert.OK(f, storage.Close()) })

	owner := &store.Form{Name: "x", Uploads: true, JudgeText: true, KeepAddress: true}
	id := assert.Must(storage.CreateForm(f.Context(), owner))(f)
	found := assert.Must(storage.Form(f.Context(), id))(f)
	public := assert.Must(post.New(storage, &post.Options{
		Limits: post.Limits{Upload: 1 << 10, Rate: 10000, Share: bodies()},
		Log:    slog.New(slog.DiscardHandler), Now: time.Now,
	}))(f)

	f.Fuzz(func(t *testing.T, kind string, body []byte, origin string) {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, post.Prefix+found.Key, bytes.NewReader(body))
		request.Header.Set(kindHeader, kind)
		request.Header.Set(originHeader, origin)

		recorder := &deadlines{httptest.NewRecorder()}
		public.ServeHTTP(recorder, request)

		switch recorder.Code {
		case http.StatusSeeOther:
			assert.True(t, "a place to go", strings.HasPrefix(recorder.Header().Get("Location"), post.Prefix+found.Key))
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity, http.StatusTooManyRequests:
		default:
			t.Errorf("status %d", recorder.Code)
		}
	})
}

type deadlines struct{ *httptest.ResponseRecorder }

func (deadlines) SetReadDeadline(time.Time) error { return nil }
