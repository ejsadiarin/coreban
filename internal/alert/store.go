package alert

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// undefinedTable is Postgres's SQLSTATE for a table that doesn't exist.
const undefinedTable = "42P01"

// Store persists alert settings through internal/db/queries/alerts.sql.
type Store struct {
	Pool *pgxpool.Pool
}

// Get returns the owner's settings, or the defaults if they have saved
// none. A database the alert_settings migration hasn't reached yet gives the
// defaults too, so reminders never wait for it.
func (s *Store) Get(ctx context.Context, owner uuid.UUID) (Settings, error) {
	row, err := dbgen.New(s.Pool).GetAlertSettings(ctx, owner)
	var pgErr *pgconn.PgError
	if errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && pgErr.Code == undefinedTable) {
		return Default(), nil
	}
	if err != nil {
		return Settings{}, err
	}
	out := Settings{
		Reminders: Level(row.RemindersLevel),
		Quiet:     Quiet{On: row.Quiet, Start: Clock(row.QuietStart), End: Clock(row.QuietEnd)},
	}
	if row.CoreUrl.Valid {
		out.CoreURL = &row.CoreUrl.String
	}
	return out, nil
}

// Put replaces the owner's settings, which must already be checked. A nil
// CoreURL keeps the address stored before.
func (s *Store) Put(ctx context.Context, owner uuid.UUID, v Settings) error {
	var core pgtype.Text
	if v.CoreURL != nil {
		core = pgtype.Text{String: *v.CoreURL, Valid: true}
	}
	return dbgen.New(s.Pool).PutAlertSettings(ctx, dbgen.PutAlertSettingsParams{
		OwnerID: owner, RemindersLevel: string(v.Reminders),
		Quiet: v.Quiet.On, QuietStart: int16(v.Quiet.Start), QuietEnd: int16(v.Quiet.End),
		CoreUrl: core,
	})
}
