package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Form is a form on some site, and what happens with what people send.
type Form struct {
	ID   int64
	Key  string
	Name string
	// Sites are the origins that the form is on. What comes from another one is suspected. None means any.
	Sites []string
	// Thanks is where a visitor goes after sending. Nothing means the page of formbox.
	Thanks string
	// Recipients are mail addresses.
	Recipients []string
	// Hook is an address that gets every entry as JSON.
	Hook         string
	HookSecret   string
	HookInternal bool
	// KeepDays is how long an entry stays. Zero means until somebody deletes it.
	KeepDays int
	// KeepAddress stores the network address of visitors.
	KeepAddress bool
	Uploads     bool
	// JudgeText looks for advertising in the text.
	JudgeText bool
	// Words make an entry suspected.
	Words     []string
	CreatedAt time.Time
}

// Refusal is how often entries were refused for a reason.
type Refusal struct {
	Reason string
	Count  int64
	LastAt time.Time
}

// FormState is a form with what it holds.
type FormState struct {
	Form

	New, Done, Suspected int64
	Refused              []Refusal
}

const formColumns = `f.id, f.key, f.name, f.sites, f.thanks, f.recipients, f.hook, f.hook_secret, f.hook_internal, f.keep_days, f.keep_address,
	f.uploads, f.judge_text, f.words, f.created_at`

type scanner func(...any) error

func scanForm(scan scanner, more ...any) (Form, error) {
	var (
		form                     Form
		sites, recipients, words string
		created                  int64
	)

	err := scan(append([]any{
		&form.ID, &form.Key, &form.Name, &sites, &form.Thanks, &recipients, &form.Hook, &form.HookSecret, &form.HookInternal, &form.KeepDays,
		&form.KeepAddress, &form.Uploads, &form.JudgeText, &words, &created,
	}, more...)...)
	if err != nil {
		return Form{}, wrap("form", err)
	}

	form.CreatedAt = fromStamp(created)

	for _, one := range []struct {
		text string
		list *[]string
	}{{sites, &form.Sites}, {recipients, &form.Recipients}, {words, &form.Words}} {
		if err := json.Unmarshal([]byte(one.text), one.list); err != nil {
			return Form{}, wrap("form", err)
		}
	}

	return form, nil
}

// FormByKey finds a form by the key in its address.
func (s *Store) FormByKey(ctx context.Context, key string) (Form, error) {
	return scanForm(s.read.QueryRowContext(ctx, "SELECT "+formColumns+" FROM forms f WHERE f.key = ? AND f.deleted = 0", key).Scan)
}

// Form finds a form.
func (s *Store) Form(ctx context.Context, id int64) (Form, error) {
	return scanForm(s.read.QueryRowContext(ctx, "SELECT "+formColumns+" FROM forms f WHERE f.id = ? AND f.deleted = 0", id).Scan)
}

// Forms lists all forms by name, with what they hold.
func (s *Store) Forms(ctx context.Context) ([]FormState, error) {
	rows, err := s.read.QueryContext(ctx, "SELECT "+formColumns+`,
		coalesce((SELECT count FROM holdings WHERE form_id = f.id AND state = 'new'), 0),
		coalesce((SELECT count FROM holdings WHERE form_id = f.id AND state = 'done'), 0),
		coalesce((SELECT count FROM holdings WHERE form_id = f.id AND state = 'suspected'), 0)
		FROM forms f WHERE f.deleted = 0 ORDER BY f.name COLLATE NOCASE, f.id`)
	if err != nil {
		return nil, wrap("forms", err)
	}

	forms, err := collectRows(rows, func(scan func(...any) error) (FormState, error) {
		var (
			state   FormState
			failure error
		)

		state.Form, failure = scanForm(scan, &state.New, &state.Done, &state.Suspected)

		return state, failure
	})
	if err != nil {
		return nil, err
	}

	refused, err := s.refused(ctx)
	if err != nil {
		return nil, err
	}

	for index := range forms {
		forms[index].Refused = refused[forms[index].ID]
	}

	return forms, nil
}

func (s *Store) refused(ctx context.Context) (map[int64][]Refusal, error) {
	rows, err := s.read.QueryContext(ctx, "SELECT form_id, reason, count, last_at FROM refusals ORDER BY last_at DESC")
	if err != nil {
		return nil, wrap("refusals", err)
	}

	refused := map[int64][]Refusal{}

	_, err = collectRows(rows, func(scan func(...any) error) (struct{}, error) {
		var (
			id, last int64
			one      Refusal
		)

		failure := scan(&id, &one.Reason, &one.Count, &last)
		one.LastAt = fromStamp(last)
		refused[id] = append(refused[id], one)

		return struct{}{}, wrap("refusals", failure)
	})

	return refused, err
}

// Refuse counts entries that were not stored.
func (s *Store) Refuse(ctx context.Context, formID int64, reason string, count int64) error {
	_, err := s.write.ExecContext(ctx, `INSERT INTO refusals (form_id, reason, count, last_at) SELECT id, ?2, ?3, ?4 FROM forms WHERE id = ?1
		ON CONFLICT DO UPDATE SET count = count + excluded.count, last_at = excluded.last_at`, formID, reason, count, stamp(s.options.Now()))

	return wrap("refuse", err)
}

// ForgetRefusals starts counting again.
func (s *Store) ForgetRefusals(ctx context.Context, formID int64) error {
	_, err := s.write.ExecContext(ctx, "DELETE FROM refusals WHERE form_id = ?", formID)

	return wrap("refusals", err)
}

func list(texts []string) string {
	if len(texts) == 0 {
		return "[]"
	}

	data, err := json.Marshal(texts)
	if err != nil {
		panic(err) // Strings always become JSON.
	}

	return string(data)
}

// CreateForm stores a new form under an address that nobody can guess.
func (s *Store) CreateForm(ctx context.Context, form *Form) (int64, error) {
	var id int64

	row := s.write.QueryRowContext(ctx, `INSERT INTO forms
		(key, name, sites, thanks, recipients, hook, hook_secret, hook_internal, keep_days, keep_address, uploads, judge_text, words, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		strings.ToLower(rand.Text()), form.Name, list(form.Sites), form.Thanks, list(form.Recipients), form.Hook, form.HookSecret, form.HookInternal,
		form.KeepDays, form.KeepAddress, form.Uploads, form.JudgeText, list(form.Words), stamp(s.options.Now()))

	err := row.Scan(&id)

	return id, wrap("create form", err)
}

// UpdateForm changes the settings of a form. The address stays. What waits for a recipient or an address that is gone
// is not sent any more.
func (s *Store) UpdateForm(ctx context.Context, form *Form) error {
	return s.transaction(ctx, func(transaction *sql.Tx) error {
		result, err := transaction.ExecContext(ctx, `UPDATE forms SET name = ?, sites = ?, thanks = ?, recipients = ?, hook = ?, hook_secret = ?,
			hook_internal = ?, keep_days = ?, keep_address = ?, uploads = ?, judge_text = ?, words = ? WHERE id = ? AND deleted = 0`,
			form.Name, list(form.Sites), form.Thanks, list(form.Recipients), form.Hook, form.HookSecret, form.HookInternal, form.KeepDays, form.KeepAddress,
			form.Uploads, form.JudgeText, list(form.Words), form.ID)
		if err != nil {
			return wrap("update form", err)
		}

		if count, failure := result.RowsAffected(); failure != nil || count == 0 {
			return wrap("update form", orNotFound(failure))
		}

		_, err = transaction.ExecContext(ctx, `DELETE FROM deliveries WHERE form_id = ?1 AND state <> 'sent' AND
			(kind = 'mail' AND target NOT IN (SELECT value FROM json_each(?2)) OR kind = 'hook' AND target <> ?3)`, form.ID, list(form.Recipients), form.Hook)

		return wrap("update form", err)
	})
}

func orNotFound(err error) error {
	if err == nil {
		return ErrNotFound
	}

	return err
}

// Expiring counts the entries of a form that would go at once if they were kept for so many days.
func (s *Store) Expiring(ctx context.Context, formID int64, days int) (int64, error) {
	var count int64

	if days == 0 {
		return 0, nil
	}

	err := s.read.QueryRowContext(ctx, "SELECT count(*) FROM entries WHERE form_id = ? AND tick < ?", formID, (s.tick() - daysOf(days)).Milliseconds()).Scan(&count)

	return count, wrap("count", err)
}

func daysOf(days int) time.Duration {
	const day = 24 * time.Hour

	return time.Duration(days) * day
}

// DeleteForm deletes a form and everything that people sent with it.
func (s *Store) DeleteForm(ctx context.Context, id int64) error {
	if err := s.change(ctx, "delete form", "UPDATE forms SET deleted = 1 WHERE id = ? AND deleted = 0", id); err != nil {
		return err
	}

	s.Queued.Raise()

	for more := true; more; {
		cleaned, err := s.Clean(ctx)
		if err != nil {
			return err
		}

		more = cleaned.More
	}

	return s.erase(ctx)
}

func collectRows[T any](rows *sql.Rows, read func(scan func(...any) error) (T, error)) (found []T, err error) {
	defer func() { err = errors.Join(err, wrap("read", rows.Close())) }()

	for rows.Next() {
		one, err := read(rows.Scan)
		if err != nil {
			return nil, err
		}

		found = append(found, one)
	}

	return found, wrap("read", rows.Err())
}
