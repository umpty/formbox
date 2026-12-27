package store

import (
	"context"
	"errors"
	"strings"
)

// OpenWith opens a database whose format has these further steps.
func OpenWith(ctx context.Context, options Options, steps ...string) (*Store, error) {
	store, err := Open(ctx, options)
	if err != nil {
		return nil, err
	}

	if err := store.migrate(ctx, len(migrations()), append(migrations(), steps...)); err != nil {
		return nil, errors.Join(err, store.Close())
	}

	return store, nil
}

// Exec changes the database in a way that the program never does.
func (s *Store) Exec(ctx context.Context, query string, arguments ...any) error {
	_, err := s.write.ExecContext(ctx, query, arguments...)

	return err //nolint:wrapcheck // only for tests
}

// Text returns the first value of a query.
func (s *Store) Text(ctx context.Context, query string) (string, error) {
	var value string

	err := s.write.QueryRowContext(ctx, query).Scan(&value)

	return value, err //nolint:wrapcheck // only for tests
}

// Hold begins to read and keeps at it until the result is called.
func (s *Store) Hold(ctx context.Context) (release func() error, err error) {
	transaction, err := s.read.BeginTx(ctx, nil)
	if err != nil {
		return nil, err //nolint:wrapcheck // only for tests
	}

	var count int

	err = transaction.QueryRowContext(ctx, "SELECT count(*) FROM entries").Scan(&count)

	return transaction.Rollback, err //nolint:wrapcheck // only for tests
}

// Plan returns how the database looks something up.
func (s *Store) Plan(ctx context.Context, query string) (string, error) {
	rows, err := s.write.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query)
	if err != nil {
		return "", err //nolint:wrapcheck // only for tests
	}

	steps, err := collectRows(rows, func(scan func(...any) error) (string, error) {
		var (
			id, parent, unused int
			step               string
		)

		failure := scan(&id, &parent, &unused, &step)

		return step, failure
	})

	return strings.Join(steps, "\n"), err
}

// Format is the version of the format that this program writes.
func Format() int { return len(migrations()) }
