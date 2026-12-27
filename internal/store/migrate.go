package store

import (
	"context"
	"database/sql"
	_ "embed" // the migrations
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"

	"modernc.org/sqlite"
	codes "modernc.org/sqlite/lib"
)

const (
	applicationID = 0x666f726d
	primaryCode   = 0xff
)

//go:embed migrations/1.sql
var first string

//go:embed migrations/2.sql
var second string

//go:embed migrations/3.sql
var third string

// migrations lists every step in order. The number of steps is the version of the format.
func migrations() []string {
	return []string{first, second, third}
}

func (s *Store) version(ctx context.Context) (int, error) {
	var version, application, tables int

	row := s.write.QueryRowContext(ctx, `SELECT user_version, application_id, (SELECT count(*) FROM sqlite_schema)
		FROM pragma_user_version, pragma_application_id`)
	if err := row.Scan(&version, &application, &tables); err != nil {
		if code(err) == codes.SQLITE_NOTADB {
			return 0, ErrForeign
		}

		return 0, wrap("version", err)
	}

	if application != applicationID && (tables > 0 || version > 0) {
		return 0, ErrForeign
	}

	return version, nil
}

func (s *Store) migrate(ctx context.Context, version int, steps []string) error {
	copied, err := s.copyBefore(ctx, version)
	if err != nil {
		return fmt.Errorf("nothing was changed, the copy before the migration failed: %w", err)
	}

	err = s.transaction(ctx, func(transaction *sql.Tx) error {
		for _, step := range steps[version:] {
			if _, failure := transaction.ExecContext(ctx, step); failure != nil {
				return wrap("migrate", failure)
			}
		}

		_, failure := transaction.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d; PRAGMA application_id = %d", len(steps), applicationID))

		return wrap("migrate", failure)
	})
	if err != nil && copied != "" {
		return fmt.Errorf("the data is unchanged, a copy is in %s: %w", copied, err)
	}

	if err == nil && copied != "" {
		// It holds what is deleted from the data later.
		return wrap("copy before the migration", os.Remove(copied))
	}

	return err
}

// copyBefore keeps the data as it was, in case that the migration goes wrong. Fresh data needs no copy.
func (s *Store) copyBefore(ctx context.Context, version int) (string, error) {
	if version == 0 {
		return "", nil
	}

	path := s.path("formbox-format-" + strconv.Itoa(version) + ".db")
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("remove: %w", err)
	}

	return path, s.copyTo(ctx, path)
}

func code(err error) int {
	if failure, ok := errors.AsType[*sqlite.Error](err); ok {
		return failure.Code() & primaryCode
	}

	return codes.SQLITE_OK
}

func isBusy(err error) bool {
	return code(err) == codes.SQLITE_BUSY || code(err) == codes.SQLITE_LOCKED
}

func isFull(err error) bool { return code(err) == codes.SQLITE_FULL }
