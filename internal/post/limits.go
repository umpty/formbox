package post

import (
	"maps"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/umpty/formbox/internal/visitor"
)

const (
	// calmMinutes is how many minutes of the rate may come at once.
	calmMinutes = 6
	// floodTimes is how much more than the rate is stored of those who send for the first time, and as much again of what
	// is suspected.
	floodTimes = 10

	// One visitor can send this many entries at once, and as many again in that time.
	visitorEntries = 10
	visitorTime    = 100 * time.Second
	// The first entries of a visitor are not held against him because others send much.
	firstEntries = 3
	firstTime    = time.Hour
	// largestEntries is how many of the largest entries one visitor can store in a day.
	largestEntries = 10
	// budgetShare is the part of the storage that is more than one visitor gets.
	budgetShare = 32
	day         = 24 * time.Hour
	// What takes less than this part of what a visitor can store is not worth to be remembered, and more than this many
	// entries are not.
	worthPart    = 1000
	manyDeposits = 50000
)

// shares divides what a form gets among the people who fill it in. Everything is in memory only.
type shares struct {
	perMinute int
	now       func() time.Time
	// stored is what visitors stored, in bytes, whatever the form.
	stored *visitor.Purse
	budget int64

	mutex sync.Mutex
	forms map[int64]*portion
	// deposits are the entries of the last day by their names, so that a visitor gets their room back when they are deleted.
	deposits map[string]deposit
}

type deposit struct {
	from visitor.Visitor
	size int64
	at   time.Time
}

// portion is what one form gets. Entries of three kinds have a rate each, so that none takes anything from the others.
type portion struct {
	// calm is for those who sent before, first for those who did not, and suspected for what is suspected anyway.
	calm, first, suspected *rate.Limiter

	entries, firsts *visitor.Purse
}

func newShares(perMinute int, budget int64, now func() time.Time) *shares {
	return &shares{
		perMinute: perMinute, now: now, stored: visitor.NewPurse(float64(budget), day), budget: budget,
		forms: map[int64]*portion{}, deposits: map[string]deposit{},
	}
}

func (s *shares) of(formID int64) *portion {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	found, known := s.forms[formID]
	if !known {
		limiter := func(times int) *rate.Limiter {
			return rate.NewLimiter(rate.Every(time.Minute/time.Duration(s.perMinute*times)), s.perMinute*times*calmMinutes)
		}

		found = &portion{
			calm: limiter(1), first: limiter(floodTimes), suspected: limiter(floodTimes),
			entries: visitor.NewPurse(visitorEntries, visitorTime), firsts: visitor.NewPurse(firstEntries, firstTime),
		}
		s.forms[formID] = found
	}

	return found
}

// spend counts an entry, or gives the reason to refuse it. A visitor pays first, so that one alone cannot use up what the
// form gets. Nobody is suspected because of others: that takes more than a few entries of his own.
func (s *shares) spend(formID int64, from *visitor.Visitor, suspected bool) (hurried bool, problem string) { //nolint:revive // it says which rate the entry uses
	now := s.now()
	part := s.of(formID)

	if !from.Shared && !part.entries.Take(from, 1, now) {
		return false, Alone
	}

	switch {
	case suspected:
	case !from.Shared && part.firsts.Take(from, 1, now) && part.first.AllowN(now, 1), part.calm.AllowN(now, 1):
		return false, ""
	default:
		hurried = true
	}

	if !part.suspected.AllowN(now, 1) {
		return hurried, TooFast
	}

	return hurried, ""
}

// store takes room from what a visitor can store in a day. Without enough of it, the answer is how long that takes.
func (s *shares) store(from *visitor.Visitor, size int64) (wait time.Duration, taken bool) {
	if from.Shared || s.stored.Take(from, float64(size), s.now()) {
		return 0, true
	}

	return s.stored.Wait(from, float64(size), s.now()), false
}

// back returns room that was not used after all.
func (s *shares) back(from *visitor.Visitor, size int64) {
	if !from.Shared {
		s.stored.Give(from, float64(size), s.now())
	}
}

// keep remembers whose room an entry takes. A second click takes none.
func (s *shares) keep(uid string, from *visitor.Visitor, size int64) {
	if from.Shared || size < s.budget/worthPart {
		return
	}

	s.mutex.Lock()
	defer s.mutex.Unlock()

	if _, known := s.deposits[uid]; known {
		s.back(from, size)

		return
	}

	now := s.now()

	if len(s.deposits) >= manyDeposits {
		maps.DeleteFunc(s.deposits, func(_ string, one deposit) bool { return now.Sub(one.at) >= day })
	}

	if len(s.deposits) < manyDeposits {
		s.deposits[uid] = deposit{from: *from, size: size, at: now}
	}
}

// deleted gives the room of entries back to those who sent them. A part of it came back by itself since then.
func (s *shares) deleted(uids []string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	now := s.now()

	for _, uid := range uids {
		one, known := s.deposits[uid]
		if !known {
			continue
		}

		delete(s.deposits, uid)

		if left := 1 - float64(now.Sub(one.at))/float64(day); left > 0 {
			s.stored.Give(&one.from, float64(one.size)*left, now)
		}
	}
}
