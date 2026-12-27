package store

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"time"

	codes "modernc.org/sqlite/lib"
)

const (
	sessionIdle = 7 * 24 * time.Hour
	sessionLife = 30 * 24 * time.Hour
	sessionNote = time.Minute
	// The networks that somebody signed in from.
	networkLife  = 90 * 24 * time.Hour
	manyNetworks = 20
)

// Password returns the hash of the password, or nothing when none was chosen yet.
func (s *Store) Password(ctx context.Context) (string, error) {
	var hash string

	err := s.read.QueryRowContext(ctx, "SELECT password FROM account").Scan(&hash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}

	return hash, wrap("password", err)
}

// SetPassword stores the hash of a new password and ends every session. Networks that somebody signed in from
// with the old one are strange again.
func (s *Store) SetPassword(ctx context.Context, hash string) error {
	return s.transaction(ctx, func(transaction *sql.Tx) error {
		_, err := transaction.ExecContext(ctx,
			"INSERT INTO account (id, password) VALUES (1, ?) ON CONFLICT DO UPDATE SET password = excluded.password", hash)
		if err != nil {
			return wrap("password", err)
		}

		_, err = transaction.ExecContext(ctx, "DELETE FROM sessions; DELETE FROM networks")

		return wrap("sessions", err)
	})
}

// NewSession starts a session and returns its secret. Only its hash is kept.
func (s *Store) NewSession(ctx context.Context) (string, error) {
	secret := rand.Text() + rand.Text()
	hash := sha256.Sum256([]byte(secret))
	now := stamp(s.options.Now())

	_, err := s.write.ExecContext(ctx, "DELETE FROM sessions WHERE seen_at < ? OR created_at < ?",
		now-sessionIdle.Milliseconds(), now-sessionLife.Milliseconds())
	if err != nil {
		return "", wrap("session", err)
	}

	_, err = s.write.ExecContext(ctx, "INSERT INTO sessions (hash, created_at, seen_at) VALUES (?1, ?2, ?2)", hash[:], now)

	return secret, wrap("session", err)
}

// UseSession tells whether a session is valid, and keeps it alive.
func (s *Store) UseSession(ctx context.Context, secret string) (bool, error) {
	hash := sha256.Sum256([]byte(secret))
	now := stamp(s.options.Now())

	var created, seen int64

	err := s.read.QueryRowContext(ctx, "SELECT created_at, seen_at FROM sessions WHERE hash = ?", hash[:]).Scan(&created, &seen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}

	if err != nil {
		return false, wrap("session", err)
	}

	if now-seen > sessionIdle.Milliseconds() || now-created > sessionLife.Milliseconds() {
		return false, nil
	}

	// The pages have to work on a full disk, because that is when they are needed.
	if now-seen > sessionNote.Milliseconds() {
		if _, err := s.write.ExecContext(ctx, "UPDATE sessions SET seen_at = ? WHERE hash = ?", now, hash[:]); err != nil && code(err) != codes.SQLITE_FULL {
			return false, wrap("session", err)
		}
	}

	return true, nil
}

// EndSession ends a session.
func (s *Store) EndSession(ctx context.Context, secret string) error {
	hash := sha256.Sum256([]byte(secret))
	_, err := s.write.ExecContext(ctx, "DELETE FROM sessions WHERE hash = ?", hash[:])

	return wrap("session", err)
}

// Remember notes the network that the owner signed in from.
func (s *Store) Remember(ctx context.Context, network string) error {
	now := stamp(s.options.Now())

	return s.transaction(ctx, func(transaction *sql.Tx) error {
		_, err := transaction.ExecContext(ctx, "INSERT INTO networks (network, seen_at) VALUES (?, ?) ON CONFLICT DO UPDATE SET seen_at = excluded.seen_at", network, now)
		if err != nil {
			return wrap("network", err)
		}

		_, err = transaction.ExecContext(ctx, "DELETE FROM networks WHERE seen_at < ? OR network NOT IN (SELECT network FROM networks ORDER BY seen_at DESC LIMIT ?)",
			now-networkLife.Milliseconds(), manyNetworks)

		return wrap("network", err)
	})
}

// Remembers tells whether the owner signed in from a network.
func (s *Store) Remembers(ctx context.Context, network string) (bool, error) {
	var count int

	err := s.read.QueryRowContext(ctx, "SELECT count(*) FROM networks WHERE network = ? AND seen_at >= ?", network, stamp(s.options.Now())-networkLife.Milliseconds()).Scan(&count)

	return count > 0, wrap("network", err)
}
