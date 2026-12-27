package store

import (
	"context"
	"database/sql"
	"time"
)

const (
	spaceInterval = time.Second
	copiesOnDisk  = 2
	// largestText is more than an entry without files takes.
	largestText = 1 << 20
	// tightPart is the part of the room that is left when it is time to warn, and tightDisk what is little in any case.
	tightPart = 5
	tightDisk = 64 << 20

	// Nobody knows who fills in a form. So one form gets a half of the storage, and what is suspected an eighth of it.
	// All that is suspected gets a quarter.
	formShare      = 2
	suspectedShare = 8
	suspicionShare = 4
	// A quarter of the storage is reserved. Every form has the same part of it, which others cannot take.
	reservedShare = 4
	// What has files leaves this much of the part of a form and of the whole to what has none.
	textShare    = 8
	allTextShare = 16
)

type space struct {
	measured time.Duration
	known    bool
	// total is how many bytes the data may take, and left how many still fit.
	total int64
	left  int64
}

// Level is how full something is.
type Level int

// The levels, from good to bad.
const (
	Roomy Level = iota
	// Tight means that it is time to do something.
	Tight
	// Full means that not even an entry without files fits for sure.
	Full
)

// Usage is how much room the data takes. The journal comes on top, which has at most 64 MB when nothing is written.
type Usage struct {
	Used int64
	Free int64
	// Total is how much the data can take, with what the disk has free now.
	Total int64
	Level Level
	// Forms are those whose own part is tight or full.
	Forms []FormLevel
}

// FormLevel is how full the part of a form is.
type FormLevel struct {
	ID    int64
	Name  string
	Level Level
}

// Worst is the level that is the most urgent.
func (u *Usage) Worst() Level {
	worst := u.Level
	for _, one := range u.Forms {
		worst = max(worst, one.Level)
	}

	return worst
}

// Usage measures the data and the disk.
func (s *Store) Usage(ctx context.Context) (Usage, error) {
	usage, room, err := s.look(ctx)
	if err != nil {
		return usage, err
	}

	usage.Total = room.total

	disk := (usage.Free - s.options.MinFree) / copiesOnDisk

	switch {
	case room.left < largestText:
		usage.Level = Full
	case room.left < room.total/tightPart, disk < tightDisk:
		usage.Level = Tight
	}

	held, err := s.held(ctx, s.read.QueryContext)
	if err != nil {
		return usage, err
	}

	rows, err := s.read.QueryContext(ctx, "SELECT id, name FROM forms WHERE deleted = 0 ORDER BY name COLLATE NOCASE, id")
	if err != nil {
		return usage, wrap("forms", err)
	}

	forms, err := collectRows(rows, func(scan func(...any) error) (FormLevel, error) {
		var one FormLevel

		failure := scan(&one.ID, &one.Name)

		return one, wrap("forms", failure)
	})

	for _, one := range forms {
		if one.Level = held.level(one.ID, room, s.options.Largest); one.Level > usage.Level {
			usage.Forms = append(usage.Forms, one)
		}
	}

	return usage, err
}

// look measures what is used and how much still fits.
func (s *Store) look(ctx context.Context) (Usage, space, error) {
	var usage Usage

	row := s.read.QueryRowContext(ctx, `SELECT (page_count - freelist_count) * page_size
		FROM pragma_page_count, pragma_freelist_count, pragma_page_size`)
	if err := row.Scan(&usage.Used); err != nil {
		return usage, space{}, wrap("size", err)
	}

	available, err := free(s.options.Directory)
	if err != nil {
		return usage, space{}, wrap("free space", err)
	}

	usage.Free = available

	// What is stored is in the journal first, and for a while in both.
	left := (usage.Free - s.options.MinFree) / copiesOnDisk
	if s.options.MaxStorage > 0 {
		left = min(left, s.options.MaxStorage-usage.Used)
	}

	return usage, space{total: max(usage.Used+left, 0), left: left}, nil
}

// measure finds out once a second how much fits. In between, what is stored is counted.
// Only the goroutine that stores arrivals calls it.
func (s *Store) measure(ctx context.Context) error {
	now := s.options.Passed()
	if s.space.known && now-s.space.measured < spaceInterval {
		return nil
	}

	_, room, err := s.look(ctx)
	if err != nil {
		return err
	}

	s.space = room
	s.space.measured, s.space.known = now, true

	return nil
}

// held is how much every form holds, and all suspected entries together.
type held struct {
	forms     map[int64]*holding
	suspected int64
}

type holding struct {
	all, suspected int64
	uploads        bool
}

type querying func(ctx context.Context, query string, arguments ...any) (*sql.Rows, error)

func (*Store) held(ctx context.Context, query querying) (*held, error) {
	rows, err := query(ctx, `SELECT f.id, coalesce(sum(h.size), 0), coalesce(sum(h.size) FILTER (WHERE h.state = 'suspected'), 0), f.uploads
		FROM forms f LEFT JOIN holdings h ON h.form_id = f.id WHERE f.deleted = 0 GROUP BY f.id`)
	if err != nil {
		return nil, wrap("holdings", err)
	}

	found := &held{forms: map[int64]*holding{}}

	_, err = collectRows(rows, func(scan func(...any) error) (struct{}, error) {
		var (
			id  int64
			one holding
		)

		failure := scan(&id, &one.all, &one.suspected, &one.uploads)
		found.forms[id] = &one
		found.suspected += one.suspected

		return struct{}{}, wrap("holdings", failure)
	})

	return found, err
}

// reserved is what the other forms have not used yet of the room that is kept for them.
func (h *held) reserved(formID, total int64) int64 {
	var reserved int64

	each := total / reservedShare / int64(max(len(h.forms), 1))

	for id, one := range h.forms {
		if id != formID {
			reserved += max(each-one.all, 0)
		}
	}

	return reserved
}

// room is how much still fits for a form, of entries with or without files.
func (h *held) room(formID int64, files bool, room space) int64 { //nolint:revive // it is what the entry has
	most, left := room.total/formShare, room.left-h.reserved(formID, room.total)
	if files {
		most, left = most-most/textShare, left-room.total/allTextShare
	}

	return min(most-h.forms[formID].all, left)
}

// level tells how full the part of a form is. It is tight as soon as the largest files do not fit any more.
func (h *held) level(formID int64, room space, largest int64) Level {
	left, needed := h.room(formID, false, room), int64(largestText)
	if h.forms[formID].uploads {
		needed += largest
	}

	switch {
	case left < largestText:
		return Full
	case left < (h.forms[formID].all+left)/tightPart, h.room(formID, true, room) < needed:
		return Tight
	default:
		return Roomy
	}
}

// admit takes the room for an entry, or says why there is none. What is refused takes nothing.
func (h *held) admit(one *arrival, room *space) error {
	own, known := h.forms[one.Form.ID]
	if !known {
		return ErrNotFound
	}

	size := one.room()

	switch {
	case size > room.left:
		return errNoRoom
	case size > h.room(one.Form.ID, len(one.Files) > 0, *room),
		one.Suspected && (own.suspected+size > room.total/suspectedShare || h.suspected+size > room.total/suspicionShare):
		return ErrPart
	}

	room.left -= size
	own.all += size

	if one.Suspected {
		own.suspected += size
		h.suspected += size
	}

	return nil
}
