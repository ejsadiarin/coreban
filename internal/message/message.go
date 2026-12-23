// Package message keeps what Core told an owner (coregateway#212): their
// day's quests arriving, quests still open in the evening, a day's quests all
// cleared, and each reminder that fired. The web's bell, pop-up and Status
// page show these; notification targets are a separate matter.
package message

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// Kind is what a message is about.
type Kind string

const (
	QuestsMorning Kind = "quests_morning"
	QuestsEvening Kind = "quests_evening"
	QuestsCleared Kind = "quests_cleared"
	Reminder      Kind = "reminder"
	// Money is a nudge about the owner's budget (coregateway#242).
	Money Kind = "money"
)

// Keep is how long a message is kept.
const Keep = 90 * 24 * time.Hour

// New is a message about to be kept. A quest message has the Day it is about
// (midnight UTC); a reminder's has its ReminderID and the occurrence's At,
// and CardID if it is on a card.
type New struct {
	Owner      uuid.UUID
	Kind       Kind
	Title      string
	Body       string
	Day        time.Time
	ReminderID uuid.UUID
	At         time.Time
	CardID     uuid.UUID
	Created    time.Time
}

// Message is one as its owner sees it.
type Message struct {
	ID         uuid.UUID  `json:"id"`
	Kind       Kind       `json:"kind"`
	Title      string     `json:"title"`
	Body       string     `json:"body"`
	Day        *string    `json:"day"`
	ReminderID *uuid.UUID `json:"reminder_id"`
	// Card is the reminder's card where it is now; nil once it is gone.
	Card      *Card      `json:"card"`
	CreatedAt time.Time  `json:"created_at"`
	ReadAt    *time.Time `json:"read_at"`
}

// Card is enough to open a card and to complete it.
type Card struct {
	ID         uuid.UUID  `json:"id"`
	BoardID    uuid.UUID  `json:"board_id"`
	DoneColumn *uuid.UUID `json:"done_column_id"`
}

// Store persists messages through internal/db/queries/messages.sql.
type Store struct {
	Pool *pgxpool.Pool
}

// Add keeps m, unless it is already kept (added false), and drops the
// owner's old ones. db may be a transaction that m belongs to.
func Add(ctx context.Context, db dbgen.DBTX, m New) (added bool, err error) {
	q := dbgen.New(db)
	if err := q.DropOldMessages(ctx, dbgen.DropOldMessagesParams{OwnerID: m.Owner, CreatedAt: stamp(m.Created.Add(-Keep))}); err != nil {
		return false, err
	}
	_, err = q.AddMessage(ctx, dbgen.AddMessageParams{
		OwnerID: m.Owner, Kind: string(m.Kind), Title: m.Title, Body: m.Body, CreatedAt: stamp(m.Created),
		Day:        pgtype.Date{Time: m.Day, Valid: !m.Day.IsZero()},
		ReminderID: pgtype.UUID{Bytes: m.ReminderID, Valid: m.ReminderID != uuid.Nil},
		At:         pgtype.Timestamptz{Time: m.At, Valid: !m.At.IsZero()},
		CardID:     pgtype.UUID{Bytes: m.CardID, Valid: m.CardID != uuid.Nil},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// AddMoney keeps a nudge about the owner's money, unless one for the same
// occasion already is (added false).
func AddMoney(ctx context.Context, db dbgen.DBTX, owner uuid.UUID, subject, title, body string, now time.Time) (added bool, err error) {
	q := dbgen.New(db)
	if err := q.DropOldMessages(ctx, dbgen.DropOldMessagesParams{OwnerID: owner, CreatedAt: stamp(now.Add(-Keep))}); err != nil {
		return false, err
	}
	n, err := q.AddMoneyMessage(ctx, dbgen.AddMoneyMessageParams{OwnerID: owner, Title: title, Body: body, Subject: subject, CreatedAt: stamp(now)})
	return n > 0, err
}

// NoColumn says err is a column its migration hasn't made yet.
func NoColumn(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42703" // undefined_column
}

// NoTable says err is a table its migration hasn't made yet. Reminders and
// quests must work without messages until the owner runs it.
func NoTable(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42P01" // undefined_table
}

// List is the owner's newest messages, at most limit, and how many are
// unread among all they have.
func (s *Store) List(ctx context.Context, owner uuid.UUID, limit int, now time.Time, loc *time.Location) ([]Message, int, error) {
	q := dbgen.New(s.Pool)
	since := stamp(now.Add(-Keep))
	rows, err := q.ListMessages(ctx, dbgen.ListMessagesParams{OwnerID: owner, Since: since, Lim: int32(limit)})
	if err != nil {
		return nil, 0, err
	}
	unread, err := q.CountUnreadMessages(ctx, dbgen.CountUnreadMessagesParams{OwnerID: owner, Since: since})
	if err != nil {
		return nil, 0, err
	}
	out := make([]Message, len(rows))
	for i, r := range rows {
		m := Message{ID: r.ID, Kind: Kind(r.Kind), Title: r.Title, Body: r.Body, CreatedAt: r.CreatedAt.Time.In(loc)}
		if r.Day.Valid {
			day := r.Day.Time.Format(time.DateOnly)
			m.Day = &day
		}
		if r.ReminderID.Valid {
			id := uuid.UUID(r.ReminderID.Bytes)
			m.ReminderID = &id
		}
		if r.CardID.Valid && r.BoardID.Valid {
			m.Card = &Card{ID: r.CardID.Bytes, BoardID: r.BoardID.Bytes}
			if r.DoneColumnID != uuid.Nil {
				m.Card.DoneColumn = &r.DoneColumnID
			}
		}
		if r.ReadAt.Valid {
			at := r.ReadAt.Time.In(loc)
			m.ReadAt = &at
		}
		out[i] = m
	}
	return out, int(unread), nil
}

// Read marks the owner's messages among ids read, on every device.
func (s *Store) Read(ctx context.Context, owner uuid.UUID, ids []uuid.UUID, now time.Time) error {
	return dbgen.New(s.Pool).ReadMessages(ctx, dbgen.ReadMessagesParams{At: stamp(now), OwnerID: owner, Ids: ids})
}

func stamp(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }
