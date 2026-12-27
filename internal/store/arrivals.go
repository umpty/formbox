package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/umpty/formbox/internal/form"
	"github.com/umpty/formbox/internal/spam"
)

const (
	batchCount = 256
	batchBytes = 32 << 20
	// rowBytes is what an entry takes in the file besides its content, with its rows in all indexes.
	rowBytes = 4 << 10

	// singly is how many entries of a form are mailed one by one in an hour. The others come in a summary.
	singly   = 30
	mailSpan = time.Hour
)

// The states of an entry.
const (
	New       = "new"
	Done      = "done"
	Suspected = "suspected"
)

// Arrival is an entry that is about to be stored.
type Arrival struct {
	Form       *Form
	ReceivedAt time.Time
	Fields     []form.Field
	Files      []form.File
	Title      string
	Excerpt    string
	Clues      []spam.Clue
	Suspected  bool
	Address    string
	Site       string
	// Digest is the same when somebody sends the same again by accident, within the time that Again says. Without a time
	// every entry stands for itself.
	Digest []byte
	Again  time.Duration
}

type arrival struct {
	*Arrival

	uid    string
	fields string
	folded string
	clues  string
	done   chan stored
}

// errNoRoom is a full storage that was seen in time. When the disk itself is full, the transaction is broken.
var errNoRoom = fmt.Errorf("%w: no room is left", ErrFull)

type stored struct {
	uid string
	err error
}

// Add stores an entry together with its deliveries and returns its identifier, or that of the earlier one that it repeats.
// When it returns without an error, the entry is on the disk.
func (s *Store) Add(what *Arrival) (string, error) {
	next := arrival{Arrival: what, uid: strings.ToLower(rand.Text()), done: make(chan stored, 1)}

	fields, err := json.Marshal(notNil(what.Fields))
	if err != nil {
		return "", wrap("store entry", err)
	}

	clues, err := json.Marshal(notNil(what.Clues))
	if err != nil {
		return "", wrap("store entry", err)
	}

	next.fields, next.clues, next.folded = string(fields), string(clues), foldAll(what)

	select {
	case s.arrivals <- &next:
		result := <-next.done

		return result.uid, result.err
	case <-s.stop:
		return "", ErrClosed
	}
}

func foldAll(what *Arrival) string {
	var text strings.Builder

	for _, field := range what.Fields {
		text.WriteString(field.Name + "\n" + field.Value + "\n")
	}

	for _, file := range what.Files {
		text.WriteString(file.Name + "\n")
	}

	return spam.Fold(text.String())
}

func notNil[T any](list []T) []T {
	if list == nil {
		return []T{}
	}

	return list
}

func (s *Store) writeArrivals() {
	for {
		select {
		case one := <-s.arrivals:
			s.storeBatch(s.collect(one))
		case <-s.stop:
			return
		}
	}
}

// collect takes everything that waits right now, so that one flush of the disk serves all of it.
func (s *Store) collect(one *arrival) []*arrival {
	batch := []*arrival{one}
	size := one.room()

	for len(batch) < batchCount && size < batchBytes {
		select {
		case one := <-s.arrivals:
			batch = append(batch, one)
			size += one.room()
		default:
			return batch
		}
	}

	return batch
}

func (s *Store) storeBatch(batch []*arrival) {
	ctx := context.Background()
	results := make([]stored, len(batch))

	err := s.measure(ctx)
	if err == nil {
		left := s.space.left

		if err = s.insert(ctx, batch, results); err != nil {
			s.space.left = left
		}
	}

	if err != nil && len(batch) > 1 {
		for _, one := range batch {
			s.storeBatch([]*arrival{one})
		}

		return
	}

	for index, one := range batch {
		if err != nil {
			results[index] = stored{err: err}
		}

		one.done <- results[index]
	}

	if err == nil {
		s.Queued.Raise()
	}
}

// insert stores a batch in one transaction. What is refused by itself does not hold up the others.
func (s *Store) insert(ctx context.Context, batch []*arrival, results []stored) error {
	return s.transaction(ctx, func(transaction *sql.Tx) error {
		held, err := s.held(ctx, transaction.QueryContext)
		if err != nil {
			return err
		}

		for index, one := range batch {
			uid, err := s.insertOne(ctx, transaction, one, held)

			switch {
			case errors.Is(err, ErrPart), errors.Is(err, errNoRoom), errors.Is(err, ErrNotFound):
				results[index] = stored{err: err}
			case err != nil:
				return err
			default:
				results[index] = stored{uid: uid}
			}
		}

		return nil
	})
}

// room is what an entry takes in the file.
func (a *arrival) room() int64 {
	total := rowBytes + len(a.fields) + len(a.folded) + len(a.clues) + len(a.Title) + len(a.Excerpt)
	for _, file := range a.Files {
		total += len(file.Content) + len(file.Name) + len(file.Field)
	}

	return int64(total)
}

func (s *Store) insertOne(ctx context.Context, transaction *sql.Tx, one *arrival, held *held) (string, error) {
	tick := s.tick()

	if one.Again > 0 {
		var earlier string

		err := transaction.QueryRowContext(ctx, `UPDATE entries SET copies = copies + 1 WHERE id = (SELECT max(id) FROM entries
			WHERE form_id = ? AND digest = ? AND tick > ?) RETURNING uid`, one.Form.ID, one.Digest, (tick - one.Again).Milliseconds()).Scan(&earlier)
		if err == nil {
			return earlier, nil
		}

		if !errors.Is(err, sql.ErrNoRows) {
			return "", wrap("store entry", err)
		}
	}

	if err := held.admit(one, &s.space); err != nil {
		return "", err
	}

	state := New
	if one.Suspected {
		state = Suspected
	}

	var id int64

	row := transaction.QueryRowContext(ctx, `INSERT INTO entries
		(uid, form_id, received_at, tick, state, title, excerpt, fields, folded, clues, address, site, digest, files, room)
		SELECT ?1, id, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15 FROM forms WHERE id = ?2 AND deleted = 0 RETURNING id`,
		one.uid, one.Form.ID, stamp(one.ReceivedAt), tick.Milliseconds(), state, one.Title, one.Excerpt, one.fields, one.folded, one.clues,
		one.Address, one.Site, notNil(one.Digest), len(one.Files), one.room())
	if err := row.Scan(&id); err != nil {
		return "", wrap("store entry", err)
	}

	for position, file := range one.Files {
		_, err := transaction.ExecContext(ctx, "INSERT INTO files (entry_id, position, field, name, type, size, content) VALUES (?, ?, ?, ?, ?, ?, ?)",
			id, position+1, file.Field, file.Name, file.Type, len(file.Content), notNil(file.Content))
		if err != nil {
			return "", wrap("store file", err)
		}
	}

	return one.uid, s.queue(ctx, transaction, id)
}

// queue plans what has to be sent about an entry. The mail of many entries at once is replaced by a summary, and one
// about suspected entries comes once a day.
func (s *Store) queue(ctx context.Context, transaction *sql.Tx, id int64) error {
	var (
		state, recipients, hook string
		formID, mailed          int64
	)

	tick := s.tick()

	row := transaction.QueryRowContext(ctx, `SELECT e.state, e.form_id, f.recipients, f.hook, (SELECT count(*) FROM (SELECT 1 FROM entries
		WHERE form_id = e.form_id AND tick > ?2 AND id <> e.id AND state <> 'suspected' AND unsaid = 0 LIMIT ?3))
		FROM entries e JOIN forms f ON f.id = e.form_id WHERE e.id = ?1`, id, (tick - mailSpan).Milliseconds(), singly)
	if err := row.Scan(&state, &formID, &recipients, &hook, &mailed); err != nil {
		return wrap("queue", err)
	}

	if state == Suspected {
		_, err := transaction.ExecContext(ctx, "UPDATE entries SET unsaid = 1 WHERE id = ?", id)

		return wrap("queue", err)
	}

	if mailed >= singly && recipients != "[]" {
		if _, err := transaction.ExecContext(ctx, "UPDATE entries SET unsaid = 1 WHERE id = ?", id); err != nil {
			return wrap("queue", err)
		}

		recipients = "[]"
	}

	_, err := transaction.ExecContext(ctx, `INSERT INTO deliveries (uid, form_id, entry_id, kind, target, next_at, tick)
		SELECT lower(hex(randomblob(16))), ?1, ?2, 'mail', value, ?5, ?6 FROM json_each(?3)
		UNION ALL SELECT lower(hex(randomblob(16))), ?1, ?2, 'hook', ?4, ?5, ?6 WHERE ?4 <> ''`,
		formID, id, recipients, hook, stamp(s.options.Now()), tick.Milliseconds())

	return wrap("queue", err)
}
