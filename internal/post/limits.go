package post

import (
	"sync"
	"time"

	"golang.org/x/time/rate"
)

const (
	// calmMinutes is how many minutes of the rate may come at once.
	calmMinutes = 6
	// floodTimes is how much more than the rate is still stored, as suspected.
	floodTimes = 10

	visitorEvery  = 10 * time.Second
	visitorBurst  = 10
	visitorAtOnce = 4
	manyVisitors  = 2000
)

// shares divides what a form gets among the people who fill it in. Everything is in memory only.
type shares struct {
	perMinute int
	now       func() time.Time

	mutex sync.Mutex
	forms map[int64]*portion
}

type portion struct {
	calm, flood *rate.Limiter
	visitors    map[string]*guest
}

type guest struct {
	limiter *rate.Limiter
	busy    int
}

func newShares(perMinute int, now func() time.Time) *shares {
	return &shares{perMinute: perMinute, now: now, forms: map[int64]*portion{}}
}

func (s *shares) of(formID int64) *portion {
	found, known := s.forms[formID]
	if !known {
		limit := rate.Every(time.Minute / time.Duration(s.perMinute))
		found = &portion{
			calm: rate.NewLimiter(limit, s.perMinute*calmMinutes), flood: rate.NewLimiter(limit*floodTimes, s.perMinute*calmMinutes*floodTimes),
			visitors: map[string]*guest{},
		}
		s.forms[formID] = found
	}

	return found
}

// guest finds what one visitor has left of a form. When there are too many, those who have everything left are forgotten,
// and after that all of them.
func (s *portion) guest(network string, now time.Time) *guest {
	found, known := s.visitors[network]
	if known {
		return found
	}

	if len(s.visitors) >= manyVisitors {
		for name, one := range s.visitors {
			if one.busy == 0 && one.limiter.TokensAt(now) >= visitorBurst {
				delete(s.visitors, name)
			}
		}
	}

	if len(s.visitors) >= manyVisitors {
		for name, one := range s.visitors {
			if one.busy == 0 {
				delete(s.visitors, name)
			}
		}
	}

	found = &guest{limiter: rate.NewLimiter(rate.Every(visitorEvery), visitorBurst)}
	s.visitors[network] = found

	return found
}

// enter takes one of the places that a visitor has at a form. The result gives it back.
func (s *shares) enter(formID int64, network string) (leave func(), entered bool) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	guest := s.of(formID).guest(network, s.now())
	if guest.busy >= visitorAtOnce {
		return nil, false
	}

	guest.busy++

	return func() {
		s.mutex.Lock()
		defer s.mutex.Unlock()

		guest.busy--
	}, true
}

type pacing int

const (
	calm pacing = iota
	fast
)

// spend counts an entry, or gives the reason to refuse it. A visitor pays first, so that one alone cannot use up what the
// form gets.
func (s *shares) spend(formID int64, network string) (pace pacing, problem string) {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	now := s.now()
	part := s.of(formID)

	if network != "" && !part.guest(network, now).limiter.AllowN(now, 1) {
		return fast, Alone
	}

	if !part.flood.AllowN(now, 1) {
		return fast, TooFast
	}

	if !part.calm.AllowN(now, 1) {
		return fast, ""
	}

	return calm, ""
}
