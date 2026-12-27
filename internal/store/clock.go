package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

const (
	// longestBreak is how much of the time between two runs counts for the age of an entry. The clock of the machine
	// may have been wrong before or after, and then an entry would be deleted that is minutes old.
	longestBreak = 24 * time.Hour
	// jump is a difference between two clocks that no correction in small steps explains.
	jump = time.Minute
	// longestWait is more than any plan for the next attempt. Later ones come from a clock that was wrong.
	longestWait = 24 * time.Hour
	// manyLeaps is how many leaps of the clock are remembered.
	manyLeaps = 100
)

// ticker measures the age of entries by the time that passes, and not by the clock on the wall, which can be set.
type ticker struct {
	mutex sync.Mutex
	// base is the age of the data when it was opened, and wall the time on the wall at the latest look.
	base time.Duration
	wall time.Time
	seen time.Duration
	past history
}

// history is what the clock on the wall did, in milliseconds, so that a correction finds what it corrects.
type history struct {
	Leaps []leap `json:"leaps,omitempty"`
	// Behind is how far the clock was set back beyond everything that it had leapt before.
	Behind int64 `json:"behind,omitempty"`
}

// leap is time that went by on the wall and not in the program: a break between two runs, or a clock that was set ahead.
type leap struct {
	Wall int64 `json:"wall"`
	// Aged is how much of it counted for the age of the data, and At the age right after it.
	Aged int64 `json:"aged,omitempty"`
	At   int64 `json:"at"`
}

// ahead notes time on the wall. It returns by how much the data ages, which is nothing when the program was running.
func (h *history) ahead(wall, at int64, running bool) (aged int64) { //nolint:revive // it is what the leap was
	made := min(h.Behind, wall)
	h.Behind -= made

	if wall -= made; wall == 0 {
		return 0
	}

	if !running {
		aged = min(wall, longestBreak.Milliseconds())
	}

	h.Leaps = append(h.Leaps, leap{Wall: wall, Aged: aged, At: at + aged})
	h.Leaps = h.Leaps[max(len(h.Leaps)-manyLeaps, 0):]

	return aged
}

// correction is a part of the age that was none, and since when everything has it.
type correction struct{ since, less int64 }

// back takes back what a clock that was wrong added to the age, the latest first. When in doubt entries stay longer.
func (h *history) back(wall int64) (corrections []correction) {
	for index := len(h.Leaps) - 1; index >= 0 && wall > 0; index-- {
		one := &h.Leaps[index]
		taken := min(one.Wall, wall)
		one.Wall -= taken
		wall -= taken

		if less := one.Aged - min(one.Wall, one.Aged); less > 0 {
			corrections = append(corrections, correction{since: one.At, less: less})
			one.Aged -= less
			one.At -= less

			for later := index + 1; later < len(h.Leaps); later++ {
				h.Leaps[later].At -= less
			}
		}
	}

	h.Leaps = slices.DeleteFunc(h.Leaps, func(one leap) bool { return one.Wall == 0 })
	h.Behind += wall

	return corrections
}

// tick returns how long the data is in use.
func (s *Store) tick() time.Duration {
	s.ticker.mutex.Lock()
	defer s.ticker.mutex.Unlock()

	return s.ticker.base + s.options.Passed()
}

// startClock goes on where the previous run stopped.
func (s *Store) startClock(ctx context.Context) error {
	var (
		base, wall int64
		past       string
	)

	if err := s.write.QueryRowContext(ctx, "SELECT tick, wall, history FROM clock").Scan(&base, &wall, &past); err != nil {
		return wrap("clock", err)
	}

	if err := json.Unmarshal([]byte(past), &s.ticker.past); err != nil {
		return wrap("clock", err)
	}

	now := s.options.Now()
	s.ticker.base = time.Duration(base) * time.Millisecond
	s.ticker.wall = now

	if wall == 0 {
		return nil
	}

	since := now.Sub(fromStamp(wall))

	err := s.leapt(ctx, since, false)
	if err != nil && !errors.Is(err, ErrFull) {
		return err
	}

	return s.planAgain(ctx, min(since, 0))
}

// KeepTime writes down how much time passed and notices when the clock on the wall was set.
// It returns by how much.
func (s *Store) KeepTime(ctx context.Context) (time.Duration, error) {
	s.ticker.mutex.Lock()

	now, passed := s.options.Now(), s.options.Passed()
	drift := now.Round(0).Sub(s.ticker.wall.Round(0)) - (passed - s.ticker.seen)
	s.ticker.wall, s.ticker.seen = now, passed

	s.ticker.mutex.Unlock()

	if drift.Abs() < jump {
		drift = 0
	}

	if err := s.planAgain(ctx, min(drift, 0)); err != nil {
		return drift, err
	}

	return drift, s.leapt(ctx, drift, true)
}

// leapt changes the age by what the clock on the wall did, and writes down the time.
func (s *Store) leapt(ctx context.Context, wall time.Duration, running bool) error {
	return s.transaction(ctx, func(transaction *sql.Tx) error {
		s.ticker.mutex.Lock()
		defer s.ticker.mutex.Unlock()

		past := history{Leaps: slices.Clone(s.ticker.past.Leaps), Behind: s.ticker.past.Behind}
		base := s.ticker.base

		if wall > 0 {
			base += time.Duration(past.ahead(wall.Milliseconds(), (base+s.options.Passed()).Milliseconds(), running)) * time.Millisecond
		}

		if wall < 0 {
			for _, one := range past.back(-wall.Milliseconds()) {
				base -= time.Duration(one.less) * time.Millisecond

				if err := rejuvenate(ctx, transaction, one); err != nil {
					return err
				}
			}
		}

		written, err := json.Marshal(past)
		if err != nil {
			return wrap("clock", err)
		}

		_, err = transaction.ExecContext(ctx, "UPDATE clock SET tick = ?, wall = ?, history = ?",
			(base + s.options.Passed()).Milliseconds(), stamp(s.ticker.wall), string(written))
		if err == nil {
			s.ticker.base, s.ticker.past = base, past
		}

		return wrap("clock", err)
	})
}

// rejuvenate corrects the age of what came after the clock was wrong.
func rejuvenate(ctx context.Context, transaction *sql.Tx, one correction) error {
	for _, query := range []string{
		"UPDATE entries SET tick = max(tick - ?1, 0) WHERE tick >= ?2",
		"UPDATE deliveries SET tick = max(tick - ?1, 0) WHERE tick >= ?2",
		"UPDATE forms SET summary_tick = max(summary_tick - ?1, 0) WHERE summary_tick >= ?2",
		"UPDATE forms SET warned_tick = max(warned_tick - ?1, 0) WHERE warned_tick >= ?2",
	} {
		if _, err := transaction.ExecContext(ctx, query, one.less, one.since); err != nil {
			return wrap("clock", err)
		}
	}

	return nil
}

// planAgain moves the next attempts back together with a clock that was set back. They would be late by as much.
// The jump is not known when the server stopped before it noted the wrong time, so what is too far away becomes due.
func (s *Store) planAgain(ctx context.Context, back time.Duration) error {
	if back > -jump {
		back = 0
	}

	now := stamp(s.options.Now())

	result, err := s.write.ExecContext(ctx, `UPDATE deliveries SET next_at = CASE WHEN next_at + ?1 > ?2 THEN ?3 ELSE max(next_at + ?1, 0) END
		WHERE state = 'waiting' AND next_at > ?4`,
		back.Milliseconds(), now+longestWait.Milliseconds(), now, plannedAfter(back, now))
	if err != nil {
		return wrap("plan again", err)
	}

	count, err := result.RowsAffected()
	if count > 0 {
		s.Queued.Raise()
	}

	return wrap("plan again", err)
}

// plannedAfter limits the search to what has to change.
func plannedAfter(back time.Duration, now int64) int64 {
	if back < 0 {
		return -1
	}

	return now + longestWait.Milliseconds()
}
