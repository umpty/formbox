package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/web"
)

const cameFor = "X-Forwarded-For"

func (w *world) signIn(t *testing.T, from, password string) int {
	t.Helper()

	return w.call(t, http.MethodPost, "/login", url.Values{"password": {password}}, cameFor, from).status
}

func wait(t *testing.T, what string, until func() bool) {
	t.Helper()

	for deadline := time.Now().Add(time.Minute); !until(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

func TestWhoTriedTheLeastGoesFirst(t *testing.T) {
	t.Parallel()

	turns := &web.Turns{}
	assert.True(t, "a free turn", turns.Take(t.Context(), 1))

	order := make(chan float64, 200)
	refused := make(chan float64, 200)
	begin := func(tried float64) {
		before := turns.Waiting()

		go func() {
			if turns.Take(t.Context(), tried) {
				order <- tried
			} else {
				refused <- tried
			}
		}()

		wait(t, "it waits", func() bool { return turns.Waiting() > before || turns.Waiting() == 64 })
	}

	begin(0.9)
	begin(0.2)

	for range 62 {
		begin(0.5)
	}

	begin(0.1)
	assert.Equal(t, "who tried the most has no place", <-refused, 0.9)

	turns.Leave()
	assert.Equal(t, "first", <-order, 0.1)

	select {
	case <-order:
		t.Error("two at once")
	case <-time.After(50 * time.Millisecond):
	}

	turns.Leave()
	assert.Equal(t, "second", <-order, 0.2)

	ctx, cancel := context.WithCancel(t.Context())
	gone := make(chan bool, 1)
	before := turns.Waiting()

	go func() { gone <- turns.Take(ctx, 0) }()

	wait(t, "it waits", func() bool { return turns.Waiting() > before })
	cancel()
	assert.True(t, "who hung up has no turn", !<-gone)

	for range 62 {
		turns.Leave()
		<-order
	}

	turns.Leave()
	assert.True(t, "free again", turns.Take(t.Context(), 1))
}

func TestChecksOnePasswordAtATime(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.client = &http.Client{}

	assert.Equal(t, "the owner signs in", world.signIn(t, home, phrase), http.StatusOK)

	leave, taken := world.pages.Occupy(t.Context())
	assert.True(t, "a turn", taken)

	done := make(chan int, 1)

	go func() { done <- world.signIn(t, "203.0.113.5", phrase) }()

	select {
	case <-done:
		t.Error("two passwords were checked at once")
	case <-time.After(500 * time.Millisecond):
	}

	assert.Equal(t, "the owner has a turn of his own", world.signIn(t, home, phrase), http.StatusOK)
	leave()
	assert.Equal(t, "then it is", <-done, http.StatusOK)
}

const home = "2001:db8:1:7::1"

// Somebody with a network of his own guesses as often as he can, from everywhere in it.
func TestGuessingDoesNotLockTheOwnerOut(t *testing.T) {
	t.Parallel()

	world := start(t, nil).enter(t)
	world.client = &http.Client{}

	assert.Equal(t, "the owner signs in", world.signIn(t, home, phrase), http.StatusOK)

	statuses := map[int]int{}
	for number := range 250 {
		statuses[world.signIn(t, fmt.Sprintf("2001:db8:1:%x::1", 8+number*7), "x")]++
	}

	assert.Equal(t, "all in one wide network", statuses, map[int]int{http.StatusUnprocessableEntity: 39, http.StatusTooManyRequests: 211})
	assert.Equal(t, "the owner in the same network", world.signIn(t, home, phrase), http.StatusOK)
	assert.Equal(t, "somebody elsewhere", world.signIn(t, "203.0.113.9", phrase), http.StatusOK)
}
