package door_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/umpty/formbox/internal/assert"
	"github.com/umpty/formbox/internal/door"
)

const patience = time.Minute

func TestMakesRoomForNewConnections(t *testing.T) {
	t.Parallel()

	server := start(t, 3)
	oldest := dial(t, server)

	for range 2 {
		dial(t, server)
		time.Sleep(20 * time.Millisecond)
	}

	for range 5 {
		fresh := dial(t, server)
		send(t, fresh, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
		readAnswer(t, fresh)
	}

	_, err := oldest.Read(make([]byte, 1))
	assert.True(t, "the oldest silent connection was closed", err != nil)
}

func TestLeavesClaimedConnectionsAlone(t *testing.T) {
	t.Parallel()

	server := start(t, 1)
	first := dial(t, server)
	send(t, first, "POST /claimed HTTP/1.1\r\nHost: x\r\nContent-Length: 4\r\n\r\nbo")
	time.Sleep(1500 * time.Millisecond)

	second := dial(t, server)
	send(t, second, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	assert.OK(t, second.SetReadDeadline(time.Now().Add(100*time.Millisecond)))

	_, err := second.Read(make([]byte, 1))
	assert.True(t, "the second waits", err != nil)

	send(t, first, "dy")
	readAnswer(t, first)
	assert.OK(t, second.SetReadDeadline(time.Now().Add(patience)))
	readAnswer(t, second)
}

// Asking for something does not keep a place, or a stranger could hold all of them with half a request or many small ones.
func TestStrangersGiveTheirPlacesAway(t *testing.T) {
	t.Parallel()

	server := start(t, 2)
	half := dial(t, server)
	send(t, half, "POST /claimed/not HTTP/1.1\r\nHost: x\r\nContent-Length: 4\r\n\r\nbo")
	time.Sleep(100 * time.Millisecond)

	busy := dial(t, server)

	const ping = "GET / HTTP/1.1\r\nHost: x\r\n\r\n"

	for range 8 {
		send(t, busy, ping)
		readAnswer(t, busy)
		time.Sleep(200 * time.Millisecond)
	}

	fresh := dial(t, server)
	send(t, fresh, ping)
	readAnswer(t, fresh)

	_, err := half.Read(make([]byte, 1))
	assert.True(t, "half a request gave its place away", err != nil && !errors.Is(err, os.ErrDeadlineExceeded))

	send(t, dial(t, server), ping)

	// Whoever asks all the time does not become younger by that.
	for range 30 {
		_, err = io.WriteString(busy, ping)
		if err == nil {
			_, err = busy.Read(make([]byte, 1000))
		}

		if err != nil {
			break
		}

		time.Sleep(100 * time.Millisecond)
	}

	assert.True(t, "small requests gave their place away", err != nil && !errors.Is(err, os.ErrDeadlineExceeded))
}

func start(t *testing.T, limit int) net.Addr {
	t.Helper()

	inner := assert.Must((&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0"))(t)
	server := &http.Server{
		ReadHeaderTimeout: patience,
		ConnContext:       door.Context,
		ConnState:         door.State,
		Handler: http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
			if strings.HasPrefix(request.URL.Path, "/claimed") {
				door.Claim(request.Context())
			}

			if request.URL.Path == "/claimed/not" {
				door.Unclaim(request.Context())
			}

			if _, err := io.ReadAll(request.Body); err != nil && request.URL.Path != "/claimed/not" {
				t.Errorf("body: %v", err)
			}
		}),
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		assert.Is(t, "serve", server.Serve(door.Listen(inner, limit)), http.ErrServerClosed)
	}()

	t.Cleanup(func() {
		assert.OK(t, server.Shutdown(context.WithoutCancel(t.Context())))
		<-done
	})

	return inner.Addr()
}

func dial(t *testing.T, server net.Addr) net.Conn {
	t.Helper()

	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", server.String())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { assert.Close(t, conn) })

	if err := conn.SetDeadline(time.Now().Add(patience)); err != nil {
		t.Fatal(err)
	}

	return conn
}

func send(t *testing.T, conn net.Conn, text string) {
	t.Helper()

	if _, err := io.WriteString(conn, text); err != nil {
		t.Fatal(err)
	}
}

func readAnswer(t *testing.T, conn net.Conn) {
	t.Helper()

	answer, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}

	if err := answer.Body.Close(); err != nil {
		t.Fatal(err)
	}
}
