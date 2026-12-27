package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

// The kinds of deliveries.
const (
	Mail = "mail"
	Hook = "hook"
)

// The states of a delivery.
const (
	Waiting = "waiting"
	Sent    = "sent"
	Failed  = "failed"
)

const (
	// summaryPause is the time between two summaries of entries that came too fast, and suspicionPause between two that
	// only say that something is suspected.
	summaryPause   = time.Hour
	suspicionPause = 24 * time.Hour
	// warningPause is the time between two warnings about the storage.
	warningPause = 24 * time.Hour
	// summaryLife is how long a summary stays after it was made.
	summaryLife = 7 * 24 * time.Hour
)

// Delivery is one thing to send to one target.
type Delivery struct {
	ID       int64
	UID      string
	FormID   int64
	EntryID  int64
	Kind     string
	Target   string
	Summary  *Summary
	State    string
	Attempts int
	NextAt   time.Time
	LastAt   time.Time
	Error    string
}

// Summary tells about entries that were not mailed one by one.
type Summary struct {
	New       int64 `json:"new"`
	Suspected int64 `json:"suspected"`
	// Storage is how full the room for the form is, when it is time to warn.
	Storage Level `json:"storage,omitempty"`
}

// Result is how an attempt went. A nil Next with an error means that it was the last one.
type Result struct {
	Error string
	Next  *time.Time
}

// Trouble is what does not arrive.
type Trouble struct {
	Kind    string
	Waiting int64
	Failed  int64
	Error   string
}

const deliveryColumns = "id, uid, form_id, coalesce(entry_id, 0), kind, target, note, state, attempts, next_at, last_at, last_error"

func scanDelivery(scan func(...any) error) (Delivery, error) {
	var (
		one        Delivery
		note       string
		next, last int64
	)

	err := scan(&one.ID, &one.UID, &one.FormID, &one.EntryID, &one.Kind, &one.Target, &note, &one.State, &one.Attempts, &next, &last, &one.Error)
	if err != nil {
		return one, wrap("delivery", err)
	}

	one.NextAt, one.LastAt = fromStamp(next), fromStamp(last)

	if note != "" {
		err = json.Unmarshal([]byte(note), &one.Summary)
	}

	return one, wrap("delivery", err)
}

func (s *Store) deliveriesOf(ctx context.Context, entryID int64) ([]Delivery, error) {
	rows, err := s.read.QueryContext(ctx, "SELECT "+deliveryColumns+" FROM deliveries WHERE entry_id = ? ORDER BY id", entryID)
	if err != nil {
		return nil, wrap("deliveries", err)
	}

	return collectRows(rows, scanDelivery)
}

// Due returns the next delivery of each form that is due, so that no form holds up another. It also tells when to look
// again if nothing happens before.
func (s *Store) Due(ctx context.Context, kind string) (due []Delivery, next time.Time, err error) {
	now := stamp(s.options.Now())

	rows, err := s.read.QueryContext(ctx, "SELECT "+deliveryColumns+` FROM deliveries WHERE id IN (
		SELECT (SELECT d.id FROM deliveries d WHERE d.state = 'waiting' AND d.kind = ?1 AND d.form_id = f.id AND d.next_at <= ?2 ORDER BY d.next_at, d.id LIMIT 1)
		FROM forms f WHERE f.deleted = 0) ORDER BY next_at, id`, kind, now)
	if err != nil {
		return nil, time.Time{}, wrap("due", err)
	}

	if due, err = collectRows(rows, scanDelivery); err != nil {
		return nil, time.Time{}, err
	}

	var later sql.NullInt64

	err = s.read.QueryRowContext(ctx, "SELECT min(next_at) FROM deliveries WHERE state = 'waiting' AND kind = ? AND next_at > ?", kind, now).Scan(&later)
	if later.Valid {
		next = fromStamp(later.Int64)
	}

	return due, next, wrap("due", err)
}

// EntryOf finds what a delivery is about, or tells that it is gone.
func (s *Store) EntryOf(ctx context.Context, delivery *Delivery) (Entry, error) {
	var uid string

	err := s.read.QueryRowContext(ctx, "SELECT e.uid FROM entries e JOIN deliveries d ON d.entry_id = e.id WHERE d.id = ? AND d.state = 'waiting'",
		delivery.ID).Scan(&uid)
	if err != nil {
		return Entry{}, wrap("entry", err)
	}

	return s.Entry(ctx, uid)
}

// Settle writes down how an attempt went.
func (s *Store) Settle(ctx context.Context, id int64, result Result) error {
	state, next := Sent, int64(0)

	if result.Error != "" {
		state = Failed
		if result.Next != nil {
			state, next = Waiting, stamp(*result.Next)
		}
	}

	_, err := s.write.ExecContext(ctx, `UPDATE deliveries SET state = ?, attempts = attempts + 1, next_at = ?, last_at = ?, last_error = ?
		WHERE id = ? AND state = 'waiting'`, state, next, stamp(s.options.Now()), result.Error, id)

	return wrap("settle", err)
}

// Retry makes everything due at once that failed or waits, of a kind or of one entry.
func (s *Store) Retry(ctx context.Context, kind, uid string) error {
	defer s.Queued.Raise()

	_, err := s.write.ExecContext(ctx, `UPDATE deliveries SET state = 'waiting', attempts = CASE state WHEN 'failed' THEN 0 ELSE attempts END, next_at = ?1
		WHERE state <> 'sent' AND (?2 = '' OR kind = ?2) AND (?3 = '' OR entry_id = (SELECT id FROM entries WHERE uid = ?3))`,
		stamp(s.options.Now()), kind, uid)

	return wrap("retry", err)
}

// Trouble lists what does not arrive, by kind, with everything that waits behind it.
func (s *Store) Trouble(ctx context.Context) ([]Trouble, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT d.kind, count(*) FILTER (WHERE d.state = 'waiting'), count(*) FILTER (WHERE d.state = 'failed'),
		(SELECT l.last_error FROM deliveries l WHERE l.kind = d.kind AND (l.state = 'failed' OR l.state = 'waiting' AND l.attempts > 0) ORDER BY l.last_at DESC LIMIT 1)
		FROM deliveries d JOIN forms f ON f.id = d.form_id AND f.deleted = 0
		WHERE d.state <> 'sent' GROUP BY d.kind HAVING sum(d.state = 'failed' OR d.attempts > 0) > 0 ORDER BY d.kind DESC`)
	if err != nil {
		return nil, wrap("trouble", err)
	}

	return collectRows(rows, func(scan func(...any) error) (Trouble, error) {
		var one Trouble

		failure := scan(&one.Kind, &one.Waiting, &one.Failed, &one.Error)

		return one, wrap("trouble", failure)
	})
}

// Summarize plans mails about entries that were not mailed one by one, and about a storage that gets full, when it is
// time for that.
func (s *Store) Summarize(ctx context.Context) error {
	defer s.Queued.Raise()

	usage, err := s.Usage(ctx)
	if err != nil {
		return err
	}

	tick := s.tick()

	return s.transaction(ctx, func(transaction *sql.Tx) error {
		plans, err := unsaid(ctx, transaction, tick)
		if err != nil {
			return err
		}

		warnings, err := s.warnings(ctx, transaction, &usage, tick)
		if err != nil {
			return err
		}

		for form, level := range warnings {
			plan := plans[form]
			plan.Storage = level
			plans[form] = plan
		}

		for form, summary := range plans {
			if err := s.planSummary(ctx, transaction, form, summary); err != nil {
				return err
			}
		}

		return nil
	})
}

// unsaid counts what belongs in a summary now.
func unsaid(ctx context.Context, transaction *sql.Tx, tick time.Duration) (map[int64]Summary, error) {
	rows, err := transaction.QueryContext(ctx, `SELECT f.id, count(*) FILTER (WHERE e.state <> 'suspected'), count(*) FILTER (WHERE e.state = 'suspected')
		FROM entries e JOIN forms f ON f.id = e.form_id WHERE e.unsaid = 1 AND f.deleted = 0 AND f.recipients <> '[]'
		AND (f.summary_tick IS NULL OR f.summary_tick <= ?1 OR f.summary_tick <= ?2 AND e.form_id IN (SELECT form_id FROM entries WHERE unsaid = 1 AND state <> 'suspected'))
		GROUP BY f.id`, (tick - suspicionPause).Milliseconds(), (tick - summaryPause).Milliseconds())
	if err != nil {
		return nil, wrap("summary", err)
	}

	plans := map[int64]Summary{}

	_, err = collectRows(rows, func(scan func(...any) error) (struct{}, error) {
		var (
			form int64
			one  Summary
		)

		failure := scan(&form, &one.New, &one.Suspected)
		plans[form] = one

		return struct{}{}, wrap("summary", failure)
	})

	return plans, err
}

// warnings finds the forms whose recipients have to know that there is little room: once a day, and at once when it got
// worse. When it is about the whole storage, nobody needs a mail for each of his forms.
func (*Store) warnings(ctx context.Context, transaction *sql.Tx, usage *Usage, tick time.Duration) (map[int64]Level, error) {
	warnings, levels := map[int64]Level{}, map[int64]Level{}
	for _, one := range usage.Forms {
		levels[one.ID] = one.Level
	}

	rows, err := transaction.QueryContext(ctx, `SELECT id, recipients, CASE WHEN warned_tick > ? THEN warned_level ELSE 0 END FROM forms
		WHERE deleted = 0 AND recipients <> '[]' ORDER BY id`, (tick - warningPause).Milliseconds())
	if err != nil {
		return nil, wrap("warning", err)
	}

	told := map[string]bool{}

	_, err = collectRows(rows, func(scan func(...any) error) (struct{}, error) {
		var (
			form       int64
			recipients string
			said       Level
		)

		failure := scan(&form, &recipients, &said)
		level := max(levels[form], usage.Level)

		if level > said && (level > usage.Level || !told[recipients]) {
			warnings[form] = level
		}

		told[recipients] = true

		return struct{}{}, wrap("warning", failure)
	})

	return warnings, err
}

func (s *Store) planSummary(ctx context.Context, transaction *sql.Tx, formID int64, summary Summary) error {
	note, err := json.Marshal(summary)
	if err != nil {
		return wrap("summary", err)
	}

	tick := s.tick().Milliseconds()
	do := func(query string, arguments ...any) {
		if err == nil {
			_, err = transaction.ExecContext(ctx, query, arguments...)
		}
	}

	do(`INSERT INTO deliveries (uid, form_id, kind, target, note, next_at, tick) SELECT lower(hex(randomblob(16))), f.id, 'mail', value, ?2, ?3, ?4
		FROM forms f, json_each(f.recipients) WHERE f.id = ?1`, formID, string(note), stamp(s.options.Now()), tick)

	if summary.New+summary.Suspected > 0 {
		do("UPDATE entries SET unsaid = 0 WHERE form_id = ? AND unsaid = 1", formID)
		do("UPDATE forms SET summary_tick = ? WHERE id = ?", tick, formID)
	}

	if summary.Storage > Roomy {
		do("UPDATE forms SET warned_tick = ?, warned_level = ? WHERE id = ?", tick, summary.Storage, formID)
	}

	return wrap("summary", err)
}
