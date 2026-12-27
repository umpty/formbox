// Package post takes what people send with a form, and answers when it is stored.
package post

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/binary"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/umpty/formbox/internal/door"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/share"
	"github.com/umpty/formbox/internal/spam"
	"github.com/umpty/formbox/internal/store"
	"github.com/umpty/formbox/internal/visitor"
)

// Prefix is the start of the path of every form.
const Prefix = "/f/"

const (
	sentPath   = "/sent"
	flushTime  = 5 * time.Second
	restTime   = time.Second
	retryAfter = time.Minute
	mostFields = 200
	mostFiles  = 20
	// TextBytes is the largest text of one entry, with the names of the fields.
	TextBytes = 256 << 10
	// encoded is how much larger a text gets on its way: three bytes for each one.
	encoded = 3
	// returnedBytes and returnedFields are how much a visitor gets back of a text that is too large.
	returnedBytes  = 1 << 20
	returnedFields = 1000
	// skipBytes is how much of an entry that is refused is still taken before the answer.
	skipBytes = 256 << 20
	// copies is how often a text is in memory while it is taken out of an entry.
	copies = 4
	// restBytes is what an entry has around its text and its files.
	restBytes = 4 << 10
)

// The fields that are for formbox and not for the owner.
const (
	// TrapField is hidden from people. Programs fill it in.
	TrapField = "_website"
	// NextField is where the visitor goes afterwards.
	NextField = "_next"
	// LanguageField is the language of the answer.
	LanguageField = "_lang"
	// OnceField has a value that is different each time that somebody opens the page. The same one means the same entry.
	OnceField = "_once"
	otherTrap = "_gotcha"
)

const (
	// clickTime is how long the same content of the same visitor counts as a second click, and onceTime with OnceField.
	clickTime = 10 * time.Second
	onceTime  = time.Hour
	longOnce  = 200
)

// The reasons to refuse an entry, as the pages of the owner show them.
const (
	TooLarge   = "too large"
	TooMany    = "too many at once"
	TooFast    = "too many per minute"
	Alone      = "too many from one visitor"
	Greedy     = "too much from one visitor in a day"
	Full       = "storage full"
	Part       = "part of the storage full"
	Incomplete = "cut off"
	Damaged    = "not a form"
	Files      = "files, which this form does not take"
	ManyFiles  = "too many files"
	Broken     = "not stored"
)

//go:embed pages/*.html
var pages embed.FS

// Limits say how much is accepted.
type Limits struct {
	// Upload is the largest size of all files of an entry.
	Upload int64
	// Rate is how many entries a form takes per minute in the long run, before they are suspected.
	Rate int
	// Storage is the largest size of the data, or zero.
	Storage int64
	// Visitor is how many bytes one visitor can store in a day. Zero means no limit, and Usual that it depends on the others.
	Visitor int64
	// Share divides the memory and the places among the forms.
	Share share.Limits
}

// Body is the largest size of an entry on its way.
func (l *Limits) Body() int64 { return TextBytes*encoded + l.Upload }

// Usual lets the size of the storage and of the largest entry say how much one visitor can store.
const Usual = -1

// budget is how much one visitor can store in a day. The largest entry always fits once.
func (l *Limits) budget() int64 {
	if l.Visitor == 0 {
		return math.MaxInt64
	}

	if l.Visitor > 0 {
		return max(l.Visitor, l.Body())
	}

	budget := largestEntries * l.Body()
	if l.Storage > 0 {
		budget = min(budget, l.Storage/budgetShare)
	}

	return max(budget, l.Body())
}

// Store is what is needed of the storage.
type Store interface {
	FormByKey(ctx context.Context, key string) (store.Form, error)
	Add(arrival *store.Arrival) (string, error)
	Refuse(ctx context.Context, formID int64, reason string, count int64) error
}

// Post is the public side of the server.
type Post struct {
	store  Store
	limits *Limits
	public string
	tokens string
	style  string
	texts  map[string]words
	log    *slog.Logger
	now    func() time.Time

	pages  *template.Template
	room   *share.Room
	shares *shares
	// secret makes hashes that say nothing once the program ended.
	secret []byte
	// blind is set when entries come through a proxy that does not say from whom.
	blind atomic.Bool

	mutex   sync.Mutex
	refused map[refusal]int64
}

type refusal struct {
	form   int64
	reason string
}

// Options are what is needed besides the storage.
type Options struct {
	Limits Limits
	// Public is the address of the server, and Tokens and Style the paths of the stylesheets for the answers.
	Public string
	Tokens string
	Style  string
	Log    *slog.Logger
	Now    func() time.Time
}

// New prepares the public side.
func New(storage Store, options *Options) (*Post, error) {
	parsed, err := template.New("").ParseFS(pages, "pages/*.html")
	if err != nil {
		return nil, fmt.Errorf("pages: %w", err)
	}

	texts, err := languages()
	if err != nil {
		return nil, err
	}

	return &Post{
		store: storage, limits: &options.Limits, public: options.Public, tokens: options.Tokens, style: options.Style, texts: texts, log: options.Log, now: options.Now, pages: parsed,
		room: share.New(&options.Limits.Share), shares: newShares(options.Limits.Rate, options.Limits.budget(), options.Now), secret: []byte(rand.Text()), refused: map[refusal]int64{},
	}, nil
}

// Deleted gives the room of entries back to those who sent them.
func (p *Post) Deleted(uids []string) { p.shares.deleted(uids) }

// Blind tells whether entries came through a proxy that does not say from whom.
func (p *Post) Blind() bool { return p.blind.Load() }

// Run writes down what was refused, every few seconds and at the end.
// An attacker could otherwise cause a write to the disk with every request.
func (p *Post) Run(ctx context.Context) {
	ticker := time.NewTicker(flushTime)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			p.flush(ctx)
		case <-ctx.Done():
			p.flush(context.WithoutCancel(ctx))

			return
		}
	}
}

func (p *Post) flush(ctx context.Context) {
	p.mutex.Lock()
	refused := p.refused
	p.refused = map[refusal]int64{}
	p.mutex.Unlock()

	for one, count := range refused {
		p.log.Warn("entries were refused", "form", one.form, "reason", one.reason, "count", count)

		if err := p.store.Refuse(ctx, one.form, one.reason, count); err != nil {
			p.log.Error("refusals are not written down", "form", one.form, "reason", one.reason, "error", err)
			p.count(one, count)
		}
	}
}

func (p *Post) count(one refusal, count int64) {
	p.mutex.Lock()
	defer p.mutex.Unlock()

	p.refused[one] += count
}

// visit is one request to a form.
type visit struct {
	writer  http.ResponseWriter
	request *http.Request
	form    *store.Form
	visitor visitor.Visitor
	origin  string
	filled  *form.Form
	next    string
	said    string
	once    string
	trapped bool
	// wait is how long it takes until the same entry fits, when that is known.
	wait time.Duration
	// place is what the body takes while it is on its way.
	place *share.Body
}

// ServeHTTP takes one entry, or shows that one was taken.
func (p *Post) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	header := writer.Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Referrer-Policy", "no-referrer")
	header.Set("Cache-Control", "no-store")
	header.Set("Content-Security-Policy", policy(nil))

	key, rest, _ := strings.Cut(strings.TrimPrefix(request.URL.Path, Prefix), "/")
	visit := &visit{writer: writer, request: request, visitor: visitor.Of(request), origin: origin(request)}

	found, err := p.store.FormByKey(request.Context(), key)

	switch {
	case errors.Is(err, store.ErrNotFound):
		hurry(writer)
		p.answer(visit, http.StatusNotFound, sayMissing)

		return
	case err != nil:
		p.log.Error("a form is not found", "error", err)
		hurry(writer)
		p.answer(visit, http.StatusServiceUnavailable, sayLater)

		return
	}

	visit.form = &found
	p.allow(visit)

	switch {
	case rest == "" && request.Method == http.MethodPost:
		p.take(visit) //nolint:contextcheck // the visit holds the request with its context
	case "/"+rest == sentPath && request.Method == http.MethodGet:
		p.answer(visit, http.StatusOK, saySent)
	case rest == "":
		hurry(writer)
		header.Set("Allow", http.MethodPost)
		p.answer(visit, http.StatusMethodNotAllowed, sayVisit)
	default:
		hurry(writer)
		p.answer(visit, http.StatusNotFound, sayMissing)
	}
}

// policy is what the answers may do. An entry that is sent again can end on a page of the owner, and some browsers
// also hold a redirect against the policy.
func policy(sites []string) string {
	allowed := []string{"'self'"}

	for _, site := range sites {
		allowed = append(allowed, site)

		if scheme, host, _ := strings.Cut(site, "://"); strings.HasPrefix(host, prefixWWW) {
			allowed = append(allowed, scheme+"://"+strings.TrimPrefix(host, prefixWWW))
		} else {
			allowed = append(allowed, scheme+"://"+prefixWWW+host)
		}
	}

	return "default-src 'none'; style-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action " + strings.Join(allowed, " ")
}

// allow lets a script on one of the sites of the form read the answer.
func (p *Post) allow(visit *visit) {
	header := visit.writer.Header()
	header.Set("Content-Security-Policy", policy(visit.form.Sites))
	header.Add("Vary", "Origin")

	if visit.origin != "" && p.isHome(visit) {
		header.Set("Access-Control-Allow-Origin", visit.origin)
	}
}

// isHome tells whether an entry comes from a site of the form. The page that gives an entry back counts too.
func (p *Post) isHome(visit *visit) bool {
	return len(visit.form.Sites) == 0 || visit.origin == p.public || isSite(visit.form, visit.origin)
}

const prefixWWW = "www."

// isSite tells whether an address is on a site of the form. With and without www, and with and without encryption, it is
// the same site.
func isSite(owner *store.Form, origin string) bool {
	return slices.ContainsFunc(owner.Sites, func(site string) bool { return siteOf(site) == siteOf(origin) })
}

func siteOf(origin string) string {
	scheme, host, _ := strings.Cut(strings.ToLower(origin), "://")

	return strings.TrimPrefix(strings.TrimSuffix(host, map[string]string{"http": ":80", "https": ":443"}[scheme]), prefixWWW)
}

// origin returns the site that a request says it comes from. Some browsers hide it.
func origin(request *http.Request) string {
	for _, text := range []string{request.Header.Get("Origin"), request.Header.Get("Referer")} {
		if parsed, err := url.Parse(text); err == nil && parsed.Host != "" && (parsed.Scheme == "https" || parsed.Scheme == "http") {
			return parsed.Scheme + "://" + strings.ToLower(parsed.Host)
		}
	}

	return ""
}

func (p *Post) take(visit *visit) {
	owner := share.Owner{Key: visit.form.ID, Visitor: visit.visitor.Household()}

	if visit.visitor.Shared {
		p.blind.Store(true)
	}

	visit.place = p.room.Body(visit.writer, owner)
	defer visit.place.Leave()

	body, err := p.read(visit)
	if err != nil {
		p.unread(visit, err, body)

		return
	}

	filled, err := form.Read(visit.request.Header.Get("Content-Type"), body, form.Limits{Text: TextBytes, Fields: mostFields, Files: mostFiles})
	if err != nil {
		p.salvage(visit, bytes.NewReader(body))
		p.refuse(visit, reasonOf(err))

		return
	}

	p.fill(visit, filled)

	switch {
	case len(filled.Files) > 0 && !visit.form.Uploads:
		p.refuse(visit, Files)
	case filled.Empty():
		p.answer(visit, http.StatusUnprocessableEntity, sayEmpty)
	default:
		p.keep(visit)
	}
}

// fill takes out what is for formbox and not for the owner.
func (*Post) fill(visit *visit, filled *form.Form) {
	visit.filled = filled
	visit.next, visit.said = filled.Take(NextField), filled.Take(LanguageField)
	visit.once = filled.Take(OnceField)
	visit.trapped = filled.Take(TrapField)+filled.Take(otherTrap) != ""
}

func reasonOf(err error) string {
	switch {
	case errors.Is(err, form.ErrText), errors.Is(err, form.ErrFields):
		return TooLarge
	case errors.Is(err, form.ErrFiles):
		return ManyFiles
	default:
		return Damaged
	}
}

// read takes the body, which has to share the memory with others when it is not small.
func (p *Post) read(visit *visit) ([]byte, error) {
	limit := int64(TextBytes * encoded)
	if visit.form.Uploads {
		limit = p.limits.Body()
	}

	if visit.request.ContentLength > limit {
		return nil, share.ErrLarge
	}

	return visit.place.Read(visit.request.Body, visit.request.ContentLength, limit, func() { door.Claim(visit.request.Context()) }) //nolint:wrapcheck // unread looks into it
}

// unread answers when the body is not taken. The rest of it has to arrive first, or many browsers show no answer.
func (p *Post) unread(visit *visit, err error, begun []byte) {
	reason := Incomplete

	switch {
	case errors.Is(err, share.ErrLarge):
		reason = TooLarge

		// The text of an entry whose files are too large is worth as much as any other.
		if visit.place.Hold(returnedBytes*copies, func() {}) == nil {
			p.salvage(visit, io.MultiReader(bytes.NewReader(begun), visit.place.Arriving(visit.request.Body)))
		}
	case errors.Is(err, share.ErrBusy):
		reason = TooMany

		p.salvage(visit, io.MultiReader(bytes.NewReader(begun), broken{}))
	}

	if reason != Incomplete {
		door.Unclaim(visit.request.Context())

		if err := visit.place.Skip(visit.request.Body, skipBytes); err != nil {
			p.log.Debug("the rest of an entry did not come", "error", err)
		}
	}

	p.refuse(visit, reason)
}

// broken stands for what did not come.
type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// salvage finds the text for the visitor, who gets it back.
func (p *Post) salvage(visit *visit, body io.Reader) {
	if found := form.Salvage(visit.request.Header.Get("Content-Type"), body, form.Limits{Text: returnedBytes, Fields: returnedFields}); found != nil {
		p.fill(visit, found)
	}
}

func (p *Post) keep(visit *visit) {
	clues := p.judge(visit)

	hurried, problem := p.shares.spend(visit.form.ID, &visit.visitor, spam.Sum(clues) >= spam.Enough)
	if problem != "" {
		p.refuse(visit, problem)

		return
	}

	if hurried {
		clues = append(clues, spam.Certain(spam.Flood))
	}

	size := weight(visit.filled)

	wait, taken := p.shares.store(&visit.visitor, size)
	if !taken {
		visit.wait = wait
		p.refuse(visit, Greedy)

		return
	}

	uid, err := p.store.Add(p.arrival(visit, clues))
	if err != nil {
		p.shares.back(&visit.visitor, size)
	} else {
		p.shares.keep(uid, &visit.visitor, size)
	}

	switch {
	case errors.Is(err, store.ErrPart):
		p.refuse(visit, Part)
	case errors.Is(err, store.ErrFull):
		p.refuse(visit, Full)
	case err != nil:
		p.log.Error("an entry is not stored", "form", visit.form.ID, "error", err)
		p.refuse(visit, Broken)
	default:
		p.thank(visit)
	}
}

// weight is about what an entry takes in the storage. The text is there twice.
func weight(filled *form.Form) int64 {
	size := restBytes
	for _, field := range filled.Fields {
		size += len(field.Name+field.Value) + len(field.Name+field.Value)
	}

	for _, file := range filled.Files {
		size += len(file.Content)
	}

	return int64(size)
}

func (p *Post) arrival(visit *visit, clues []spam.Clue) *store.Arrival {
	title, excerpt := visit.filled.Summary()
	arrival := &store.Arrival{
		Form: visit.form, ReceivedAt: p.now(), Fields: visit.filled.Fields, Files: visit.filled.Files, Title: title, Excerpt: excerpt,
		Clues: clues, Suspected: spam.Sum(clues) >= spam.Enough, Site: visit.origin,
	}
	arrival.Digest, arrival.Again = p.same(visit)

	if visit.form.KeepAddress && !visit.visitor.Shared {
		arrival.Address = visit.visitor.Address
	}

	return arrival
}

func (p *Post) judge(visit *visit) []spam.Clue {
	var clues []spam.Clue

	for _, one := range []struct {
		holds bool
		kind  string
	}{
		{visit.trapped, spam.Trap},
		{visit.origin != "" && !p.isHome(visit), spam.Elsewhere},
	} {
		if one.holds {
			clues = append(clues, spam.Certain(one.kind))
		}
	}

	header := visit.request.Header

	return append(clues, spam.Judge(&spam.Message{
		Fields: visit.filled.Fields, Words: visit.form.Words, Text: visit.form.JudgeText,
		Browser: &spam.Browser{Origin: visit.origin, Language: header.Get("Accept-Language"), Agent: header.Get("User-Agent")},
	})...)
}

// same recognizes a second click: a hash of the entry with who sent it, and how long the same one is no new entry. Two
// people often give the same answer, also from one address, so in doubt every entry stands for itself.
func (p *Post) same(visit *visit) (digest []byte, again time.Duration) {
	switch {
	case visit.once != "" && len(visit.once) <= longOnce:
		again = onceTime
	case !visit.visitor.Shared && isPersonal(visit.filled):
		again = clickTime
	}

	sum := hmac.New(sha256.New, p.secret)
	// Every part has its length in front, so that no two contents look alike.
	content := func(part []byte) {
		var length [8]byte

		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		sum.Write(length[:])
		sum.Write(part)
	}
	add := func(parts ...string) {
		for _, part := range parts {
			content([]byte(part))
		}
	}

	header := visit.request.Header
	add(visit.visitor.Address, header.Get("User-Agent"), header.Get("Accept-Language"), visit.once, strconv.FormatBool(visit.trapped))

	for _, field := range visit.filled.Fields {
		add("field", field.Name, field.Value)
	}

	for _, file := range visit.filled.Files {
		add("file", file.Field, file.Name, file.Type)
		content(file.Content)
	}

	return sum.Sum(nil), again
}

// isPersonal tells whether an entry has something that two people do not both send: a file or their mail address. The
// answers of a poll have none, and neither has a date, a rating or a consent.
func isPersonal(filled *form.Form) bool {
	return len(filled.Files) > 0 || slices.ContainsFunc(filled.Fields, func(field form.Field) bool {
		return strings.Contains(strings.ToLower(field.Name), "mail") && strings.Contains(field.Value, "@")
	})
}

func (p *Post) refuse(visit *visit, reason string) {
	p.count(refusal{visit.form.ID, reason}, 1)
	hurry(visit.writer)
	door.Unclaim(visit.request.Context())

	status, say := http.StatusServiceUnavailable, sayLater

	switch reason {
	case TooLarge, ManyFiles:
		status, say = http.StatusRequestEntityTooLarge, sayLarge
	case TooFast, Alone, TooMany:
		status, say = http.StatusTooManyRequests, sayBusy
	case Greedy:
		status, say = http.StatusTooManyRequests, sayWait(visit.wait)
	case Incomplete:
		status = http.StatusBadRequest
	case Damaged:
		status, say = http.StatusBadRequest, sayDamaged
	case Files:
		status, say = http.StatusUnprocessableEntity, sayFiles
	default:
	}

	if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
		wait := cmp.Or(visit.wait, retryAfter)
		visit.writer.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
	}

	p.answer(visit, status, say)
}

// hurry leaves little time for a body that nobody wants. The HTTP server reads it after the answer.
func hurry(writer http.ResponseWriter) {
	if err := http.NewResponseController(writer).SetReadDeadline(time.Now().Add(restTime)); err != nil {
		writer.Header().Set("Connection", "close")
	}
}
