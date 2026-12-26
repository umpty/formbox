package store

import (
	"context"
	"database/sql"
	"math"
)

const expired = "expired"

// Cleaned is what one step of cleaning did.
type Cleaned struct {
	// Unsent counts entries that were deleted by age before they were sent anywhere or marked as done.
	Unsent int64
	// More is set when there is more to do.
	More bool
}

// Clean removes a part of what is older than its form allows and of what belongs to deleted forms.
func (s *Store) Clean(ctx context.Context) (Cleaned, error) {
	ids, err := s.cleanable(ctx)
	if err != nil {
		return Cleaned{}, err
	}

	if len(ids) == 0 {
		more, failure := s.tidy(ctx)

		return Cleaned{More: more}, failure
	}

	unsent, err := s.remove(ctx, ids)
	if err != nil {
		return Cleaned{}, err
	}

	s.residue.Store(true)
	s.Queued.Raise()

	return Cleaned{Unsent: unsent, More: true}, s.erase(ctx)
}

func (s *Store) cleanable(ctx context.Context) ([]int64, error) {
	const day = 24 * 60 * 60 * 1000

	rows, err := s.read.QueryContext(ctx, `SELECT e.id, e.room FROM forms f CROSS JOIN entries e ON e.form_id = f.id
		AND e.tick < CASE WHEN f.deleted = 1 THEN ?1 WHEN f.keep_days = 0 THEN -1 ELSE ?2 - f.keep_days * ?3 END LIMIT ?4`,
		int64(math.MaxInt64), s.tick().Milliseconds(), day, manyRows)
	if err != nil {
		return nil, wrap("clean", err)
	}

	return portion(rows)
}

// remove deletes what is too old. What nobody has seen, as far as is known, is counted, so that it does not vanish without a word.
func (s *Store) remove(ctx context.Context, ids []int64) (unsent int64, err error) {
	now := stamp(s.options.Now())

	err = s.transaction(ctx, func(transaction *sql.Tx) error {
		for _, id := range ids {
			result, failure := transaction.ExecContext(ctx, `INSERT INTO refusals (form_id, reason, count, last_at)
				SELECT e.form_id, ?1, 1, ?2 FROM entries e JOIN forms f ON f.id = e.form_id AND f.deleted = 0
				WHERE e.id = ?3 AND (EXISTS (SELECT 1 FROM deliveries WHERE entry_id = e.id AND state <> 'sent')
					OR e.state = 'new' AND NOT EXISTS (SELECT 1 FROM deliveries WHERE entry_id = e.id AND state = 'sent'))
				ON CONFLICT DO UPDATE SET count = count + 1, last_at = excluded.last_at`, expired, now, id)
			if failure != nil {
				return wrap("clean", failure)
			}

			counted, failure := result.RowsAffected()
			if failure != nil {
				return wrap("clean", failure)
			}

			unsent += counted

			if failure := deleteEntry(ctx, transaction, id); failure != nil {
				return failure
			}
		}

		return nil
	})

	return unsent, err
}

func (s *Store) tidy(ctx context.Context) (bool, error) {
	for _, step := range []struct {
		query     string
		arguments []any
	}{
		{"DELETE FROM deliveries WHERE entry_id IS NULL AND tick < ?", []any{(s.tick() - summaryLife).Milliseconds()}},
		{"DELETE FROM forms WHERE deleted = 1", nil},
	} {
		result, err := s.write.ExecContext(ctx, step.query, step.arguments...)
		if err != nil {
			return false, wrap("clean", err)
		}

		if count, err := result.RowsAffected(); err != nil {
			return false, wrap("clean", err)
		} else if count > 0 {
			s.residue.Store(true)
		}
	}

	more, err := s.shrink(ctx)
	if err != nil || more {
		return more, err
	}

	return false, s.erase(ctx)
}

// erase takes deleted entries out of the journal. The database itself overwrites them, but the journal keeps the pages
// as they were until it starts again. A reader can be in the way, and then the next cleaning does it.
func (s *Store) erase(ctx context.Context) error {
	if !s.residue.Load() {
		return nil
	}

	// Whatever is deleted from here on raises it again.
	s.residue.Store(false)

	var busy, frames, moved int64

	err := s.write.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &moved)
	if err != nil || busy != 0 {
		s.residue.Store(true)
	}

	return wrap("erase", err)
}

// Erased tells whether nothing of what was deleted is left in the files.
func (s *Store) Erased() bool { return !s.residue.Load() }

// shrink gives a part of the free pages back to the disk and tells whether it is worth to go on.
func (s *Store) shrink(ctx context.Context) (bool, error) {
	before, err := s.freePages(ctx)
	if err != nil || before == 0 {
		return false, err
	}

	// The pragma only works while its rows are read.
	rows, err := s.write.QueryContext(ctx, "PRAGMA incremental_vacuum(4096)")
	if err != nil {
		return false, wrap("shrink", err)
	}

	if _, err = collectRows(rows, func(func(...any) error) (struct{}, error) { return struct{}{}, nil }); err != nil {
		return false, err
	}

	after, err := s.freePages(ctx)

	return after > 0 && after < before, err
}

func (s *Store) freePages(ctx context.Context) (int64, error) {
	var count int64

	err := s.write.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&count)

	return count, wrap("shrink", err)
}
