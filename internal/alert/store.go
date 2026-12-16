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
// none. A database whose migration for either table hasn't run yet gives the
// defaults too, so reminders never wait for it.
func (s *Store) Get(ctx context.Context, owner uuid.UUID) (Settings, error) {
	out := Default()
	q := dbgen.New(s.Pool)
	switch row, err := q.GetAlertSettings(ctx, owner); {
	case unsaved(err):
	case err != nil:
		return Settings{}, err
	default:
		out.Reminders = Level(row.RemindersLevel)
		out.Quiet = Quiet{On: row.Quiet, Start: Clock(row.QuietStart), End: Clock(row.QuietEnd)}
		if row.CoreUrl.Valid {
			out.CoreURL = &row.CoreUrl.String
		}
	}
	switch row, err := q.GetQuestAlerts(ctx, owner); {
	case unsaved(err):
	case err != nil:
		return Settings{}, err
	default:
		out.Quests = Quests{Level: Level(row.Level), Morning: Clock(row.Morning), Evening: Clock(row.Evening)}
	}
	return out, nil
}

// unsaved says err is only that the owner has saved nothing yet, or that the
// table isn't there yet.
func unsaved(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, pgx.ErrNoRows) || (errors.As(err, &pgErr) && pgErr.Code == undefinedTable)
}

// Put replaces the owner's settings, which must already be checked. A nil
// CoreURL keeps the address stored before.
func (s *Store) Put(ctx context.Context, owner uuid.UUID, v Settings) error {
	var core pgtype.Text
	if v.CoreURL != nil {
		core = pgtype.Text{String: *v.CoreURL, Valid: true}
	}
	was, err := s.Get(ctx, owner)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		// Left alone when unchanged, so the rest saves before its table exists.
		if v.Quests != was.Quests {
			if err := q.PutQuestAlerts(ctx, dbgen.PutQuestAlertsParams{OwnerID: owner, Level: string(v.Quests.Level),
				Morning: int16(v.Quests.Morning), Evening: int16(v.Quests.Evening)}); err != nil {
				return err
			}
		}
		return q.PutAlertSettings(ctx, dbgen.PutAlertSettingsParams{
			OwnerID: owner, RemindersLevel: string(v.Reminders),
			Quiet: v.Quiet.On, QuietStart: int16(v.Quiet.Start), QuietEnd: int16(v.Quiet.End),
			CoreUrl: core,
		})
	})
}
