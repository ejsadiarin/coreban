// Package db owns coreban's schema: the goose migrations under migrations/,
// applied to the coreban schema of the shared database.
package db

import (
	"context"
	"database/sql"
	"embed"
	"io/fs"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"
)

// migrateLockID is the Postgres advisory lock `coreban-api migrate` holds
// while it applies migrations. It is coreban's own, so another service's
// goose run on the shared database neither waits for it nor takes it.
const migrateLockID int64 = 0x636f726562616e // "coreban"

//go:embed migrations/*.sql
var migrations embed.FS

// Bootstrap is the one-time role/schema setup (bootstrap.sql), run by the
// platform owner before the first migration and by the test harness.
//
//go:embed bootstrap.sql
var Bootstrap string

// Migrate applies every pending migration through conn. conn's search_path
// must already be the coreban schema (MIGRATION_URL's options form), so
// goose's version table and every object land there and nowhere else.
// `coreban-api migrate` and the test harness both run through here, so the
// image carries its own migrations and needs no goose CLI.
//
// Two runs at once (an init container on each of two pods, or a manual run
// during a deploy) would both apply the same version, so Migrate holds a
// session advisory lock while it works: the second run waits, then finds
// nothing pending. A session lock needs a direct connection, which
// MIGRATION_URL is; never point it at a transaction-mode pooler.
func Migrate(ctx context.Context, conn *sql.DB) error {
	dir, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockID(migrateLockID))
	if err != nil {
		return err
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, conn, dir, goose.WithSessionLocker(locker))
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}
