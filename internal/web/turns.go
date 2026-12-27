package web

import (
	"context"
	"sync"
)

// manyTurns is how many wait to have a password checked.
const manyTurns = 64

// turns lets one password be checked at a time, because each check takes much memory and a processor. Who tried the
// least goes first, so that somebody who guesses does not keep others waiting.
type turns struct {
	mutex   sync.Mutex
	taken   bool
	waiting []*turn
}

type turn struct {
	tried float64
	// mine tells whether the turn came, or that others tried less and there is no place to wait.
	mine chan bool
}

// take waits for a turn. Without one the answer is false.
func (t *turns) take(ctx context.Context, tried float64) bool {
	own := t.wait(tried)

	select {
	case mine := <-own.mine:
		return mine
	case <-ctx.Done():
	}

	t.mutex.Lock()
	left := t.remove(own)
	t.mutex.Unlock()

	if !left && <-own.mine {
		t.leave()
	}

	return false
}

func (t *turns) wait(tried float64) *turn {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	own := &turn{tried: tried, mine: make(chan bool, 1)}
	if !t.taken {
		t.taken = true
		own.mine <- true

		return own
	}

	if t.waiting = append(t.waiting, own); len(t.waiting) > manyTurns {
		last := t.waiting[0]

		for _, one := range t.waiting {
			if one.tried >= last.tried {
				last = one
			}
		}

		t.remove(last)
		last.mine <- false
	}

	return own
}

// remove takes somebody out of the line, and tells whether he was in it. The caller holds the lock.
func (t *turns) remove(gone *turn) bool {
	for index, one := range t.waiting {
		if one == gone {
			t.waiting = append(t.waiting[:index], t.waiting[index+1:]...)

			return true
		}
	}

	return false
}

// leave gives the turn to the next.
func (t *turns) leave() {
	t.mutex.Lock()
	defer t.mutex.Unlock()

	if len(t.waiting) == 0 {
		t.taken = false

		return
	}

	next := t.waiting[0]

	for _, one := range t.waiting {
		if one.tried < next.tried {
			next = one
		}
	}

	t.remove(next)
	next.mine <- true
}
