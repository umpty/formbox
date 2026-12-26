package main_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests attack a server from outside. They know nothing about its code.

const pairs = "Content-Type: application/x-www-form-urlencoded\r\n"

// begin opens a connection and sends the start of a request.
func begin(t *testing.T, running *server, path, more string, length, sent int) net.Conn {
	t.Helper()

	host := strings.TrimPrefix(running.address, "http://")

	conn, err := (&net.Dialer{Timeout: patience}).DialContext(t.Context(), "tcp", host)
	if err != nil {
		return nil
	}

	writer := bufio.NewWriter(conn)

	_, err = fmt.Fprintf(writer, "POST %s HTTP/1.1\r\nHost: %s\r\n%sContent-Length: %d\r\n\r\n%s", path, host, more, length, strings.Repeat("x", sent))
	if err = errors.Join(err, writer.Flush()); err != nil {
		// The server did not want to have all of it, which is its right.
		return conn
	}

	return conn
}

func from(address int) string {
	return fmt.Sprintf("X-Forwarded-For: 198.%d.%d.%d\r\n", 18+address>>16&1, address>>8&255, address&255)
}

// fillIn sends an entry on a connection of its own and returns the status, or zero without an answer.
func fillIn(t *testing.T, address string, visitor int) int {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	body := url.Values{nameKey: {visitorName}, messageKey: {fmt.Sprintf("message %d", visitor)}}.Encode()

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader(body))
	check(t, err)

	request.Close = true
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.113.%d", visitor%250))

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0
	}

	_, err = io.Copy(io.Discard, response.Body)
	check(t, errors.Join(err, response.Body.Close()))

	return response.StatusCode
}

func allTaken(t *testing.T, what string, statuses []int) {
	t.Helper()

	counts := map[int]int{}
	for _, status := range statuses {
		counts[status]++
	}

	t.Logf("%s: %v", what, counts)

	if counts[http.StatusOK] != len(statuses) {
		t.Errorf("%s: %v, want only 200", what, counts)
	}
}

// flood opens so many connections a second, each from another visitor, and sends a head and one byte. It goes on until
// it is stopped.
func flood(t *testing.T, running *server, path string, perSecond int) (stop func()) {
	t.Helper()

	done := make(chan struct{})

	var (
		work  sync.WaitGroup
		mutex sync.Mutex
		conns []net.Conn
	)

	work.Go(func() {
		ticker := time.NewTicker(time.Second / time.Duration(perSecond))
		defer ticker.Stop()

		for number := 0; ; number++ {
			select {
			case <-ticker.C:
			case <-done:
				return
			}

			work.Go(func() {
				conn := begin(t, running, path, pairs+from(number), 1000, 1)

				mutex.Lock()
				defer mutex.Unlock()

				conns = append(conns, conn)
			})
		}
	})

	return func() {
		close(done)
		work.Wait()

		for _, conn := range conns {
			if conn != nil {
				shut(t, conn)
			}
		}
	}
}

// Whoever knows the address of one form sends bodies that never end, from many addresses.
func TestSlowBodiesDoNotStopOtherVisitors(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	running := serve(t, t.TempDir())
	owner := settle(t, running)
	other := newForm(t, running, owner)
	calm := flood(t, running, owner.path, 200)

	time.Sleep(5 * time.Second)

	attacked, untouched := make([]int, 0, 30), make([]int, 0, 30)
	pages := make([]int, 0, 30)

	for visitor := range 30 {
		attacked = append(attacked, fillIn(t, running.address+owner.path, visitor))
		untouched = append(untouched, fillIn(t, running.address+other, visitor))
		pages = append(pages, get(t, owner.client, running.address+"/").status)

		time.Sleep(50 * time.Millisecond)
	}

	calm()
	allTaken(t, "the same form", attacked)
	allTaken(t, "another form", untouched)
	allTaken(t, "pages of the owner", pages)
	running.stop(t)
}

// One visitor sends large bodies to a form that takes files, as many as he can and none of them complete.
func TestLargeBodiesOfOneVisitorDoNotStopOthers(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	running := serve(t, t.TempDir())
	owner := settle(t, running, "uploads", "yes")

	const large = 10 << 20

	conns := make([]net.Conn, 0, 20)

	for range cap(conns) {
		conns = append(conns, begin(t, running, owner.path, "Content-Type: multipart/form-data; boundary=x\r\n"+from(1), large, large-1))
	}

	statuses := make([]int, 0, 30)
	for visitor := range cap(statuses) {
		statuses = append(statuses, fillIn(t, running.address+owner.path, visitor))
	}

	for _, conn := range conns {
		if conn != nil {
			shut(t, conn)
		}
	}

	allTaken(t, "others", statuses)
	running.stop(t)
}

func TestSlowLoginsDoNotLockOutTheOwner(t *testing.T) {
	t.Parallel()

	coverage.Lock()
	defer coverage.Unlock()

	running := serve(t, t.TempDir())
	owner := settle(t, running)
	calm := flood(t, running, "/login", 200)

	time.Sleep(5 * time.Second)

	statuses := make([]int, 0, 60)
	for visitor := range cap(statuses) / 2 {
		statuses = append(statuses, get(t, owner.client, running.address+"/").status, fillIn(t, running.address+owner.path, visitor))

		time.Sleep(50 * time.Millisecond)
	}

	calm()
	allTaken(t, "pages of the owner and entries", statuses)
	running.stop(t)
}
