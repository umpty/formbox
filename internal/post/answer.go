package post

import (
	"crypto/rand"
	_ "embed" // the texts
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/visible"
)

const (
	fallback  = "en"
	longInput = 100
	kindJSON  = "application/json"
)

//go:embed texts.json
var texts []byte

// words are the texts of the answers in one language.
type words struct {
	Sent    string `json:"sent"`
	Missing string `json:"missing"`
	Visit   string `json:"visit"`
	Later   string `json:"later"`
	Busy    string `json:"busy"`
	Large   string `json:"large"`
	Damaged string `json:"damaged"`
	Files   string `json:"files"`
	Empty   string `json:"empty"`
	Wait    string `json:"wait"`
	Yours   string `json:"yours"`
	Again   string `json:"again"`
	Back    string `json:"back"`
	Choose  string `json:"choose"`
}

func languages() (map[string]words, error) {
	var all map[string]words

	if err := json.Unmarshal(texts, &all); err != nil {
		return nil, fmt.Errorf("texts: %w", err)
	}

	return all, nil
}

type say func(*words) string

func saySent(text *words) string    { return text.Sent }
func sayMissing(text *words) string { return text.Missing }
func sayVisit(text *words) string   { return text.Visit }
func sayLater(text *words) string   { return text.Later }
func sayBusy(text *words) string    { return text.Busy }
func sayLarge(text *words) string   { return text.Large }
func sayDamaged(text *words) string { return text.Damaged }
func sayFiles(text *words) string   { return text.Files }
func sayEmpty(text *words) string   { return text.Empty }

// sayWait names the time in hours and minutes, rounded up, which no language has to put into the plural.
func sayWait(wait time.Duration) say {
	minutes := int(math.Ceil(wait.Minutes()))

	return func(text *words) string {
		return strings.ReplaceAll(text.Wait, "{time}", fmt.Sprintf("%d:%02d", minutes/perHour, minutes%perHour))
	}
}

const perHour = 60

type shownField struct {
	Name  string
	Label string
	Value string
	Long  bool
}

type page struct {
	Language string
	Title    string
	Tokens   string
	Style    string
	Action   string
	Text     words
	Fields   []shownField
	Hidden   []form.Field
	Files    bool
	Site     string
	SiteName string
}

// language chooses what the form asks for, or else the first language of the browser that there is.
func (p *Post) language(visit *visit) string {
	wanted := []string{visit.said, visit.request.URL.Query().Get("lang")}
	for part := range strings.SplitSeq(visit.request.Header.Get("Accept-Language"), ",") {
		wanted = append(wanted, part)
	}

	for _, one := range wanted {
		one, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(one)), ";")
		one, _, _ = strings.Cut(one, "-")

		if _, known := p.texts[one]; known {
			return one
		}
	}

	return fallback
}

// answer tells the visitor how it went. When it went wrong, he gets back what he wrote, and can send it again.
func (p *Post) answer(visit *visit, status int, say say) {
	language := p.language(visit)
	text := p.texts[language]

	if wantsJSON(visit.request) {
		p.answerJSON(visit, status, say(&text))

		return
	}

	shown := page{Language: language, Title: say(&text), Tokens: p.tokens, Style: p.style, Text: text}

	if visit.form != nil {
		shown.Action = Prefix + visit.form.Key
		if len(visit.form.Sites) > 0 {
			shown.Site = visit.form.Sites[0]
			_, shown.SiteName, _ = strings.Cut(shown.Site, "://")
		}
	}

	if visit.filled != nil {
		shown.Files = len(visit.filled.Files) > 0 && visit.form.Uploads
		shown.Hidden = hiddenFields(visit)

		for _, field := range visit.filled.Fields {
			shown.Fields = append(shown.Fields, shownField{
				Name: field.Name, Label: visible.Text(field.Name, ""), Value: field.Value,
				Long: len(field.Value) > longInput || strings.ContainsAny(field.Value, "\r\n"),
			})
		}
	}

	var written strings.Builder
	if err := p.pages.ExecuteTemplate(&written, "answer.html", shown); err != nil {
		p.log.Error("an answer is not shown", "error", err)
	}

	visit.writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	visit.writer.WriteHeader(status)
	write(visit.writer, written.String())
}

func hiddenFields(visit *visit) []form.Field {
	var hidden []form.Field

	once := visit.once
	if once == "" {
		once = rand.Text()
	}

	for _, one := range []form.Field{{Name: NextField, Value: visit.next}, {Name: LanguageField, Value: visit.said}, {Name: OnceField, Value: once}} {
		if one.Value != "" {
			hidden = append(hidden, one)
		}
	}

	return hidden
}

// wantsJSON finds scripts, also those that forgot to say so. They could not read the page behind a redirect.
func wantsJSON(request *http.Request) bool {
	return strings.Contains(request.Header.Get("Accept"), kindJSON) || request.Header.Get("Sec-Fetch-Mode") == "cors"
}

func (p *Post) answerJSON(visit *visit, status int, text string) {
	kind := "application/problem+json"
	content := map[string]any{"type": "about:blank", "title": text, "status": status}

	if status == http.StatusOK {
		kind = kindJSON
		content = map[string]any{"ok": true}
	}

	body, err := json.Marshal(content)
	if err != nil {
		p.log.Error("an answer is not shown", "error", err)
	}

	visit.writer.Header().Set("Content-Type", kind)
	visit.writer.WriteHeader(status)
	write(visit.writer, string(body)+"\n")
}

func write(writer io.Writer, text string) {
	if _, err := io.WriteString(writer, text); err != nil {
		// The visitor is gone, and there is nobody else to tell.
		return
	}
}

// thank sends the visitor on, so that a reload does not send the form again.
func (p *Post) thank(visit *visit) {
	if wantsJSON(visit.request) {
		p.answer(visit, http.StatusOK, saySent)

		return
	}

	to := destination(visit)
	if to == "" {
		to = visit.form.Thanks
	}

	if to == "" {
		to = Prefix + visit.form.Key + sentPath + "?lang=" + p.language(visit)
	}

	http.Redirect(visit.writer, visit.request, to, http.StatusSeeOther)
}

// destination returns the address that came with the form, when the visitor may be sent there. Only the sites of the
// form are known to belong to the owner. Anything else would lend the name of this server to strangers.
func destination(visit *visit) string {
	parsed, valid := parse(visit.next)
	if !valid {
		return ""
	}

	if isPath(visit.next) && isSite(visit.form, visit.origin) {
		return visit.origin + visit.next
	}

	// Nobody is sent to a page without encryption when the owner named one with it.
	named := func(site string) bool { return strings.HasPrefix(site, strings.ToLower(parsed.Scheme)+"://") }
	if slices.ContainsFunc(visit.form.Sites, named) && isSite(visit.form, parsed.Scheme+"://"+parsed.Host) {
		return visit.next
	}

	return ""
}

// isPath finds addresses that stay on a site. With a second slash, of either kind, it would be the name of another one.
func isPath(address string) bool {
	return address[0] == '/' && (len(address) == 1 || address[1] != '/' && address[1] != '\\')
}

// parse refuses what browsers read in another way than this program does.
func parse(address string) (*url.URL, bool) {
	if address == "" || strings.ContainsFunc(address, func(letter rune) bool { return letter <= ' ' || letter == '\\' || letter == 0x7f }) {
		return nil, false
	}

	parsed, err := url.Parse(address)

	return parsed, err == nil && parsed.User == nil && parsed.Opaque == ""
}
