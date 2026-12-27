package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/spam"
)

const (
	manyRows     = 200
	portionBytes = 16 << 20
	// fewRows is how many whole entries are in memory at once.
	fewRows = 50
)

// Line is an entry as a list shows it.
type Line struct {
	ID         int64
	UID        string
	FormID     int64
	FormName   string
	ReceivedAt time.Time
	State      string
	Title      string
	Excerpt    string
	Files      int
	// Copies is how often it was sent, when somebody clicked twice.
	Copies  int
	Waiting int
	Failed  int
}

// Entry is everything about an entry.
type Entry struct {
	Line

	Fields     []form.Field
	Clues      []spam.Clue
	Address    string
	Site       string
	Attached   []Attached
	Deliveries []Delivery
	// Remains is how long it is kept from now on. Zero means until somebody deletes it.
	Remains time.Duration
}

// Attached is a file of an entry without its content.
type Attached struct {
	Position int
	Field    string
	Name     string
	Type     string
	Size     int64
}

// Filter chooses entries. Empty fields choose everything.
type Filter struct {
	FormID int64
	State  string
	Text   string
	// Chosen limits it to these identifiers, when there are any.
	Chosen []string
}

// where returns conditions. Everything from outside goes into the arguments.
func (f *Filter) where() (conditions string, arguments []any) {
	conditions = "f.deleted = 0"

	if f.FormID != 0 {
		conditions += " AND e.form_id = ?"

		arguments = append(arguments, f.FormID)
	}

	if f.State != "" {
		conditions += " AND e.state = ?"

		arguments = append(arguments, f.State)
	}

	if f.Text != "" {
		conditions += " AND instr(e.folded, ?) > 0"

		arguments = append(arguments, spam.Fold(f.Text))
	}

	if len(f.Chosen) > 0 {
		conditions += " AND e.uid IN (SELECT value FROM json_each(?))"

		arguments = append(arguments, list(f.Chosen))
	}

	return conditions, arguments
}

const lineColumns = `e.id, e.uid, e.form_id, f.name, e.received_at, e.state, e.title, e.excerpt, e.files, e.copies,
	(SELECT count(*) FROM deliveries d WHERE d.entry_id = e.id AND d.state = 'waiting' AND d.attempts > 0),
	(SELECT count(*) FROM deliveries d WHERE d.entry_id = e.id AND d.state = 'failed')`

func scanLine(scan scanner, more ...any) (Line, error) {
	var (
		line     Line
		received int64
	)

	err := scan(append([]any{
		&line.ID, &line.UID, &line.FormID, &line.FormName, &received, &line.State, &line.Title, &line.Excerpt, &line.Files, &line.Copies, &line.Waiting, &line.Failed,
	}, more...)...)
	line.ReceivedAt = fromStamp(received)

	return line, wrap("entry", err)
}

// List returns entries, the latest first, that are older than one with a number. Zero starts with the latest.
func (s *Store) List(ctx context.Context, filter *Filter, before int64, limit int) ([]Line, error) {
	if before == 0 {
		before = math.MaxInt64
	}

	conditions, arguments := filter.where()

	//nolint:gosec // the conditions are made of constants
	rows, err := s.read.QueryContext(ctx, "SELECT "+lineColumns+" FROM entries e JOIN forms f ON f.id = e.form_id WHERE "+conditions+
		" AND e.id < ? ORDER BY e.id DESC LIMIT ?", append(arguments, before, limit)...)
	if err != nil {
		return nil, wrap("entries", err)
	}

	return collectRows(rows, func(scan func(...any) error) (Line, error) { return scanLine(scan) })
}

// Count tells how many entries a filter finds, and the number of the latest one.
func (s *Store) Count(ctx context.Context, filter *Filter) (count, latest int64, err error) {
	conditions, arguments := filter.where()

	err = s.read.QueryRowContext(ctx, "SELECT count(*), coalesce(max(e.id), 0) FROM entries e JOIN forms f ON f.id = e.form_id WHERE "+conditions,
		arguments...).Scan(&count, &latest)

	return count, latest, wrap("count", err)
}

// Entry finds an entry.
func (s *Store) Entry(ctx context.Context, uid string) (Entry, error) {
	var (
		entry         Entry
		fields, clues string
		tick          int64
		days          int
		err           error
	)

	entry.Line, err = scanLine(s.read.QueryRowContext(ctx, "SELECT "+lineColumns+`, e.fields, e.clues, e.address, e.site, e.tick, f.keep_days
		FROM entries e JOIN forms f ON f.id = e.form_id WHERE e.uid = ? AND f.deleted = 0`, uid).Scan,
		&fields, &clues, &entry.Address, &entry.Site, &tick, &days)
	if err != nil {
		return Entry{}, err
	}

	if err = json.Unmarshal([]byte(fields), &entry.Fields); err != nil {
		return Entry{}, wrap("entry", err)
	}

	if err = json.Unmarshal([]byte(clues), &entry.Clues); err != nil {
		return Entry{}, wrap("entry", err)
	}

	if days > 0 {
		entry.Remains = max(time.Duration(tick)*time.Millisecond+daysOf(days)-s.tick(), time.Minute)
	}

	if entry.Attached, err = s.attached(ctx, entry.ID); err != nil {
		return Entry{}, err
	}

	entry.Deliveries, err = s.deliveriesOf(ctx, entry.ID)

	return entry, err
}

func (s *Store) attached(ctx context.Context, id int64) ([]Attached, error) {
	rows, err := s.read.QueryContext(ctx, "SELECT position, field, name, type, size FROM files WHERE entry_id = ? ORDER BY position", id)
	if err != nil {
		return nil, wrap("files", err)
	}

	return collectRows(rows, func(scan func(...any) error) (Attached, error) {
		var one Attached

		failure := scan(&one.Position, &one.Field, &one.Name, &one.Type, &one.Size)

		return one, wrap("files", failure)
	})
}

// File returns an uploaded file.
func (s *Store) File(ctx context.Context, uid string, position int64) (form.File, error) {
	var file form.File

	err := s.read.QueryRowContext(ctx, `SELECT a.field, a.name, a.type, a.content FROM files a JOIN entries e ON e.id = a.entry_id
		JOIN forms f ON f.id = e.form_id WHERE e.uid = ? AND a.position = ? AND f.deleted = 0`, uid, position).
		Scan(&file.Field, &file.Name, &file.Type, &file.Content)

	return file, wrap("file", err)
}

// Move puts entries into another state and tells how many changed. One that turns out to be no spam is sent on now,
// and what still waits about one that turns out to be spam is dropped.
func (s *Store) Move(ctx context.Context, filter *Filter, latest int64, state string) (int, error) {
	defer s.Queued.Raise()

	return s.each(ctx, filter, latest, state, func(transaction *sql.Tx, id int64) error {
		var before string

		err := transaction.QueryRowContext(ctx, "SELECT state FROM entries WHERE id = ?", id).Scan(&before)
		if errors.Is(err, sql.ErrNoRows) {
			// It was deleted a moment ago.
			return nil
		}

		if err != nil {
			return wrap("move", err)
		}

		if _, err := transaction.ExecContext(ctx, "UPDATE entries SET state = ?, unsaid = 0 WHERE id = ?", state, id); err != nil {
			return wrap("move", err)
		}

		switch {
		case state == Suspected:
			_, err := transaction.ExecContext(ctx, "DELETE FROM deliveries WHERE entry_id = ? AND state <> 'sent'", id)

			return wrap("move", err)
		case before == Suspected:
			var known int
			if err := transaction.QueryRowContext(ctx, "SELECT count(*) FROM deliveries WHERE entry_id = ?", id).Scan(&known); err != nil {
				return wrap("move", err)
			}

			if known == 0 {
				return s.queue(ctx, transaction, id)
			}
		}

		return nil
	}, func() {})
}

// each does something with every entry that a filter finds up to a number and that is not in a state yet, some at a time.
// It says when some are done for good.
func (s *Store) each(ctx context.Context, filter *Filter, latest int64, state string, do func(*sql.Tx, int64) error, done func()) (int, error) {
	conditions, arguments := filter.where()
	total := 0

	for before := latest + 1; ; {
		//nolint:gosec // the conditions are made of constants
		rows, err := s.read.QueryContext(ctx, "SELECT e.id, e.room FROM entries e JOIN forms f ON f.id = e.form_id WHERE "+conditions+
			" AND e.id < ? AND e.state <> ? ORDER BY e.id DESC LIMIT ?", append(append([]any{}, arguments...), before, state, manyRows)...)
		if err != nil {
			return total, wrap("entries", err)
		}

		ids, err := portion(rows)
		if err != nil || len(ids) == 0 {
			return total, err
		}

		err = s.transaction(ctx, func(transaction *sql.Tx) error {
			for _, id := range ids {
				if failure := do(transaction, id); failure != nil {
					return failure
				}
			}

			return nil
		})
		if err != nil {
			return total, err
		}

		done()
		s.residue.Store(true)

		// The journal would otherwise need as much room as everything together, when there may be little left.
		if err := s.erase(ctx); err != nil {
			return total, err
		}

		total += len(ids)
		before = ids[len(ids)-1]
	}
}

// portion takes so many entries that one transaction with them stays small, and at least one.
func portion(rows *sql.Rows) ([]int64, error) {
	var (
		ids  []int64
		size int64
	)

	_, err := collectRows(rows, func(scan func(...any) error) (struct{}, error) {
		var id, room int64

		failure := scan(&id, &room)
		if size += room; len(ids) == 0 || size < portionBytes {
			ids = append(ids, id)
		}

		return struct{}{}, wrap("entries", failure)
	})

	return ids, err
}

// Delete removes every entry that a filter finds up to a number, and tells how many. Nothing of them is left in the files.
func (s *Store) Delete(ctx context.Context, filter *Filter, latest int64) (int, error) {
	defer s.Queued.Raise()

	var gone []string

	return s.each(ctx, filter, latest, "", func(transaction *sql.Tx, id int64) error {
		uid, err := deleteEntry(ctx, transaction, id)
		if uid != "" {
			gone = append(gone, uid)
		}

		return err
	}, func() {
		s.Deleted(gone)

		gone = nil
	})
}

// deleteEntry returns the name of the entry, or nothing when it was gone already.
func deleteEntry(ctx context.Context, transaction *sql.Tx, id int64) (uid string, err error) {
	err = transaction.QueryRowContext(ctx, "DELETE FROM entries WHERE id = ? RETURNING uid", id).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	return uid, wrap("delete", err)
}

// Export hands out every entry of a form that a filter finds, the oldest first.
func (s *Store) Export(ctx context.Context, filter *Filter, do func(*Entry) error) error {
	conditions, arguments := filter.where()

	for after := int64(0); ; {
		//nolint:gosec // the conditions are made of constants
		rows, err := s.read.QueryContext(ctx, "SELECT "+lineColumns+", e.fields FROM entries e JOIN forms f ON f.id = e.form_id WHERE "+conditions+
			" AND e.id > ? ORDER BY e.id LIMIT ?", append(append([]any{}, arguments...), after, fewRows)...)
		if err != nil {
			return wrap("entries", err)
		}

		entries, err := collectRows(rows, func(scan func(...any) error) (Entry, error) {
			var (
				entry  Entry
				fields string
			)

			line, failure := scanLine(scan, &fields)
			if failure != nil {
				return entry, failure
			}

			entry.Line = line

			return entry, wrap("entry", json.Unmarshal([]byte(fields), &entry.Fields))
		})
		if err != nil || len(entries) == 0 {
			return err
		}

		for index := range entries {
			if entries[index].Attached, err = s.attached(ctx, entries[index].ID); err != nil {
				return err
			}

			if err := do(&entries[index]); err != nil {
				return err
			}
		}

		after = entries[len(entries)-1].ID
	}
}

// Names returns the names of all fields that a filter finds, in the order in which they first occur.
func (s *Store) Names(ctx context.Context, filter *Filter) ([]string, error) {
	conditions, arguments := filter.where()

	//nolint:gosec // the conditions are made of constants
	rows, err := s.read.QueryContext(ctx, `SELECT json_extract(j.value, '$[0]') AS called FROM entries e JOIN forms f ON f.id = e.form_id, json_each(e.fields) j
		WHERE `+conditions+" GROUP BY called ORDER BY min(e.id * 1000 + j.key)", arguments...)
	if err != nil {
		return nil, wrap("names", err)
	}

	return collectRows(rows, func(scan func(...any) error) (string, error) {
		var name string

		failure := scan(&name)

		return strings.Clone(name), wrap("names", failure)
	})
}
