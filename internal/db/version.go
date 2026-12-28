package db

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ErrBehind means a migration this build needs has not run.
var ErrBehind = errors.New("the database is behind")

// RowQuerier is a pool, a connection or a transaction.
type RowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// CheckVersion returns ErrBehind unless the newest migration this build has is
// applied. Run it at start and exit on an error: a deploy whose migration was
// forgotten then stops at its first pod, and the old ones keep serving. A
// database that is ahead is fine, as after going back to an older image
// (coregateway#281). It reads goose's own table, which the runtime role may.
func CheckVersion(ctx context.Context, q RowQuerier) error {
	want, name, err := newestMigration()
	if err != nil {
		return err
	}
	var applied bool
	err = q.QueryRow(ctx,
		`SELECT is_applied FROM goose_db_version WHERE version_id = $1 ORDER BY id DESC LIMIT 1`, want).Scan(&applied)
	var pgErr *pgconn.PgError
	noTable := errors.As(err, &pgErr) && pgErr.Code == "42P01" // undefined_table: nothing ever ran
	if err != nil && !noTable && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the database's migration version: %w", err)
	}
	if !applied {
		return fmt.Errorf("%w: migration %s has not run; run make migrate-up, then start this again", ErrBehind, name)
	}
	return nil
}

// newestMigration is the highest version among the embedded migrations.
func newestMigration() (version int64, name string, err error) {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return 0, "", err
	}
	for _, f := range files {
		digits, _, _ := strings.Cut(path.Base(f), "_")
		v, err := strconv.ParseInt(digits, 10, 64)
		if err != nil {
			return 0, "", fmt.Errorf("migration %s has no version: %w", f, err)
		}
		if v > version {
			version, name = v, path.Base(f)
		}
	}
	if version == 0 {
		return 0, "", errors.New("no migrations are built in")
	}
	return version, name, nil
}
