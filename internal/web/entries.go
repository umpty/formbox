package web

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/store"
)

const (
	onePage    = 50
	entryPage  = "entries"
	everything = "all"
	longSearch = 200
)

// The things that can be done with entries.
const (
	doDelete = "delete"
	doGood   = "good"
	doSpam   = "spam"
)

type stateLink struct {
	Label   string
	Count   int64
	Address string
	Current bool
}

type entriesContent struct {
	Filter  filterView
	Forms   []store.FormState
	States  []stateLink
	Lines   []lineView
	Older   string
	Entry   *entryView
	Exports []link
	None    bool
}

type link struct{ Label, Address string }

type lineView struct {
	store.Line

	Address string
	Current bool
}

type entryView struct {
	store.Entry

	Goes  string
	Close string
}

// filterView is what the address of a list says.
type filterView struct {
	Form  int64
	State string
	Text  string
}

func filterOf(values url.Values) filterView {
	view := filterView{Form: parseID(values.Get("form")), State: values.Get("state"), Text: strings.TrimSpace(values.Get("q"))}
	if !slices.Contains([]string{store.New, store.Done, store.Suspected, everything}, view.State) {
		view.State = store.New
	}

	view.Text = view.Text[:min(len(view.Text), longSearch)]

	return view
}

func (f filterView) filter() *store.Filter {
	filter := &store.Filter{FormID: f.Form, State: f.State, Text: f.Text}
	if f.State == everything {
		filter.State = ""
	}

	return filter
}

// query writes the filter into an address. More values are added in pairs.
func (f filterView) query(more ...string) string {
	values := url.Values{}
	if f.Form != 0 {
		values.Set("form", strconv.FormatInt(f.Form, 10))
	}

	if f.State != store.New {
		values.Set("state", f.State)
	}

	if f.Text != "" {
		values.Set("q", f.Text)
	}

	for index := 0; index+1 < len(more); index += 2 {
		values.Set(more[index], more[index+1])
	}

	if len(values) == 0 {
		return ""
	}

	return "?" + values.Encode()
}

func (w *Web) showEntries(writer http.ResponseWriter, request *http.Request) error {
	content, err := w.entries(request, "")
	if err != nil {
		return err
	}

	return w.show(writer, request, entryPage, &page{Title: "Entries", Section: entryPage, Data: content})
}

func (w *Web) entries(request *http.Request, open string) (*entriesContent, error) {
	values := request.URL.Query()
	view := filterOf(values)
	before := parseID(values.Get("before"))

	forms, err := w.store.Forms(request.Context())
	if err != nil {
		return nil, err //nolint:wrapcheck // the storage says what it was doing
	}

	lines, err := w.store.List(request.Context(), view.filter(), before, onePage+1)
	if err != nil {
		return nil, err //nolint:wrapcheck // the storage says what it was doing
	}

	content := &entriesContent{Filter: view, Forms: forms, States: states(view, forms)}

	if len(lines) > onePage {
		lines = lines[:onePage]
		content.Older = "/" + view.query("before", strconv.FormatInt(lines[onePage-1].ID, 10))
	}

	more := []string{}
	if before != 0 {
		more = []string{"before", strconv.FormatInt(before, 10)}
	}

	for index := range lines {
		uid := lines[index].UID
		content.Lines = append(content.Lines, lineView{Line: lines[index], Address: entriesPath + "/" + uid + view.query(more...), Current: uid == open})
	}

	content.None = len(forms) == 0

	if view.Form != 0 && len(lines) > 0 {
		content.Exports = []link{{"CSV", "/export" + view.query("as", "csv")}, {"JSON", "/export" + view.query("as", "json")}}
	}

	return content, nil
}

func states(view filterView, forms []store.FormState) []stateLink {
	links := []stateLink{{Label: "New"}, {Label: "Done"}, {Label: "Suspected"}, {Label: "All"}}
	names := []string{store.New, store.Done, store.Suspected, everything}

	for index := range forms {
		form := &forms[index]
		if view.Form == 0 || view.Form == form.ID {
			links[0].Count += form.New
			links[1].Count += form.Done
			links[2].Count += form.Suspected
			links[3].Count += form.New + form.Done + form.Suspected
		}
	}

	for index, name := range names {
		links[index].Current = name == view.State
		links[index].Address = "/" + filterView{Form: view.Form, State: name, Text: view.Text}.query()
	}

	return links
}

func (w *Web) showEntry(writer http.ResponseWriter, request *http.Request) error {
	entry, err := w.store.Entry(request.Context(), request.PathValue("uid"))
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	// A link in a mail has no filter. The list then shows what lies around the entry.
	if request.URL.RawQuery == "" && entry.State != store.New {
		request.URL.RawQuery = "state=" + entry.State
	}

	content, err := w.entries(request, entry.UID)
	if err != nil {
		return err
	}

	content.Entry = &entryView{Entry: entry, Goes: remaining(entry.Remains), Close: "/" + content.Filter.query()}

	return w.show(writer, request, entryPage, &page{Title: titleOf(&entry.Line), Section: entryPage, Data: content})
}

func titleOf(line *store.Line) string {
	if line.Title == "" {
		return "Entry"
	}

	return line.Title
}

func remaining(left time.Duration) string {
	const day = 24 * time.Hour

	switch {
	case left == 0:
		return ""
	case left < day:
		return "today"
	default:
		return "in " + number(int64((left+day-1)/day), "day", "days")
	}
}

// changeEntries does something with the chosen entries, or with all that the filter finds up to the latest on the page.
func (w *Web) changeEntries(writer http.ResponseWriter, request *http.Request) error {
	if err := request.ParseForm(); err != nil {
		return w.problem(writer, request, http.StatusBadRequest, "The form is damaged")
	}

	view := filterOf(request.PostForm)
	back := "/" + view.query()
	filter := &store.Filter{Chosen: request.PostForm["uid"]}

	if request.PostForm.Get("all") != "" {
		filter = view.filter()
	} else if len(filter.Chosen) == 0 {
		return redirect(writer, request, back)
	}

	do := request.Form.Get("do")
	if do == doDelete {
		return w.askToDelete(writer, request, view, filter)
	}

	state, known := map[string]string{store.Done: store.Done, store.New: store.New, doGood: store.New, doSpam: store.Suspected}[do]
	if !known {
		return w.problem(writer, request, http.StatusBadRequest, "The form is damaged")
	}

	_, latest, err := w.store.Count(request.Context(), filter)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if _, err := w.store.Move(request.Context(), filter, latest, state); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return redirect(writer, request, back)
}

type hiddenField struct{ Name, Value string }

type confirmContent struct {
	Text   string
	Path   string
	Fields []hiddenField
	Do     string
	Back   string
}

func (w *Web) askToDelete(writer http.ResponseWriter, request *http.Request, view filterView, filter *store.Filter) error {
	count, latest, err := w.store.Count(request.Context(), filter)
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	back := "/" + view.query()
	if count == 0 {
		return redirect(writer, request, back)
	}

	fields := []hiddenField{{"latest", strconv.FormatInt(latest, 10)}, {"form", strconv.FormatInt(view.Form, 10)}, {"state", view.State}, {"q", view.Text}}
	for _, uid := range filter.Chosen {
		fields = append(fields, hiddenField{"uid", uid})
	}

	return w.show(writer, request, "confirm", &page{Title: "Delete " + number(count, "entry", "entries"), Section: entryPage, Data: confirmContent{
		Text: "This cannot be undone.", Path: "/delete", Fields: fields, Do: "Delete", Back: back,
	}})
}

func (w *Web) deleteEntries(writer http.ResponseWriter, request *http.Request) error {
	if err := request.ParseForm(); err != nil {
		return w.problem(writer, request, http.StatusBadRequest, "The form is damaged")
	}

	view := filterOf(request.PostForm)

	filter := view.filter()
	if chosen := request.PostForm["uid"]; len(chosen) > 0 {
		filter = &store.Filter{Chosen: chosen}
	}

	if _, err := w.store.Delete(request.Context(), filter, parseID(request.PostForm.Get("latest"))); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return redirect(writer, request, "/"+view.query())
}

func (w *Web) retry(writer http.ResponseWriter, request *http.Request) error {
	kind := request.PostFormValue("kind")
	if kind != store.Mail && kind != store.Hook {
		return w.problem(writer, request, http.StatusBadRequest, "The form is damaged")
	}

	if err := w.store.Retry(request.Context(), kind, ""); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return redirect(writer, request, "/")
}

func (w *Web) retryEntry(writer http.ResponseWriter, request *http.Request) error {
	uid := request.PathValue("uid")
	if _, err := w.store.Entry(request.Context(), uid); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	if err := w.store.Retry(request.Context(), "", uid); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return redirect(writer, request, entriesPath+"/"+uid)
}
