package store_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/spam"
	"github.com/umpty/formbox/internal/store"
)

const (
	aSite  = "https://a.example"
	called = "Contact"
	author = "Ann"
)

const (
	first  = "a@example.org"
	second = "b@example.org"
)

const day = 24 * time.Hour

// world is a store with a clock that the test turns.
type world struct {
	*store.Store

	options store.Options
	mutex   sync.Mutex
	now     time.Time
	passed  time.Duration
}

func (w *world) wait(duration time.Duration) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.now, w.passed = w.now.Add(duration), w.passed+duration
}

// set turns the clock on the wall, without any time going by.
func (w *world) set(duration time.Duration) {
	w.mutex.Lock()
	defer w.mutex.Unlock()

	w.now = w.now.Add(duration)
}

func open(t *testing.T) *world {
	t.Helper()

	world := &world{now: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)}
	world.options = store.Options{
		Directory: t.TempDir(),
		Now: func() time.Time {
			world.mutex.Lock()
			defer world.mutex.Unlock()

			return world.now
		},
		Passed: func() time.Duration {
			world.mutex.Lock()
			defer world.mutex.Unlock()

			return world.passed
		},
	}
	world.Store = assert.Must(store.Open(t.Context(), world.options))(t)

	t.Cleanup(func() { assert.OK(t, world.Close()) })

	return world
}

func (w *world) reopen(t *testing.T) {
	t.Helper()
	assert.OK(t, w.Close())

	w.mutex.Lock()
	w.passed = 0
	w.mutex.Unlock()

	w.Store = assert.Must(store.Open(t.Context(), w.options))(t)
}

func (w *world) form(t *testing.T, change func(*store.Form)) *store.Form {
	t.Helper()

	made := &store.Form{Name: called, KeepDays: 30, JudgeText: true, HookSecret: "whsec_AAAA"}
	if change != nil {
		change(made)
	}

	id := assert.Must(w.CreateForm(t.Context(), made))(t)
	found := assert.Must(w.Form(t.Context(), id))(t)

	return &found
}

func arrival(owner *store.Form, message string) *store.Arrival {
	return &store.Arrival{
		Form: owner, ReceivedAt: time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC), Fields: []form.Field{{Name: "name", Value: author}, {Name: "message", Value: message}},
		Title: author, Excerpt: message, Digest: []byte(message),
	}
}

func (w *world) add(t *testing.T, owner *store.Form, message string) string {
	t.Helper()

	return assert.Must(w.Add(arrival(owner, message)))(t)
}

func (w *world) suspect(t *testing.T, owner *store.Form, message string) string {
	t.Helper()

	one := arrival(owner, message)
	one.Suspected, one.Clues = true, []spam.Clue{spam.Certain(spam.Trap)}

	return assert.Must(w.Add(one))(t)
}

func (w *world) due(t *testing.T) []store.Delivery {
	t.Helper()

	due, _, err := w.Due(t.Context(), store.Mail)
	assert.OK(t, err)

	return due
}

func (w *world) titles(t *testing.T, filter *store.Filter) string {
	t.Helper()

	lines := assert.Must(w.List(t.Context(), filter, 0, 100))(t)
	found := make([]string, 0, len(lines))

	for index := range lines {
		found = append(found, lines[index].Excerpt)
	}

	return strings.Join(found, ",")
}

func TestKeepsAnEntryAsItCame(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, func(one *store.Form) {
		one.Sites, one.Recipients, one.Words = []string{aSite}, []string{first}, []string{"x", "y"}
		one.Hook, one.Thanks, one.HookInternal, one.KeepAddress, one.Uploads = "https://b.example/h", "https://a.example/t", true, true, true
	})

	one := arrival(owner, "\x00<b>\r\n\u202e")
	one.Files = []form.File{{Field: "doc", Name: "a.txt", Type: "text/plain", Content: []byte{0, 255}}, {Field: "doc", Name: "empty"}}
	one.Address, one.Site, one.Clues = "192.0.2.1", aSite, []spam.Clue{{Kind: "k", Points: 1}}

	uid := assert.Must(world.Add(one))(t)
	world.reopen(t)

	found := assert.Must(world.Entry(t.Context(), uid))(t)
	assert.Equal(t, "fields", found.Fields, one.Fields)
	assert.Equal(t, "clues", found.Clues, one.Clues)
	assert.Equal(t, "rest", []string{found.Address, found.Site, found.State, found.FormName}, []string{"192.0.2.1", aSite, "new", "Contact"})
	assert.Equal(t, "time", found.ReceivedAt, one.ReceivedAt)
	assert.Equal(t, "files", len(found.Attached), 2)
	assert.Equal(t, "file", assert.Must(world.File(t.Context(), uid, 1))(t), one.Files[0])
	assert.Equal(t, "remaining", found.Remains.Round(day), 30*day)

	_, err := world.File(t.Context(), uid, 3)
	assert.Is(t, "no such file", err, store.ErrNotFound)

	again := assert.Must(world.FormByKey(t.Context(), owner.Key))(t)
	assert.Equal(t, "form", again, *owner)
}

func TestTheSameContentIsStoredOnce(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner, other := world.form(t, nil), world.form(t, nil)

	first := world.add(t, owner, "hello")
	assert.Equal(t, "a second click", world.add(t, owner, "hello"), first)
	assert.Equal(t, "copies", assert.Must(world.Entry(t.Context(), first))(t).Copies, 2)
	assert.True(t, "another form", world.add(t, other, "hello") != first)
	world.wait(11 * time.Minute)
	assert.True(t, "later it is meant", world.add(t, owner, "hello") != first)
}

func TestSendsWhatIsNewAndNotWhatIsSuspected(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, func(one *store.Form) {
		one.Recipients, one.Hook = []string{first, second}, "https://b.example/h"
	})

	good := world.add(t, owner, "good")
	bad := world.suspect(t, owner, "bad")

	targets := func(uid string) string {
		sent := assert.Must(world.Entry(t.Context(), uid))(t).Deliveries
		found := make([]string, 0, len(sent))

		for _, one := range sent {
			found = append(found, one.Kind+" "+one.Target+" "+one.State)
		}

		return strings.Join(found, ", ")
	}

	all := "mail a@example.org waiting, mail b@example.org waiting, hook https://b.example/h waiting"
	assert.Equal(t, "new", targets(good), all)
	assert.Equal(t, "suspected", targets(bad), "")

	move := func(uid, state string) {
		t.Helper()

		filter := &store.Filter{Chosen: []string{uid}}
		_, latest, err := world.Count(t.Context(), filter)
		assert.OK(t, err)
		assert.Must(world.Move(t.Context(), filter, latest, state))(t)
	}

	move(bad, store.New)
	assert.Equal(t, "no spam after all", targets(bad), all)
	move(bad, store.Done)
	move(bad, store.New)
	assert.Equal(t, "done and back again is not sent twice", targets(bad), all)
	move(good, store.Suspected)
	assert.Equal(t, "spam after all", targets(good), "")
	assert.Equal(t, "suspected", world.titles(t, &store.Filter{State: store.Suspected}), "good")
}

func TestTriesAgainUntilItArrives(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, func(one *store.Form) { one.Recipients = []string{first} })
	other := world.form(t, func(one *store.Form) { one.Recipients = []string{"c@example.org"} })

	uid := world.add(t, owner, "one")
	world.add(t, owner, "two")
	world.add(t, other, "three")

	due := world.due(t)
	assert.Equal(t, "one for each form", len(due), 2)

	later := world.now.Add(time.Hour)
	assert.OK(t, world.Settle(t.Context(), due[0].ID, store.Result{Error: "refused", Next: &later}))

	due, next, err := world.Due(t.Context(), store.Mail)
	assert.OK(t, err)
	assert.Equal(t, "the next one of the form", len(due), 2)
	assert.Equal(t, "next", next, later)
	assert.Equal(t, "trouble", assert.Must(world.Trouble(t.Context()))(t), []store.Trouble{{Kind: "mail", Waiting: 3, Error: "refused"}})

	assert.OK(t, world.Retry(t.Context(), store.Mail, ""))
	assert.OK(t, world.Settle(t.Context(), 1, store.Result{Error: "gone"}))
	assert.Equal(t, "given up", assert.Must(world.Trouble(t.Context()))(t), []store.Trouble{{Kind: "mail", Waiting: 2, Failed: 1, Error: "gone"}})

	entry := assert.Must(world.Entry(t.Context(), uid))(t)
	assert.Equal(t, "attempts", entry.Deliveries[0].Attempts, 2)
	assert.Equal(t, "in the list", entry.Failed, 1)

	assert.OK(t, world.Retry(t.Context(), "", uid))
	assert.OK(t, world.Settle(t.Context(), 1, store.Result{}))
	assert.Equal(t, "no trouble", len(assert.Must(world.Trouble(t.Context()))(t)), 0)
	assert.Equal(t, "sent", assert.Must(world.Entry(t.Context(), uid))(t).Deliveries[0].State, "sent")

	_, err = world.EntryOf(t.Context(), &store.Delivery{ID: 1})
	assert.Is(t, "what is sent is not sent again", err, store.ErrNotFound)
	assert.Equal(t, "entry", assert.Must(world.EntryOf(t.Context(), &store.Delivery{ID: 2}))(t).Excerpt, "two")
}

func TestARecipientWhoIsGoneGetsNothing(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, func(one *store.Form) {
		one.Recipients, one.Hook = []string{first, second}, "https://x.example"
	})
	uid := world.add(t, owner, "one")

	owner.Recipients, owner.Hook = []string{second}, ""
	assert.OK(t, world.UpdateForm(t.Context(), owner))

	left := assert.Must(world.Entry(t.Context(), uid))(t).Deliveries
	assert.Equal(t, "left", []any{len(left), left[0].Target}, []any{1, second})

	owner.ID = 99
	assert.Is(t, "no such form", world.UpdateForm(t.Context(), owner), store.ErrNotFound)
}

func TestManyEntriesComeInASummary(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, func(one *store.Form) { one.Recipients = []string{first} })
	silent := world.form(t, nil)

	for number := range 33 {
		world.add(t, owner, strconv.Itoa(number))
	}

	world.suspect(t, owner, "bad")
	world.suspect(t, silent, "bad")

	summaries := func() []store.Summary {
		t.Helper()
		assert.OK(t, world.Summarize(t.Context()))

		var found []store.Summary

		for {
			due := world.due(t)
			if len(due) == 0 {
				return found
			}

			if due[0].Summary != nil {
				found = append(found, *due[0].Summary)
			}

			assert.OK(t, world.Settle(t.Context(), due[0].ID, store.Result{}))
		}
	}

	assert.Equal(t, "the first", summaries(), []store.Summary{{New: 3, Suspected: 1}})
	world.suspect(t, owner, "worse")
	world.wait(2 * time.Hour)
	assert.Equal(t, "suspicion waits for a day", len(summaries()), 0)
	world.wait(23 * time.Hour)
	assert.Equal(t, "after a day", summaries(), []store.Summary{{Suspected: 1}})
	assert.Equal(t, "nothing twice", len(summaries()), 0)

	world.wait(8 * day)
	assert.Must(world.Clean(t.Context()))(t)
	assert.Equal(t, "old summaries go", assert.Must(world.Text(t.Context(), "SELECT count(*) FROM deliveries WHERE entry_id IS NULL"))(t), "0")
}

func TestFindsEntries(t *testing.T) {
	t.Parallel()

	world := open(t)
	one, two := world.form(t, nil), world.form(t, func(form *store.Form) { form.Name = "Other" })

	world.add(t, one, "Gr\u00fc\u00dfe aus K\u00f6ln")
	world.add(t, two, "100% _sure_")
	world.suspect(t, one, "bad")

	for _, test := range []struct {
		filter store.Filter
		want   string
	}{
		{store.Filter{}, "bad,100% _sure_,Gr\u00fc\u00dfe aus K\u00f6ln"},
		{store.Filter{FormID: two.ID}, "100% _sure_"},
		{store.Filter{State: store.New}, "100% _sure_,Gr\u00fc\u00dfe aus K\u00f6ln"},
		{store.Filter{Text: "KOLN"}, "Gr\u00fc\u00dfe aus K\u00f6ln"},
		{store.Filter{Text: "%"}, "100% _sure_"},
		{store.Filter{Text: "' OR 1=1 --"}, ""},
		{store.Filter{Chosen: []string{"nothing"}}, ""},
	} {
		assert.Equal(t, fmt.Sprintf("%+v", test.filter), world.titles(t, &test.filter), test.want)
	}

	assert.Equal(t, "older", len(assert.Must(world.List(t.Context(), &store.Filter{}, 3, 1))(t)), 1)

	states := assert.Must(world.Forms(t.Context()))(t)
	assert.Equal(t, "counts", []int64{states[0].New, states[0].Suspected, states[1].New}, []int64{1, 1, 1})
}

func TestExportsInTheOrderOfArrival(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, nil)

	for number := range 120 {
		one := arrival(owner, strconv.Itoa(number))
		if number == 7 {
			one.Fields = append(one.Fields, form.Field{Name: "extra", Value: "x"})
			one.Files = []form.File{{Name: "f"}}
		}

		assert.Must(world.Add(one))(t)
	}

	filter := &store.Filter{FormID: owner.ID}
	assert.Equal(t, "names", assert.Must(world.Names(t.Context(), filter))(t), []string{"name", "message", "extra"})

	var order []string

	assert.OK(t, world.Export(t.Context(), filter, func(entry *store.Entry) error {
		order = append(order, fmt.Sprintf("%s%d", entry.Fields[1].Value, len(entry.Attached)))

		return nil
	}))
	assert.Equal(t, "all of them", []any{len(order), order[0], order[7], order[119]}, []any{120, "00", "71", "1190"})
	assert.Is(t, "a failure ends it", world.Export(t.Context(), filter, func(*store.Entry) error { return os.ErrClosed }), os.ErrClosed)
}

// traces counts how often a text is in any file of the data.
func traces(t *testing.T, directory, text string) int {
	t.Helper()

	count := 0

	for _, entry := range assert.Must(os.ReadDir(directory))(t) {
		// These two hold locks and no content, and Windows lets nobody else read them.
		if strings.HasSuffix(entry.Name(), "-shm") || strings.HasSuffix(entry.Name(), ".lock") {
			continue
		}

		content := assert.Must(os.ReadFile(filepath.Join(directory, entry.Name())))(t) //nolint:gosec // the test made them
		count += bytes.Count(content, []byte(text))
	}

	return count
}

func TestDeletedMeansGoneFromTheFiles(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, func(one *store.Form) { one.Recipients = []string{first} })

	// Of many sizes, so that the pages of the database are split, filled and joined.
	for number := range 300 {
		one := arrival(owner, fmt.Sprintf("LEAVE%d %s", number, strings.Repeat("LEAVE ", number*number/40)))
		if number%3 == 0 {
			one.Fields[1].Value = fmt.Sprintf("STAYS%d %s", number, strings.Repeat("stays ", number))
			one.Excerpt = ""
		} else {
			one.Files = []form.File{{Name: "LEAVE", Content: bytes.Repeat([]byte("LEAVE"), number*3)}}
		}

		one.Digest = []byte(strconv.Itoa(number))
		assert.Must(world.Add(one))(t)
	}

	assert.OK(t, world.Settle(t.Context(), 2, store.Result{Error: "LEAVE is refused"}))
	assert.True(t, "it is there", traces(t, world.options.Directory, "LEAVE") > 1000)

	_, latest, err := world.Count(t.Context(), &store.Filter{})
	assert.OK(t, err)

	count := assert.Must(world.Delete(t.Context(), &store.Filter{Text: "leave"}, latest))(t)
	assert.Equal(t, "deleted", count, 200)
	assert.Equal(t, "traces", traces(t, world.options.Directory, "LEAVE"), 0)
	assert.Equal(t, "traces in lower case", traces(t, world.options.Directory, "leave"), 0)
	assert.True(t, "erased", world.Erased())
	assert.True(t, "the others are there", traces(t, world.options.Directory, "STAYS") >= 100)

	for more := true; more; {
		more = assert.Must(world.Clean(t.Context()))(t).More
	}

	assert.Equal(t, "traces after the file got smaller", traces(t, world.options.Directory, "LEAVE"), 0)
	assert.Equal(t, "whole", assert.Must(world.Text(t.Context(), "PRAGMA integrity_check"))(t), "ok")
	assert.OK(t, world.DeleteForm(t.Context(), owner.ID))
	assert.Equal(t, "traces of the form", traces(t, world.options.Directory, "STAYS")+traces(t, world.options.Directory, "Contact"), 0)
	assert.Is(t, "the form", world.DeleteForm(t.Context(), owner.ID), store.ErrNotFound)
}

func TestAReaderOnlyDelaysErasing(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, nil)
	world.add(t, owner, "LEAVE")

	// Another program that reads keeps the journal from starting again.
	beside := world.options
	beside.Beside = true

	reader := assert.Must(store.Open(t.Context(), beside))(t)
	release := assert.Must(reader.Hold(t.Context()))(t)

	assert.OK(t, world.Exec(t.Context(), "PRAGMA busy_timeout = 1"))
	assert.Must(world.Delete(t.Context(), &store.Filter{}, 99))(t)
	assert.True(t, "it says so", !world.Erased())

	assert.OK(t, release())
	assert.OK(t, reader.Close())
	assert.Must(world.Clean(t.Context()))(t)
	assert.True(t, "the next cleaning does it", world.Erased())
	assert.Equal(t, "traces", traces(t, world.options.Directory, "LEAVE"), 0)
}

func TestDeletesByTheTimeThatPassedAndNotByTheClock(t *testing.T) {
	t.Parallel()

	world := open(t)
	month := world.form(t, func(one *store.Form) { one.Recipients = []string{first} })
	forever := world.form(t, func(one *store.Form) { one.KeepDays = 0 })

	world.add(t, month, "one")
	world.add(t, forever, "two")

	clean := func() (unsent int64) {
		t.Helper()
		assert.Must(world.KeepTime(t.Context()))(t)

		for more := true; more; {
			cleaned := assert.Must(world.Clean(t.Context()))(t)
			unsent, more = unsent+cleaned.Unsent, cleaned.More
		}

		return unsent
	}

	world.set(3650 * day)
	clean()
	assert.Equal(t, "the clock jumped ten years ahead", world.titles(t, &store.Filter{}), "two,one")

	world.set(-7300 * day)
	world.reopen(t)
	clean()
	assert.Equal(t, "and back while the server was off", world.titles(t, &store.Filter{}), "two,one")

	world.set(7300 * day)
	world.reopen(t)
	clean()
	assert.Equal(t, "and ahead while the server was off", world.titles(t, &store.Filter{}), "two,one")

	world.wait(28 * day)
	clean()
	assert.Equal(t, "expiring in a week", assert.Must(world.Expiring(t.Context(), month.ID, 7))(t), int64(1))
	assert.Equal(t, "expiring never", assert.Must(world.Expiring(t.Context(), month.ID, 0))(t), int64(0))
	world.wait(3 * day)
	assert.Equal(t, "it was never sent, and that is said", clean(), int64(1))
	assert.Equal(t, "after a month", world.titles(t, &store.Filter{}), "two")

	refused := assert.Must(world.Forms(t.Context()))(t)[0].Refused
	assert.Equal(t, "counted", []any{refused[0].Reason, refused[0].Count}, []any{"expired", int64(1)})
	assert.OK(t, world.ForgetRefusals(t.Context(), month.ID))
	assert.Equal(t, "forgotten", len(assert.Must(world.Forms(t.Context()))(t)[0].Refused), 0)
}

func TestAttemptsComeBackWithTheClock(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, func(one *store.Form) { one.Recipients = []string{first} })
	world.add(t, owner, "one")

	later := world.now.Add(time.Hour)
	assert.OK(t, world.Settle(t.Context(), 1, store.Result{Error: "x", Next: &later}))
	assert.Equal(t, "not yet", len(world.due(t)), 0)
	world.set(-48 * time.Hour)

	drift := assert.Must(world.KeepTime(t.Context()))(t)
	assert.Equal(t, "drift", drift, -48*time.Hour)

	world.wait(61 * time.Minute)
	assert.Equal(t, "due", len(world.due(t)), 1)
}

func TestAFloodOfOneFormLeavesRoomForOthers(t *testing.T) {
	t.Parallel()

	world := open(t)
	assert.OK(t, world.Close())

	world.options.MaxStorage = 4 << 20
	world.Store = assert.Must(store.Open(t.Context(), world.options))(t)
	flooded, other := world.form(t, nil), world.form(t, nil)

	fill := func(owner *store.Form, add func(*store.Arrival)) (count int, last error) {
		for number := range 1000 {
			one := arrival(owner, fmt.Sprint(number, strings.Repeat("x", 10<<10)))
			if add != nil {
				add(one)
			}

			if _, last = world.Add(one); last != nil {
				return number, last //nolint:wrapcheck // the test looks into it
			}
		}

		return 1000, nil
	}

	suspected, err := fill(flooded, func(one *store.Arrival) { one.Suspected = true })
	assert.Is(t, "suspected", err, store.ErrPart)

	clean, err := fill(flooded, nil)
	assert.Is(t, "clean", err, store.ErrPart)
	assert.True(t, "suspected ones get less", suspected > 0 && clean > 2*suspected)

	others, err := fill(other, nil)
	assert.True(t, "another form still has room", others > clean/2)
	assert.True(t, "until all is full", err != nil)

	_, err = world.Delete(context.WithoutCancel(t.Context()), &store.Filter{FormID: flooded.ID}, 1<<40)
	assert.OK(t, err)

	noted := assert.Must(world.Text(t.Context(), "SELECT coalesce(sum(size), 0) FROM holdings WHERE form_id = 1"))(t)
	assert.Equal(t, "nothing is held any more", noted, "0")
}

func TestHoldingsAreWhatIsThere(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, nil)

	for number := range 20 {
		world.add(t, owner, strconv.Itoa(number))
	}

	assert.Must(world.Move(t.Context(), &store.Filter{}, 5, store.Done))(t)
	assert.Must(world.Move(t.Context(), &store.Filter{}, 10, store.Suspected))(t)
	assert.Must(world.Delete(t.Context(), &store.Filter{}, 3))(t)

	noted := assert.Must(world.Text(t.Context(), "SELECT group_concat(state || count || ':' || size) FROM (SELECT state, count, size FROM holdings WHERE count > 0 ORDER BY state)"))(t)
	found := assert.Must(world.Text(t.Context(), "SELECT group_concat(state || n || ':' || s) FROM (SELECT state, count(*) n, sum(room) s FROM entries GROUP BY state ORDER BY state)"))(t)
	assert.Equal(t, "holdings", noted, found)
}

func TestAPasswordEndsSessions(t *testing.T) {
	t.Parallel()

	world := open(t)
	assert.Equal(t, "no password", assert.Must(world.Password(t.Context()))(t), "")
	assert.OK(t, world.SetPassword(t.Context(), "hash"))

	secret := assert.Must(world.NewSession(t.Context()))(t)
	valid := func(secret string) bool { return assert.Must(world.UseSession(t.Context(), secret))(t) }

	assert.True(t, "a session", valid(secret) && !valid("other"))
	world.wait(6 * day)
	assert.True(t, "it stays alive", valid(secret))
	world.wait(6 * day)
	assert.True(t, "while it is used", valid(secret))
	world.wait(8 * day)
	assert.True(t, "and not without", !valid(secret))

	secret = assert.Must(world.NewSession(t.Context()))(t)
	assert.OK(t, world.EndSession(t.Context(), secret))
	assert.True(t, "signed out", !valid(secret))

	secret = assert.Must(world.NewSession(t.Context()))(t)
	assert.OK(t, world.SetPassword(t.Context(), "new"))
	assert.True(t, "a new password", !valid(secret) && assert.Must(world.Password(t.Context()))(t) == "new")
}

func TestRemembersWhereTheOwnerSignedIn(t *testing.T) {
	t.Parallel()

	world := open(t)
	known := func(number int) bool { return assert.Must(world.Remembers(t.Context(), strconv.Itoa(number)))(t) }

	for number := range 25 {
		assert.OK(t, world.Remember(t.Context(), strconv.Itoa(number)))
		world.wait(time.Hour)
	}

	assert.True(t, "the last twenty", !known(4) && known(5) && known(24) && !known(25))
	world.wait(80 * day)
	assert.OK(t, world.Remember(t.Context(), "24"))
	world.wait(20 * day)
	assert.True(t, "for some time", !known(23) && known(24))

	assert.OK(t, world.SetPassword(t.Context(), "new"))
	assert.True(t, "until the password is changed", !known(24))
}

func TestOneServerForEachDirectory(t *testing.T) {
	t.Parallel()

	world := open(t)

	_, err := store.Open(t.Context(), world.options)
	assert.Is(t, "a second one", err, store.ErrInUse)

	world.options.Beside = true
	beside := assert.Must(store.Open(t.Context(), world.options))(t)
	assert.OK(t, errorsOf(beside.Ready(t.Context()), beside.Close()))
	world.options.Beside = false
}

func errorsOf(failures ...error) error {
	for _, one := range failures {
		if one != nil {
			return one
		}
	}

	return nil
}

func TestMigratesAndRefuses(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, nil)
	world.add(t, owner, "one")
	assert.OK(t, world.Close())

	options := store.Options{Directory: world.options.Directory}
	copied := fmt.Sprintf("formbox-format-%d.db", store.Format())
	_, err := store.OpenWith(t.Context(), options, "ALTER TABLE entries ADD COLUMN x TEXT", "nonsense")
	assert.True(t, "a failure names the copy", err != nil && strings.Contains(err.Error(), copied))

	assert.OK(t, os.Remove(filepath.Join(options.Directory, copied)))
	fresh := store.Options{Directory: t.TempDir()}
	newer := assert.Must(store.OpenWith(t.Context(), fresh, "ALTER TABLE entries ADD COLUMN x TEXT"))(t)
	assert.OK(t, newer.Close())

	_, missing := os.Stat(filepath.Join(fresh.Directory, copied))
	assert.Is(t, "the copy is gone, because it holds what is deleted later", missing, os.ErrNotExist)

	_, err = store.Open(t.Context(), fresh)
	assert.Is(t, "newer data", err, store.ErrNewer)

	foreign := t.TempDir()
	assert.OK(t, os.WriteFile(filepath.Join(foreign, "formbox.db"), bytes.Repeat([]byte("no database "), 100), 0o600))

	_, err = store.Open(t.Context(), store.Options{Directory: foreign})
	assert.Is(t, "another file", err, store.ErrForeign)

	world.Store = assert.Must(store.Open(t.Context(), world.options))(t)
}

// The files were written by the program as it was then.
func TestReadsOlderFormats(t *testing.T) {
	t.Parallel()

	files := assert.Must(filepath.Glob("testdata/format-*.db"))(t)
	assert.True(t, "there are some", len(files) > 0)

	for _, file := range files {
		directory := t.TempDir()
		assert.OK(t, os.WriteFile(filepath.Join(directory, "formbox.db"), assert.Must(os.ReadFile(file))(t), 0o600)) //nolint:gosec // it is a file of this test

		opened := assert.Must(store.Open(t.Context(), store.Options{Directory: directory}))(t)
		forms := assert.Must(opened.Forms(t.Context()))(t)
		assert.Equal(t, "forms", []any{forms[0].Name, forms[0].New, forms[0].Suspected, forms[1].Name, forms[1].New, forms[1].Suspected}, []any{called, int64(2), int64(1), "Poll", int64(1), int64(1)})

		filter := &store.Filter{FormID: forms[0].ID, Text: "lamp"}
		lines := assert.Must(opened.List(t.Context(), filter, 0, 10))(t)
		entry := assert.Must(opened.Entry(t.Context(), lines[0].UID))(t)
		assert.Equal(t, "an entry", []any{entry.Title, entry.Copies, len(entry.Attached), len(entry.Deliveries), entry.Site}, []any{author, 1, 1, 1, "https://www.example.com"})

		_, latest, err := opened.Count(t.Context(), filter)
		assert.OK(t, err)
		assert.Must(opened.Delete(t.Context(), filter, latest))(t)
		assert.Equal(t, "left", assert.Must(opened.Text(t.Context(), "SELECT count(*) || ' ' || (SELECT count(*) FROM files) || ' ' || (SELECT sum(count) FROM holdings) FROM entries"))(t), "4 0 4")
		assert.OK(t, opened.Close())
	}
}

func TestWritesBackups(t *testing.T) {
	t.Parallel()

	world := open(t)
	world.add(t, world.form(t, nil), "one")

	directory := t.TempDir()
	path := filepath.Join(directory, "formbox.db")
	assert.OK(t, world.Backup(t.Context(), path))
	assert.Is(t, "a file that is there", world.Backup(t.Context(), path), store.ErrExists)

	if runtime.GOOS != "windows" {
		assert.Equal(t, "mode", assert.Must(os.Stat(path))(t).Mode().Perm()&0o077, os.FileMode(0))
	}

	left := filepath.Join(world.options.Directory, "unfinished-"+strings.Repeat("a", 26)+".db")
	assert.OK(t, os.WriteFile(left, nil, 0o600))

	var streamed bytes.Buffer

	assert.OK(t, world.StreamBackup(t.Context(), &streamed))

	_, err := os.Stat(left)
	assert.Is(t, "a copy that was left behind", err, os.ErrNotExist)

	for _, content := range [][]byte{assert.Must(os.ReadFile(path))(t), streamed.Bytes()} { //nolint:gosec // the test made it
		restored := t.TempDir()
		assert.OK(t, os.WriteFile(filepath.Join(restored, "formbox.db"), content, 0o600))

		opened := assert.Must(store.Open(t.Context(), store.Options{Directory: restored}))(t)
		assert.Equal(t, "restored", len(assert.Must(opened.List(t.Context(), &store.Filter{}, 0, 9))(t)), 1)
		assert.OK(t, opened.Close())
	}
}

func TestRefusesWhenItIsClosedOrFull(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, nil)
	assert.OK(t, world.Close())

	_, err := world.Add(arrival(owner, "one"))
	assert.Is(t, "closed", err, store.ErrClosed)

	world.options.MinFree = 1 << 60
	world.Store = assert.Must(store.Open(t.Context(), world.options))(t)

	_, err = world.Add(arrival(owner, "one"))
	assert.Is(t, "full", err, store.ErrFull)
	assert.True(t, "it says so", assert.Must(world.Usage(t.Context()))(t).Full)

	owner.ID = 99
	world.options.MinFree = 0
	assert.OK(t, world.Close())
	world.Store = assert.Must(store.Open(t.Context(), world.options))(t)

	_, err = world.Add(arrival(owner, "one"))
	assert.Is(t, "a form that is gone", err, store.ErrNotFound)
}

func TestManyAtOnce(t *testing.T) {
	t.Parallel()

	world := open(t)
	owner := world.form(t, nil)

	var work sync.WaitGroup

	for sender := range 20 {
		work.Go(func() {
			for number := range 10 {
				if _, err := world.Add(arrival(owner, fmt.Sprint(sender, number))); err != nil {
					t.Error(err)
				}
			}
		})
	}

	work.Wait()
	assert.OK(t, world.Refuse(t.Context(), owner.ID, "x", 2))
	assert.OK(t, world.Refuse(t.Context(), owner.ID, "x", 3))

	state := assert.Must(world.Forms(t.Context()))(t)[0]
	assert.Equal(t, "stored", state.New, int64(200))
	assert.Equal(t, "refused", state.Refused[0].Count, int64(5))
}

// Nobody can cut the power in a test, so this looks at the settings that make a commit reach the disk.
func TestACommitReachesTheDisk(t *testing.T) {
	t.Parallel()

	world := open(t)

	for name, want := range map[string]string{"synchronous": "2", "fullfsync": "1", "checkpoint_fullfsync": "1", "journal_mode": "wal", "secure_delete": "1"} {
		assert.Equal(t, name, assert.Must(world.Text(t.Context(), "PRAGMA "+name))(t), want)
	}
}

// A form with many entries must not make the next one slower.
func TestLooksUpTheSameContentByItsHash(t *testing.T) {
	t.Parallel()

	world := open(t)
	plan := assert.Must(world.Plan(t.Context(), "SELECT max(id) FROM entries WHERE form_id = 1 AND digest = x'00' AND tick > 5"))(t)
	assert.Contains(t, plan, "entries_digest (form_id=? AND digest=? AND tick>?)")
}
