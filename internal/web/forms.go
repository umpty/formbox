package web

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/umpty/formbox/internal/mail"
	"github.com/umpty/formbox/internal/post"
	"github.com/umpty/formbox/internal/send"
	"github.com/umpty/formbox/internal/store"
)

const (
	formPage     = "form"
	formsPage    = "forms"
	longName     = 80
	longAddress  = 2000
	manyLines    = 50
	secretLength = 24
	yes          = "yes"
	usualDays    = 90
)

// The reasons to refuse a setting of a form.
var (
	errName      = errors.New("needs a name of at most 80 letters")
	errSite      = errors.New("needs addresses such as https://www.example.com, one per line")
	errThanks    = errors.New("needs an address on one of the sites")
	errRecipient = errors.New("needs mail addresses, one per line")
	errHook      = errors.New("needs an address that starts with https:// or http://")
	errLines     = errors.New("at most 50 lines")
	errDays      = errors.New("needs one of the times in the list")
)

type choice struct {
	Days  int
	Label string
}

func choices() []choice {
	return []choice{
		{7, "7 days"}, {30, "30 days"}, {usualDays, "90 days"}, {180, "180 days"}, {365, "1 year"}, {730, "2 years"}, {0, "Until deleted"},
	}
}

type formContent struct {
	Form    store.Form
	State   store.FormState
	Choices []choice
	Snippet string
	Secret  string
	Saved   bool
	NoMail  bool
	Field   string
	Error   string
}

type formsContent struct {
	Forms []store.FormState
}

func (w *Web) showForms(writer http.ResponseWriter, request *http.Request) error {
	forms, err := w.store.Forms(request.Context())
	if err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return w.show(writer, request, formsPage, &page{Title: "Forms", Section: formsPage, Data: formsContent{Forms: forms}})
}

func (w *Web) showNewForm(writer http.ResponseWriter, request *http.Request) error {
	return w.editForm(writer, request, http.StatusOK, &formContent{Form: store.Form{KeepDays: usualDays, JudgeText: true}})
}

func (w *Web) editForm(writer http.ResponseWriter, request *http.Request, status int, content *formContent) error {
	content.Choices, content.NoMail = choices(), w.options.Mail == nil

	title := "New form"
	if content.Form.ID != 0 {
		title = content.State.Name
		content.Snippet = w.snippet(&content.State.Form)
	}

	return w.showStatus(writer, request, status, formPage, &page{Title: title, Section: formsPage, Data: content})
}

func (w *Web) showForm(writer http.ResponseWriter, request *http.Request) error {
	state, err := w.stateOf(request)
	if err != nil {
		return err
	}

	return w.editForm(writer, request, http.StatusOK, &formContent{Form: state.Form, State: state, Saved: request.URL.Query().Has("saved")})
}

func (w *Web) stateOf(request *http.Request) (store.FormState, error) {
	forms, err := w.store.Forms(request.Context())
	if err != nil {
		return store.FormState{}, err //nolint:wrapcheck // the storage says what it was doing
	}

	index := slices.IndexFunc(forms, func(form store.FormState) bool { return form.ID == idOf(request) })
	if index < 0 {
		return store.FormState{}, store.ErrNotFound
	}

	return forms[index], nil
}

// snippet is a form that works as it is. The field that people do not see is hidden with an attribute, so that it needs
// no stylesheet and screen readers leave it out.
func (w *Web) snippet(form *store.Form) string {
	kind, file := "", ""
	if form.Uploads {
		kind = ` enctype="multipart/form-data"`
		file = `  <p><label for="file">File</label> <input id="file" name="file" type="file"></p>
`
	}

	return `<form action="` + strings.TrimSuffix(w.options.URL.String(), "/") + post.Prefix + form.Key + `" method="post" accept-charset="utf-8"` + kind + `>
  <p><label for="name">Name</label> <input id="name" name="name" autocomplete="name" required></p>
  <p><label for="email">Email</label> <input id="email" name="email" type="email" autocomplete="email" required></p>
  <p><label for="message">Message</label> <textarea id="message" name="message" rows="6" required></textarea></p>
` + file + `  <p hidden><label>Leave empty <input name="` + post.TrapField + `" autocomplete="off" tabindex="-1"></label></p>
  <p><button>Send</button></p>
</form>`
}

func (w *Web) saveForm(writer http.ResponseWriter, request *http.Request) error {
	if err := request.ParseForm(); err != nil {
		return w.problem(writer, request, http.StatusBadRequest, "The form is damaged")
	}

	var state store.FormState

	if request.PathValue("id") != "" {
		var err error
		if state, err = w.stateOf(request); err != nil {
			return err
		}
	}

	form, field, wrong := readForm(request.PostForm, &state.Form)
	if wrong != nil {
		return w.editForm(writer, request, http.StatusUnprocessableEntity, &formContent{Form: form, State: state, Field: field, Error: sentence(wrong)})
	}

	if form.ID == 0 {
		form.HookSecret = newSecret()

		id, err := w.store.CreateForm(request.Context(), &form)
		if err != nil {
			return err //nolint:wrapcheck // the storage says what it was doing
		}

		return redirect(writer, request, formsPath+"/"+strconv.FormatInt(id, 10))
	}

	return w.changeForm(writer, request, &form)
}

func (w *Web) changeForm(writer http.ResponseWriter, request *http.Request, form *store.Form) error {
	if request.PostForm.Get("sure") != yes {
		gone, err := w.store.Expiring(request.Context(), form.ID, form.KeepDays)
		if err != nil {
			return err //nolint:wrapcheck // the storage says what it was doing
		}

		if gone > 0 {
			return w.askToExpire(writer, request, form, gone)
		}
	}

	if err := w.store.UpdateForm(request.Context(), form); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return redirect(writer, request, formsPath+"/"+strconv.FormatInt(form.ID, 10)+"?saved")
}

// askToExpire names what goes when entries are kept for a shorter time.
func (w *Web) askToExpire(writer http.ResponseWriter, request *http.Request, form *store.Form, gone int64) error {
	fields := []hiddenField{{"sure", yes}}

	for name, values := range request.PostForm {
		for _, value := range values {
			fields = append(fields, hiddenField{name, value})
		}
	}

	path := formsPath + "/" + strconv.FormatInt(form.ID, 10)

	return w.show(writer, request, "confirm", &page{Title: "Delete " + number(gone, "entry", "entries"), Section: formsPage, Data: confirmContent{
		Text: "Older than " + number(int64(form.KeepDays), "day", "days") + ". This cannot be undone.", Path: path, Fields: fields, Do: "Delete and save", Back: path,
	}})
}

// readForm checks the settings of a form. It returns the name of the field that is wrong.
func readForm(values url.Values, before *store.Form) (form store.Form, field string, err error) {
	form = *before
	form.Name = strings.TrimSpace(values.Get("name"))
	form.Thanks = strings.TrimSpace(values.Get("thanks"))
	form.Hook = strings.TrimSpace(values.Get("hook"))
	form.HookInternal = values.Get("internal") == yes
	form.KeepAddress = values.Get("address") == yes
	form.Uploads = values.Get("uploads") == yes
	form.JudgeText = values.Get("judge") == yes
	form.Sites, form.Recipients, form.Words = lines(values.Get("sites")), lines(values.Get("recipients")), lines(values.Get("words"))
	form.KeepDays = -1

	if days, failure := strconv.Atoi(values.Get("keep")); failure == nil {
		form.KeepDays = days
	}

	for _, check := range []struct {
		field string
		check func(*store.Form) error
	}{
		{"name", checkName},
		{"sites", checkSites},
		{"thanks", checkThanks},
		{"recipients", checkRecipients},
		{"hook", checkHook},
		{"keep", checkDays},
		{"words", checkWords},
	} {
		if err := check.check(&form); err != nil {
			return form, check.field, err
		}
	}

	return form, "", nil
}

func lines(text string) []string {
	var found []string

	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(found, line) {
			found = append(found, line)
		}
	}

	return found
}

func checkName(form *store.Form) error {
	if count := utf8.RuneCountInString(form.Name); count == 0 || count > longName {
		return errName
	}

	return nil
}

func checkSites(form *store.Form) error {
	if len(form.Sites) > manyLines {
		return errLines
	}

	for index, site := range form.Sites {
		parsed, err := url.Parse(strings.TrimSuffix(site, "/"))
		if err != nil || !isOrigin(parsed) {
			return errSite
		}

		form.Sites[index] = parsed.Scheme + "://" + strings.ToLower(parsed.Host)
	}

	// The first one is where visitors go back to, so the order stays.
	form.Sites = lines(strings.Join(form.Sites, "\n"))

	return nil
}

// isOrigin tells whether an address is nothing but a scheme and a host.
func isOrigin(address *url.URL) bool {
	return address.Host != "" && !strings.ContainsFunc(address.Host, unusual) && (address.Scheme == "http" || address.Scheme == https) &&
		address.Path == "" && address.RawQuery == "" && address.User == nil
}

// unusual finds letters that no name of a host has. The sites go into headers, where they would mean something else.
func unusual(letter rune) bool {
	return (letter < '0' || letter > '9') && (letter|' ' < 'a' || letter|' ' > 'z') && !strings.ContainsRune(".-:[]", letter)
}

func checkThanks(form *store.Form) error {
	if form.Thanks == "" {
		return nil
	}

	parsed, err := url.Parse(form.Thanks)
	if err != nil || len(form.Thanks) > longAddress || parsed.User != nil || !slices.Contains(form.Sites, parsed.Scheme+"://"+strings.ToLower(parsed.Host)) {
		return errThanks
	}

	return nil
}

func checkRecipients(form *store.Form) error {
	if len(form.Recipients) > manyLines {
		return errLines
	}

	for _, recipient := range form.Recipients {
		if _, valid := mail.Address(recipient); !valid {
			return errRecipient
		}
	}

	return nil
}

func checkHook(form *store.Form) error {
	if form.Hook == "" {
		return nil
	}

	parsed, err := url.Parse(form.Hook)
	if err != nil || len(form.Hook) > longAddress || parsed.Hostname() == "" || parsed.Scheme != "http" && parsed.Scheme != https {
		return errHook
	}

	return nil
}

func checkDays(form *store.Form) error {
	if !slices.ContainsFunc(choices(), func(one choice) bool { return one.Days == form.KeepDays }) {
		return errDays
	}

	return nil
}

func checkWords(form *store.Form) error {
	if len(form.Words) > manyLines {
		return errLines
	}

	return nil
}

func newSecret() string {
	secret := make([]byte, secretLength)

	_, _ = rand.Read(secret)

	return send.SecretPrefix + base64.StdEncoding.EncodeToString(secret)
}

// newSecret replaces the signing secret and shows the new one this once.
func (w *Web) newSecret(writer http.ResponseWriter, request *http.Request) error {
	state, err := w.stateOf(request)
	if err != nil {
		return err
	}

	state.HookSecret = newSecret()
	if err := w.store.UpdateForm(request.Context(), &state.Form); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return w.editForm(writer, request, http.StatusOK, &formContent{Form: state.Form, State: state, Secret: state.HookSecret})
}

func (w *Web) forgetRefusals(writer http.ResponseWriter, request *http.Request) error {
	if err := w.store.ForgetRefusals(request.Context(), idOf(request)); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return redirect(writer, request, formsPath+"/"+strconv.FormatInt(idOf(request), 10))
}

func (w *Web) showDeleteForm(writer http.ResponseWriter, request *http.Request) error {
	state, err := w.stateOf(request)
	if err != nil {
		return err
	}

	path := formsPath + "/" + strconv.FormatInt(state.ID, 10)

	return w.show(writer, request, "confirm", &page{Title: "Delete " + state.Name, Section: formsPage, Data: confirmContent{
		Text: "With " + number(state.New+state.Done+state.Suspected, "entry", "entries") + ". This cannot be undone.", Path: path + "/delete", Do: "Delete", Back: path,
	}})
}

func (w *Web) deleteForm(writer http.ResponseWriter, request *http.Request) error {
	if err := w.store.DeleteForm(request.Context(), idOf(request)); err != nil {
		return err //nolint:wrapcheck // the storage says what it was doing
	}

	return redirect(writer, request, formsPath)
}
