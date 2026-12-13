package calfeed

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// ErrNotFound is returned for a feed that is not the owner's.
var ErrNotFound = errors.New("calendar not found")

// ErrTooMany is returned when an owner already has MaxFeeds feeds.
var ErrTooMany = errors.New("you have the most calendars one account may keep (50)")

// MaxFeeds is how many calendar feeds one owner may keep.
const MaxFeeds = 50

// SyncEvery is how often a feed is fetched, and how soon a failed fetch
// is tried again.
const SyncEvery = 15 * time.Minute

// Feed is a calendar feed as its owner sees it. Its address is never sent
// back; AddressHint names it without the secret.
type Feed struct {
	ID          uuid.UUID  `json:"id"`
	Name        string     `json:"name"`
	Color       *string    `json:"color"`
	Shown       bool       `json:"shown"`
	AddressHint string     `json:"address_hint"`
	LastSynced  *time.Time `json:"last_synced_at"`
	LastError   *string    `json:"last_error"`
	// Events is how many occurrences the last good fetch kept.
	Events int `json:"events"`
}

// Event is one occurrence from a shown feed. Start and End are RFC 3339
// in the owner's timezone for a timed event, and dates (End exclusive)
// for an all-day one.
type Event struct {
	FeedID      uuid.UUID `json:"feed_id"`
	UID         string    `json:"uid"`
	Title       string    `json:"title"`
	Location    string    `json:"location"`
	Description string    `json:"description"`
	// Link is the link to join it online, empty without one (coreban#63).
	Link   string `json:"link"`
	AllDay bool   `json:"all_day"`
	Start  string `json:"start"`
	End    string `json:"end"`
}

// Edit is a partial change to a feed; a nil field stays as it is.
type Edit struct {
	Name     *string
	SetColor bool
	Color    *string
	Shown    *bool
	// Address, when set, replaces the address: its events go until the
	// new one is fetched.
	Address *string
}

// Store keeps calendar feeds and fetches them.
type Store struct {
	Pool    *pgxpool.Pool
	Fetcher *Fetcher
	Now     func() time.Time
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// List returns the owner's feeds by name.
func (s *Store) List(ctx context.Context, owner uuid.UUID) ([]Feed, error) {
	rows, err := dbgen.New(s.Pool).ListCalendarFeeds(ctx, owner)
	if err != nil {
		return nil, err
	}
	out := make([]Feed, len(rows))
	for i, r := range rows {
		out[i] = feed(dbgen.GetCalendarFeedRow(r))
	}
	return out, nil
}

// Get returns one of the owner's feeds.
func (s *Store) Get(ctx context.Context, owner, id uuid.UUID) (Feed, error) {
	row, err := dbgen.New(s.Pool).GetCalendarFeed(ctx, dbgen.GetCalendarFeedParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return Feed{}, ErrNotFound
	}
	if err != nil {
		return Feed{}, err
	}
	return feed(row), nil
}

// errIDTaken tells Create its insert found the id taken.
var errIDTaken = errors.New("id taken")

// Create adds a feed for the owner under id, not yet fetched. An id the
// owner already holds is a resend (ADR-0007): nothing is created (created
// false), so a retried request never adds a second feed. One another owner
// holds is offline.ErrIDTaken.
func (s *Store) Create(ctx context.Context, owner, id uuid.UUID, name string, color *string, address string) (created bool, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		// Serialise an owner's creates so the cap holds.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1::text, 59))", owner.String()); err != nil {
			return err
		}
		// A resend counts once toward the cap.
		if _, err := q.GetCalendarFeed(ctx, dbgen.GetCalendarFeedParams{ID: id, OwnerID: owner}); err == nil {
			return errIDTaken
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		n, err := q.CountCalendarFeeds(ctx, owner)
		if err != nil {
			return err
		}
		if n >= MaxFeeds {
			return ErrTooMany
		}
		k, err := q.CreateCalendarFeed(ctx, dbgen.CreateCalendarFeedParams{ID: id, OwnerID: owner, Name: name, Color: text(color), Address: address})
		if err == nil && k == 0 {
			return errIDTaken
		}
		return err
	})
	if errors.Is(err, errIDTaken) {
		// The owner's own resend, or another owner's id.
		_, err = dbgen.New(s.Pool).GetCalendarFeed(ctx, dbgen.GetCalendarFeedParams{ID: id, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			err = offline.ErrIDTaken
		}
		return false, err
	}
	return err == nil, err
}

// Edit changes one of the owner's feeds and reports whether its address
// changed (and so wants fetching).
func (s *Store) Edit(ctx context.Context, owner, id uuid.UUID, e Edit) (addressChanged bool, err error) {
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		cur, err := q.GetCalendarFeed(ctx, dbgen.GetCalendarFeedParams{ID: id, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		p := dbgen.UpdateCalendarFeedParams{ID: id, OwnerID: owner, Name: cur.Name, Color: cur.Color, Shown: cur.Shown}
		if e.Name != nil {
			p.Name = *e.Name
		}
		if e.SetColor {
			p.Color = text(e.Color)
		}
		if e.Shown != nil {
			p.Shown = *e.Shown
		}
		if _, err := q.UpdateCalendarFeed(ctx, p); err != nil {
			return err
		}
		if e.Address != nil && *e.Address != cur.Address {
			addressChanged = true
			if _, err := q.ReplaceCalendarAddress(ctx, dbgen.ReplaceCalendarAddressParams{ID: id, OwnerID: owner, Address: *e.Address}); err != nil {
				return err
			}
			return q.ClearCalendarEvents(ctx, id)
		}
		return nil
	})
	return addressChanged, err
}

// Address is one of the owner's feeds' secret address.
func (s *Store) Address(ctx context.Context, owner, id uuid.UUID) (string, error) {
	address, err := dbgen.New(s.Pool).GetCalendarAddress(ctx, dbgen.GetCalendarAddressParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return address, err
}

// Delete removes one of the owner's feeds and its events.
func (s *Store) Delete(ctx context.Context, owner, id uuid.UUID) error {
	n, err := dbgen.New(s.Pool).DeleteCalendarFeed(ctx, dbgen.DeleteCalendarFeedParams{ID: id, OwnerID: owner})
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// SyncOwned fetches one of the owner's feeds now. adoptName renames it
// to the calendar's own name, when it has one (a feed added unnamed).
func (s *Store) SyncOwned(ctx context.Context, owner, id uuid.UUID, adoptName bool) error {
	row, err := dbgen.New(s.Pool).GetCalendarFeed(ctx, dbgen.GetCalendarFeedParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return s.sync(ctx, id, row.Address, adoptName)
}

// sync fetches the feed at address and records the result: its events in
// full on success, or the error (keeping the last good events). A feed
// deleted or given a new address meanwhile is left alone. Only a database
// failure is returned; a failed fetch is the feed's state.
func (s *Store) sync(ctx context.Context, id uuid.UUID, address string, adoptName bool) error {
	now := s.now()
	from, to := Window(now)
	parsed, fetchErr := s.Fetcher.Fetch(ctx, address, from, to)
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if _, err := q.LockCalendarFeedAddress(ctx, dbgen.LockCalendarFeedAddressParams{ID: id, Address: address}); errors.Is(err, pgx.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		at := pgtype.Timestamptz{Time: now, Valid: true}
		every := pgtype.Interval{Microseconds: SyncEvery.Microseconds(), Valid: true}
		if fetchErr != nil {
			slog.Info("calendars: fetch failed", "feed", id, "error", fetchErr)
			return q.RecordCalendarError(ctx, dbgen.RecordCalendarErrorParams{ID: id, Error: fetchErr.Error(), At: at, Every: every})
		}
		if err := q.ClearCalendarEvents(ctx, id); err != nil {
			return err
		}
		rows := make([]dbgen.InsertCalendarEventsParams, len(parsed.Occurrences))
		for i, o := range parsed.Occurrences {
			r := dbgen.InsertCalendarEventsParams{FeedID: id, Uid: o.UID, Title: o.Title, Location: o.Location,
				Description: o.Description, Link: o.Link, AllDay: o.AllDay}
			if o.AllDay {
				r.StartDate = pgtype.Date{Time: o.Start, Valid: true}
				r.EndDate = pgtype.Date{Time: o.End, Valid: true}
			} else {
				r.StartsAt = pgtype.Timestamptz{Time: o.Start, Valid: true}
				r.EndsAt = pgtype.Timestamptz{Time: o.End, Valid: true}
			}
			rows[i] = r
		}
		if len(rows) > 0 {
			if _, err := q.InsertCalendarEvents(ctx, rows); err != nil {
				return err
			}
		}
		if adoptName && parsed.Name != "" {
			if err := q.RenameCalendarFeed(ctx, dbgen.RenameCalendarFeedParams{ID: id, Name: parsed.Name}); err != nil {
				return err
			}
		}
		return q.RecordCalendarSync(ctx, dbgen.RecordCalendarSyncParams{ID: id, At: at, Every: every})
	})
}

// Events returns the owner's shown feeds' events that fall on the days
// from to to (inclusive) in zone.
func (s *Store) Events(ctx context.Context, owner uuid.UUID, from, to time.Time, zone *time.Location) ([]Event, error) {
	fromAt := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, zone)
	toAt := time.Date(to.Year(), to.Month(), to.Day()+1, 0, 0, 0, 0, zone)
	rows, err := dbgen.New(s.Pool).ListCalendarEvents(ctx, dbgen.ListCalendarEventsParams{
		OwnerID:  owner,
		FromAt:   pgtype.Timestamptz{Time: fromAt, Valid: true},
		ToAt:     pgtype.Timestamptz{Time: toAt, Valid: true},
		FromDate: pgtype.Date{Time: time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC), Valid: true},
		ToDate:   pgtype.Date{Time: time.Date(to.Year(), to.Month(), to.Day()+1, 0, 0, 0, 0, time.UTC), Valid: true},
	})
	if err != nil {
		return nil, err
	}
	out := make([]Event, len(rows))
	for i, r := range rows {
		e := Event{FeedID: r.FeedID, UID: r.Uid, Title: r.Title, Location: r.Location, Description: r.Description, Link: r.Link, AllDay: r.AllDay}
		if r.AllDay {
			e.Start, e.End = r.StartDate.Time.Format(time.DateOnly), r.EndDate.Time.Format(time.DateOnly)
		} else {
			e.Start, e.End = r.StartsAt.Time.In(zone).Format(time.RFC3339), r.EndsAt.Time.In(zone).Format(time.RFC3339)
		}
		out[i] = e
	}
	return out, nil
}

func feed(r dbgen.GetCalendarFeedRow) Feed {
	f := Feed{ID: r.ID, Name: r.Name, Shown: r.Shown, AddressHint: Hint(r.Address), Events: int(r.Events)}
	if r.Color.Valid {
		f.Color = &r.Color.String
	}
	if r.LastSyncedAt.Valid {
		f.LastSynced = &r.LastSyncedAt.Time
	}
	if r.LastError.Valid {
		f.LastError = &r.LastError.String
	}
	return f
}

func text(s *string) pgtype.Text {
	if s == nil {
		return pgtype.Text{}
	}
	return pgtype.Text{String: *s, Valid: true}
}
