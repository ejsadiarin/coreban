package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/db"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// The harness connects as coreban_role, so this also shows that the runtime
// role may read goose's table.
func TestCheckVersion(t *testing.T) {
	checkVersionCases(t, testharness.Postgres(t))
}

// checkVersionCases runs in a transaction it rolls back, so the database other
// tests share keeps its version.
func checkVersionCases(t *testing.T, pool *pgxpool.Pool) {
	ctx := context.Background()
	cases := []struct {
		name, change string
		behind       bool
	}{
		{"up to date", `SELECT 1`, false},
		{"one migration behind", `DELETE FROM goose_db_version WHERE version_id = (SELECT max(version_id) FROM goose_db_version)`, true},
		{"rolled back, as older gooses note it", `INSERT INTO goose_db_version (version_id, is_applied) SELECT max(version_id), false FROM goose_db_version`, true},
		{"ahead, after going back to an older image", `INSERT INTO goose_db_version (version_id, is_applied) VALUES (999999, true)`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx) //nolint:errcheck
			if _, err := tx.Exec(ctx, tc.change); err != nil {
				t.Fatal(err)
			}
			err = db.CheckVersion(ctx, tx)
			if got := errors.Is(err, db.ErrBehind); got != tc.behind || (!tc.behind && err != nil) {
				t.Errorf("CheckVersion = %v, want behind = %v", err, tc.behind)
			}
		})
	}
}
