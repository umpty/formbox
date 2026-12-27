package post

import (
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
)

// shares divides what a form gets among the people who fill it in. Everything is in memory only.
type shares struct {
	perMinute int
	now       func() time.Time
	// stored is what visitors stored, in bytes, whatever the form.
	stored *visitor.Purse

	mutex sync.Mutex
	forms map[int64]*portion
}

// portion is what one form gets. Entries of three kinds have a rate each, so that none takes anything from the others.
type portion struct {
	// calm is for those who sent before, first for those who did not, and suspected for what is suspected anyway.
	calm, first, suspected *rate.Limiter

	entries, firsts *visitor.Purse
}

func newShares(perMinute int, budget int64, now func() time.Time) *shares {
	return &shares{perMinute: perMinute, now: now, stored: visitor.NewPurse(float64(budget), day), forms: map[int64]*portion{}}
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

// store takes room from what a visitor can store in a day. The result gives it back when it was not used.
func (s *shares) store(from *visitor.Visitor, size int64) (back func(), taken bool) {
	if from.Shared {
		return func() {}, true
	}

	if !s.stored.Take(from, float64(size), s.now()) {
		return nil, false
	}

	return func() { s.stored.Give(from, float64(size), s.now()) }, true
}
