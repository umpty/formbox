// Package door limits how many connections are open, so that nobody who says little can hold all of them.
package door

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// grace is how long a connection may take to ask for something before its place can be given away.
	grace = time.Second
	look  = 50 * time.Millisecond
)

type contextKey struct{}

// Listener accepts connections, and only so many at once.
type Listener struct {
	net.Listener

	limit int

	mutex sync.Mutex
	// The time is when the connection came or when its latest claim ended. It is zero while it is claimed.
	open   map[*connection]time.Time
	left   chan struct{}
	closed chan struct{}
	once   sync.Once
}

// Listen wraps a listener. Beyond the limit a new connection takes the place of the one that nobody has claimed for the
// longest time. Otherwise somebody could hold every place, by saying nothing or by asking for things that are open to all.
func Listen(inner net.Listener, limit int) *Listener {
	return &Listener{
		Listener: inner, limit: limit, open: map[*connection]time.Time{}, left: make(chan struct{}, 1), closed: make(chan struct{}),
	}
}

// Accept waits for a connection and makes room for it.
func (l *Listener) Accept() (net.Conn, error) {
	inner, err := l.Listener.Accept()
	if err != nil {
		return nil, err //nolint:wrapcheck // the HTTP server compares it and looks for Temporary
	}

	conn := &connection{Conn: inner, listener: l}

	for !l.enter(conn) {
		select {
		case <-l.left:
		case <-time.After(look):
		case <-l.closed:
			return nil, errors.Join(net.ErrClosed, inner.Close())
		}
	}

	return conn, nil
}

func (l *Listener) enter(conn *connection) bool {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	if len(l.open) >= l.limit {
		stranger := l.longestStranger()
		if stranger == nil || !l.end(stranger) {
			return false
		}
	}

	l.open[conn] = time.Now()

	return true
}

func (l *Listener) longestStranger() *connection {
	var longest *connection

	since := time.Now().Add(-grace)

	for conn, idle := range l.open {
		if !idle.IsZero() && idle.Before(since) {
			longest, since = conn, idle
		}
	}

	return longest
}

// end closes a connection to make room. The caller holds the lock.
func (l *Listener) end(conn *connection) bool {
	delete(l.open, conn)

	err := conn.Conn.Close()

	return err == nil || errors.Is(err, net.ErrClosed)
}

// mark notes when the claim of a connection ended, or that somebody claimed it when the time is zero.
func (l *Listener) mark(conn *connection, since time.Time) {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	if idle, found := l.open[conn]; found && (since.IsZero() || idle.IsZero()) {
		l.open[conn] = since
	}

	l.wake()
}

func (l *Listener) leave(conn *connection) {
	l.mutex.Lock()
	defer l.mutex.Unlock()

	delete(l.open, conn)
	l.wake()
}

func (l *Listener) wake() {
	select {
	case l.left <- struct{}{}:
	default:
	}
}

// Close stops accepting.
func (l *Listener) Close() error {
	l.once.Do(func() { close(l.closed) })

	return l.Listener.Close() //nolint:wrapcheck // passed through unchanged
}

type connection struct {
	net.Conn

	listener *Listener
}

func (c *connection) Close() error {
	defer c.listener.leave(c)

	return c.Conn.Close() //nolint:wrapcheck // passed through unchanged
}

// Context puts the connection of a listener of this package into the context of its requests.
// It is meant for the field ConnContext of an http.Server.
func Context(ctx context.Context, conn net.Conn) context.Context {
	return context.WithValue(ctx, contextKey{}, conn)
}

// State notes when a connection waits for its next request. It is meant for the field ConnState of an http.Server.
// The end of a handler would be too early, because the answer is not sent then.
func State(conn net.Conn, state http.ConnState) {
	if kept, ok := conn.(*connection); ok && state == http.StateIdle {
		kept.listener.mark(kept, time.Now())
	}
}

// Claim keeps the connection of a request open until its answer is sent. It is for whoever is known, or got a share.
func Claim(ctx context.Context) { markContext(ctx, time.Time{}) }

// Unclaim ends a claim early, because the request turned out to deserve none.
func Unclaim(ctx context.Context) { markContext(ctx, time.Now()) }

func markContext(ctx context.Context, since time.Time) {
	if conn, ok := ctx.Value(contextKey{}).(*connection); ok {
		conn.listener.mark(conn, since)
	}
}
