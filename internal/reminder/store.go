package reminder

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/feedlink"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// Store persists reminders through internal/db/queries/reminders.sql. Every
// method is scoped to one owner.
type Store struct {
	Pool *pgxpool.Pool
}

func timestamptz(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

// view is how an owner sees their reminders at a moment: times in their
// zone, and anything still to be sent paused while they have no
// notification target.
type view struct {
	loc      *time.Location
	noTarget bool
	now      time.Time
}

// at is v as of an earlier moment, such as when an offline write was made.
func (v view) at(t time.Time) view {
	v.now = t
	return v
}

// scheduleRow is a schedule as stored: a one-off's starts_at, or a
// recurring rule with its next occurrence worked out in the owner's zone.
type scheduleRow struct {
	startsAt   pgtype.Timestamptz
	rrule      pgtype.Text
	localStart pgtype.Timestamp
	next       pgtype.Timestamptz
	nextTZ     pgtype.Text
}

// rowOf stores s for an owner seeing it as v.
func rowOf(s Schedule, v view) scheduleRow {
	if s.Kind == KindOnce {
		return scheduleRow{startsAt: timestamptz(*s.At), next: timestamptz(*s.At)}
	}
	r := ruleOf(s, v.now.In(v.loc).Format(dateLayout))
	return scheduleRow{
		rrule:      pgtype.Text{String: r.rrule(), Valid: true},
		localStart: pgtype.Timestamp{Time: r.start, Valid: true},
		next:       timestamptz(r.next(v.now, v.loc)),
		nextTZ:     pgtype.Text{String: v.loc.String(), Valid: true},
	}
}

// lateWindow is how long after its time a reminder made offline may still
// be sent once, late, when it syncs (ADR-0007).
const lateWindow = 24 * time.Hour

// rowOfNew stores s for a reminder made at made, arriving when v sees it.
// A time that passed before it arrived, less than lateWindow ago, is kept
// as its next so it is sent once, late (sendLate marks a recurring one
// for the dispatcher); one that passed longer ago is not sent.
func rowOfNew(s Schedule, v view, made time.Time) (row scheduleRow, sendLate bool) {
	cutoff := v.now.Add(-lateWindow)
	if s.Kind == KindOnce {
		row = rowOf(s, v)
		if !s.At.After(cutoff) {
			row.next = pgtype.Timestamptz{}
		}
		return row, false
	}
	r := ruleOf(s, made.In(v.loc).Format(dateLayout))
	row = scheduleRow{
		rrule:      pgtype.Text{String: r.rrule(), Valid: true},
		localStart: pgtype.Timestamp{Time: r.start, Valid: true},
		nextTZ:     pgtype.Text{String: v.loc.String(), Valid: true},
	}
	next := r.next(made, v.loc)
	switch {
	case !next.Before(v.now):
	case next.After(cutoff):
		sendLate = true
	default:
		next = r.next(v.now, v.loc)
	}
	row.next = timestamptz(next)
	return row, sendLate
}

// rowOfEdit stores s as an edit made at made sets it, arriving when v
// sees it: a recurring rule starts on the day it was made, and a one-off
// whose time passed while the edit waited to sync is sent late, once, within
// lateWindow, like a new one (coregateway#277). It is kept but not sent when
// the time was past as the edit was made, or when that moment has been
// claimed or sent (sent, the last one that was): the Outbox may bring the
// same edit twice.
func rowOfEdit(s Schedule, v view, made time.Time, sent pgtype.Timestamptz) scheduleRow {
	if s.Kind == KindOnce {
		row := rowOf(s, v)
		passed := !s.At.After(v.now)
		waited := made.Before(*s.At) && s.At.After(v.now.Add(-lateWindow))
		if passed && (!waited || (sent.Valid && !sent.Time.Before(*s.At))) {
			row.next = pgtype.Timestamptz{}
		}
		return row
	}
	r := ruleOf(s, made.In(v.loc).Format(dateLayout))
	return scheduleRow{
		rrule:      pgtype.Text{String: r.rrule(), Valid: true},
		localStart: pgtype.Timestamp{Time: r.start, Valid: true},
		next:       timestamptz(r.next(v.now, v.loc)),
		nextTZ:     pgtype.Text{String: v.loc.String(), Valid: true},
	}
}

// fromRow renders a row as v shows it. A recurring reminder's next
// occurrence is worked out afresh if the stored one is behind v's moment
// (unless it is still to be sent late) or in a zone the owner has left.
func fromRow(r dbgen.GetReminderRow, v view) (Reminder, error) {
	loc := v.loc
	out := Reminder{
		ID:        r.ID,
		Message:   r.Message,
		CreatedAt: r.CreatedAt.Time.In(loc),
		UpdatedAt: r.UpdatedAt.Time.In(loc),
	}
	var next *time.Time
	if r.NextFireAt.Valid {
		n := r.NextFireAt.Time
		next = &n
	}
	if r.Rrule.Valid {
		rl, err := parseRule(r.Rrule.String, r.LocalStart.Time)
		if err != nil {
			return Reminder{}, err
		}
		out.Schedule = rl.schedule()
		if next == nil || (next.Before(v.now) && !r.SendLate) || r.NextTz.String != loc.String() {
			n := rl.next(v.now, loc)
			next = &n
		}
	} else {
		at := r.StartsAt.Time.In(loc)
		out.Schedule = Schedule{Kind: KindOnce, At: &at}
	}
	if r.CardID.Valid {
		out.Card = &CardRef{ID: r.CardID.Bytes, BoardID: r.CardBoardID.Bytes, Title: r.CardTitle.String}
	}
	if next != nil {
		n := next.In(loc)
		out.NextFireAt = &n
		reason := ""
		switch {
		case v.noTarget:
			reason = PausedNoTarget
		case r.CardArchived:
			reason = PausedCardArchived
		case r.CardCompleted:
			reason = PausedCardCompleted
		}
		if reason != "" {
			out.Paused = &reason
		}
	}
	if r.LastDeliveryAt.Valid {
		d := Delivery{At: r.LastDeliveryAt.Time.In(loc), Late: r.LastDeliveryLate}
		if r.LastDeliveryError.Valid {
			d.Error = &r.LastDeliveryError.String
		}
		out.LastDelivery = &d
	}
	return out, nil
}

func nullUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}

// card is one of the owner's cards as reminders need it.
type card struct {
	ref CardRef
	due *time.Time // its due as an instant; nil without one
	// dueDay is set for a due that is a calendar day, not an instant.
	dueDay *time.Time
}

// ownedCard looks up one of the owner's cards: any other, which may have
// been deleted while a write waited to be sent, is ErrCardNotFound.
func (s *Store) ownedCard(ctx context.Context, owner, id uuid.UUID) (card, error) {
	row, err := dbgen.New(s.Pool).GetOwnedCard(ctx, dbgen.GetOwnedCardParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return card{}, ErrCardNotFound
	}
	if err != nil {
		return card{}, err
	}
	c := card{ref: CardRef{ID: row.ID, BoardID: row.BoardID, Title: row.Title}}
	if row.DueAt.Valid {
		c.due = &row.DueAt.Time
	}
	if row.DueDate.Valid {
		c.dueDay = &row.DueDate.Time
	}
	return c, nil
}

// New is a reminder about to be created: its id, and when the device made
// it, already capped at now. IDGiven says the web picked the id (ADR-0007).
type New struct {
	ID      uuid.UUID
	IDGiven bool
	Made    time.Time
}

// errIDTaken tells Create its insert found the id taken.
var errIDTaken = errors.New("id taken")

// Create adds a reminder, attached to cardID if set, unless the owner
// already has limit of them. With link, the reminder gets its note in the
// Feed in the same transaction. A schedule whose time passed between
// n.Made and v's moment is sent once, late, if that was within lateWindow
// (rowOfNew). An id the owner already holds is a resend: nothing is
// created (created false); one another owner holds is offline.ErrIDTaken.
func (s *Store) Create(ctx context.Context, owner uuid.UUID, n New, message string, sched Schedule, cardID *uuid.UUID, link *feedlink.Target, v view, limit int) (created bool, err error) {
	row, sendLate := rowOfNew(sched, v, n.Made)
	times := offline.EditTimes{}
	times.Set(n.Made, fieldMessage, fieldSchedule, fieldCard)
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := q.LockOwnerReminders(ctx, owner); err != nil {
			return err
		}
		if n.IDGiven {
			// A resend counts once toward the cap.
			if _, err := q.GetReminder(ctx, dbgen.GetReminderParams{ID: n.ID, OwnerID: owner}); err == nil {
				return errIDTaken
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		count, err := q.CountOwnerReminders(ctx, owner)
		if err != nil {
			return err
		}
		if count >= int64(limit) {
			return ErrCapReached
		}
		k, err := q.CreateReminder(ctx, dbgen.CreateReminderParams{
			ID: n.ID, OwnerID: owner, Message: message, StartsAt: row.startsAt, Rrule: row.rrule,
			LocalStart: row.localStart, NextFireAt: row.next, NextTz: row.nextTZ, CardID: nullUUID(cardID),
			FieldEditedAt: times.JSON(), SendLate: sendLate,
		})
		switch {
		case err != nil:
			return fmt.Errorf("insert reminder: %w", err)
		case k == 0:
			return errIDTaken
		}
		if link == nil {
			return nil
		}
		err = feedlink.Link(ctx, q, owner, *link, feedlink.Record{Kind: feedlink.KindReminder, ID: n.ID})
		if errors.Is(err, feedlink.ErrNotLinkable) {
			return errInvalid(err.Error())
		}
		return err
	})
	if errors.Is(err, errIDTaken) {
		// The owner's own resend, or another owner's id.
		_, err = dbgen.New(s.Pool).GetReminder(ctx, dbgen.GetReminderParams{ID: n.ID, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			err = offline.ErrIDTaken
		}
		return false, err
	}
	return err == nil, err
}

// Existing reports whether the owner holds a reminder under id.
func (s *Store) Existing(ctx context.Context, owner, id uuid.UUID) (bool, error) {
	_, err := dbgen.New(s.Pool).GetReminder(ctx, dbgen.GetReminderParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// Get returns one of the owner's reminders as v shows it.
func (s *Store) Get(ctx context.Context, owner, id uuid.UUID, v view) (Reminder, error) {
	row, err := dbgen.New(s.Pool).GetReminder(ctx, dbgen.GetReminderParams{ID: id, OwnerID: owner})
	if errors.Is(err, pgx.ErrNoRows) {
		return Reminder{}, ErrNotFound
	}
	if err != nil {
		return Reminder{}, err
	}
	return fromRow(row, v)
}

// List returns the owner's reminders (only those on cardID, if set) as v
// shows them: soonest first, then those with nothing left to send.
func (s *Store) List(ctx context.Context, owner uuid.UUID, cardID *uuid.UUID, v view) ([]Reminder, error) {
	rows, err := dbgen.New(s.Pool).ListOwnerReminders(ctx, dbgen.ListOwnerRemindersParams{OwnerID: owner, CardID: nullUUID(cardID)})
	if err != nil {
		return nil, err
	}
	out := make([]Reminder, len(rows))
	for i, r := range rows {
		if out[i], err = fromRow(dbgen.GetReminderRow(r), v); err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(out, func(a, b Reminder) int {
		switch {
		case a.NextFireAt == nil && b.NextFireAt == nil:
			return 0
		case a.NextFireAt == nil:
			return 1
		case b.NextFireAt == nil:
			return -1
		}
		return a.NextFireAt.Compare(*b.NextFireAt)
	})
	return out, nil
}

// Reminder fields that keep an edit time.
const (
	fieldMessage  = "message"
	fieldSchedule = "schedule"
	fieldCard     = "card"
)

// Edit is a partial change: nil fields are left as they are. A new
// schedule replaces the old one and re-arms the reminder.
type Edit struct {
	Message  *string
	Schedule *Schedule
	// SetCard attaches the reminder to Card, or detaches it if Card is nil.
	SetCard bool
	Card    *uuid.UUID
	// ScheduleFromCard says Schedule is the due of the card the edit
	// moves the reminder to, so the two change together or not at all.
	ScheduleFromCard bool
	// EditedAt is when the device made the edit, capped at now: each field
	// changes only when it is no older than that field's last edit.
	EditedAt time.Time
}

// Edit applies e to one of the owner's reminders, seen as v, field by
// field (ADR-0007).
func (s *Store) Edit(ctx context.Context, owner, id uuid.UUID, e Edit, v view) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		old, err := q.LockReminderEdits(ctx, dbgen.LockReminderEditsParams{ID: id, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		times, err := offline.ParseEditTimes(old.FieldEditedAt)
		if err != nil {
			return err
		}
		p := dbgen.UpdateReminderParams{ID: id, OwnerID: owner}
		if e.Message != nil && times.Apply(fieldMessage, e.EditedAt) {
			p.Message = pgtype.Text{String: *e.Message, Valid: true}
		}
		if e.ScheduleFromCard && e.Schedule != nil && e.SetCard &&
			(!times.Wins(fieldSchedule, e.EditedAt) || !times.Wins(fieldCard, e.EditedAt)) {
			e.Schedule, e.SetCard = nil, false
		}
		if e.Schedule != nil && times.Apply(fieldSchedule, e.EditedAt) {
			row := rowOfEdit(*e.Schedule, v, e.EditedAt, old.LastSentAt)
			p.SetSchedule = true
			p.StartsAt, p.Rrule, p.LocalStart, p.NextFireAt, p.NextTz = row.startsAt, row.rrule, row.localStart, row.next, row.nextTZ
		}
		if e.SetCard && times.Apply(fieldCard, e.EditedAt) {
			p.SetCard, p.CardID = true, nullUUID(e.Card)
		}
		p.FieldEditedAt = times.JSON()
		return found(q.UpdateReminder(ctx, p))
	})
}

// Delete removes one of the owner's reminders for good.
func (s *Store) Delete(ctx context.Context, owner, id uuid.UUID) error {
	return found(dbgen.New(s.Pool).DeleteReminder(ctx, dbgen.DeleteReminderParams{ID: id, OwnerID: owner}))
}

// found turns a write that touched no row into ErrNotFound.
func found(rows int64, err error) error {
	if err == nil && rows == 0 {
		return ErrNotFound
	}
	return err
}
