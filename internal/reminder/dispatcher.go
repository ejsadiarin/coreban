package reminder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/alert"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/message"
)

// Notification is one occurrence of a reminder on its way to the owner.
type Notification struct {
	// Owner is whose reminder it is, which picks their devices for Web Push.
	Owner uuid.UUID
	// Reminder is the reminder's id.
	Reminder uuid.UUID
	// Card, when the reminder is on a card, is that card and its board.
	Card *CardRef
	// DoneColumn is the first Done column of Card's board, which completes
	// the card (ADR-0001); uuid.Nil without a card.
	DoneColumn uuid.UUID
	// Topic is the owner's ntfy topic, empty when they have none.
	Topic   string
	Message string
	// At is the occurrence's moment, in the owner's timezone.
	At time.Time
	// Late says it is being sent well after At, such as after downtime.
	Late bool
	// Level is how hard it gets the owner's attention; empty means High.
	Level alert.Level
	// CoreURL is the web app's address, empty when coreban doesn't know it.
	CoreURL string
	// Kind is what it is about; empty means a reminder. A quest message has
	// its own Heading as the title, and no reminder or card.
	Kind    message.Kind
	Heading string
	// Test marks one the owner asked for to feel a level, from no reminder.
	Test bool
	// Alerted says an earlier target already took this notification, so
	// another that reaches the same phone shouldn't ring over it.
	Alerted bool
}

// Quests says n is about the owner's daily quests, not a reminder.
func (n Notification) Quests() bool { return n.Kind != "" && n.Kind != message.Reminder && !n.Money() }

// Money says n is about the owner's budget.
func (n Notification) Money() bool { return n.Kind == message.Money }

// Path is the web app's page a tap opens: the reminder's card, else the
// reminders; for a quest message, Home; for one
// about money, Money; for a test, the settings it was sent
// from.
func (n Notification) Path() string {
	switch {
	case n.Test:
		return "/dashboard/settings#reminders"
	case n.Quests():
		return "/dashboard"
	case n.Money():
		return "/dashboard/budget"
	case n.Card != nil:
		return "/dashboard/kanban/" + n.Card.BoardID.String() + "?card=" + n.Card.ID.String()
	}
	return "/dashboard/kanban/reminders"
}

// Title is the notification's title.
func (n Notification) Title() string {
	switch {
	case n.Test:
		return "Test alert"
	case n.Heading != "":
		return n.Heading
	case n.Late:
		return "Late reminder"
	}
	return "Reminder"
}

// Notifier delivers a notification, or says why it couldn't.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
}

// Source is something besides reminders the dispatcher times and sends: the
// daily quest messages (quest.Alerts).
type Source interface {
	// Next is when the next one comes, past if one is overdue, or zero for
	// none.
	Next(ctx context.Context, now time.Time) (time.Time, error)
	// Due claims, committed, every one whose time has come, and returns them
	// to send. It may return some along with an error about others.
	Due(ctx context.Context, now time.Time) ([]Notification, error)
}

// lateAfter is how far past its moment an occurrence may go out and still
// count as on time.
const lateAfter = time.Minute

// Run sleeps between dispatches: until the next occurrence's moment, a
// wake, or at most maxIdle (a backstop for changes it was not woken for) —
// never polling the database while there's nothing to send. After a failed
// dispatch or lookup it retries in retryAfter; it never spins faster than
// minWait.
const (
	maxIdle    = time.Hour
	retryAfter = 30 * time.Second
	minWait    = time.Second
)

// Dispatcher sends reminders through a Notifier as their moments come.
// Each occurrence is claimed (advanced past) in its own committed
// transaction before it is sent, so it goes out at most once even if the
// process dies mid-send or several dispatchers run (ADR-0002).
type Dispatcher struct {
	pool     *pgxpool.Pool
	alerts   *alert.Store
	notifier Notifier
	now      func() time.Time
	wake     chan struct{}
	// Source, when set, is timed and sent beside the reminders. Set it before
	// Run.
	Source Source
	// sourceFailed says the last look at Source failed, so it is tried again
	// in retryAfter; reminders keep their own times meanwhile.
	sourceFailed bool
}

// NewDispatcher returns a dispatcher reading the time from now.
func NewDispatcher(pool *pgxpool.Pool, n Notifier, now func() time.Time) *Dispatcher {
	return &Dispatcher{pool: pool, alerts: &alert.Store{Pool: pool}, notifier: n, now: now, wake: make(chan struct{}, 1)}
}

// Wake makes Run dispatch now rather than at its next planned moment.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run dispatches until ctx ends: once at start, which catches up anything
// missed while coreban was down, and then whenever a moment comes.
func (d *Dispatcher) Run(ctx context.Context) {
	for {
		wait := retryAfter
		switch err := d.Tick(ctx); {
		case err == nil:
			wait = d.untilNext(ctx)
		case errors.Is(err, ErrRetryLater):
			slog.Warn("reminders: no target can take them yet; retrying", "in", retryAfter, "error", err)
		case ctx.Err() == nil:
			slog.Error("reminders: dispatch failed", "error", err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-d.wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// untilNext is how long Run may sleep before the next occurrence's moment.
func (d *Dispatcher) untilNext(ctx context.Context) time.Duration {
	next, err := dbgen.New(d.pool).EarliestFireAt(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("reminders: find the next moment", "error", err)
		}
		return retryAfter
	}
	wait := maxIdle
	if next.Valid {
		wait = min(wait, next.Time.Sub(d.now()))
	}
	if d.Source != nil {
		at, err := d.Source.Next(ctx, d.now())
		switch {
		case err != nil || d.sourceFailed:
			wait = min(wait, retryAfter)
		case !at.IsZero():
			wait = min(wait, at.Sub(d.now()))
		}
	}
	return max(wait, minWait)
}

// Tick sends everything due: the reminders, then what Source has. Source
// never holds reminders up: its failures are logged and tried again later.
func (d *Dispatcher) Tick(ctx context.Context) error {
	err := d.sendReminders(ctx)
	if d.Source != nil {
		due, serr := d.Source.Due(ctx, d.now())
		d.sourceFailed = serr != nil
		if serr != nil && ctx.Err() == nil {
			slog.Error("quest messages: couldn't decide them all", "error", serr)
		}
		for _, n := range due {
			d.send(ctx, n)
		}
	}
	return err
}

// send delivers a message already kept, once: whatever comes of it, its
// owner finds it in Core.
func (d *Dispatcher) send(ctx context.Context, n Notification) {
	if n.Level == alert.Silent {
		return
	}
	switch err := d.notifier.Notify(context.WithoutCancel(ctx), n); {
	case err == nil:
		slog.Info("quest messages: sent", "owner", n.Owner, "kind", n.Kind)
	case !errors.Is(err, ErrNoTarget):
		slog.Warn("quest messages: send failed", "owner", n.Owner, "kind", n.Kind, "error", err)
	}
}

// sendReminders sends every occurrence whose moment has come by the dispatcher's
// now, one at a time. It stops at a send that ErrRetryLater says can't get
// through yet, having put that occurrence back, and returns that error.
func (d *Dispatcher) sendReminders(ctx context.Context) error {
	for {
		now := d.now()
		c, ok, err := d.claim(ctx, now)
		if err != nil || !ok {
			return err
		}
		if !c.send {
			continue
		}
		if err := d.deliver(ctx, c, now); err != nil {
			return err
		}
	}
}

// claimed is one occurrence this dispatcher alone now owns. send is false
// when claiming only moved a recurring reminder on (past missed
// occurrences, or into the owner's new timezone) with nothing to send.
type claimed struct {
	id      uuid.UUID
	owner   uuid.UUID
	card    *CardRef
	done    uuid.UUID
	message string
	topic   string
	at      time.Time
	once    bool
	send    bool
}

// claim takes the earliest reminder due for attention and advances it past
// the occurrence being sent, committing before anything is sent. A one-off
// has nothing after it. A recurring reminder skips occurrences missed by
// more than lateAfter and moves to the next one; that is the one sent if
// its moment has come.
func (d *Dispatcher) claim(ctx context.Context, now time.Time) (claimed, bool, error) {
	var c claimed
	found := false
	err := pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		row, err := q.ClaimOccurrence(ctx, timestamptz(now))
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("claim occurrence: %w", err)
		}
		loc, err := time.LoadLocation(row.Timezone)
		if err != nil {
			loc = time.UTC
		}
		c = claimed{id: row.ID, owner: row.OwnerID, message: row.Message, topic: row.NtfyTopic.String, at: row.NextFireAt.Time.In(loc)}
		if row.CardID.Valid && row.CardBoardID.Valid {
			c.card = &CardRef{ID: row.CardID.Bytes, BoardID: row.CardBoardID.Bytes}
			c.done = row.DoneColumnID // uuid.Nil if the board has none
		}
		found = true
		advance := dbgen.AdvanceReminderParams{ID: row.ID}
		// An occurrence of a reminder paused by its card (completed or
		// archived) is skipped like a missed one: advanced past, not sent.
		if !row.Rrule.Valid {
			c.once, c.send = true, !row.Paused
		} else {
			r, err := parseRule(row.Rrule.String, row.LocalStart.Time)
			if err != nil {
				return fmt.Errorf("reminder %s: %w", row.ID, err)
			}
			// From the stored occurrence, unless it was missed or worked out
			// in a zone the owner has left; never at or before the last
			// occurrence claimed or sent, so moving zones can't repeat it,
			// even while another dispatcher is still sending that one
			// (coreban#68: the claim commits before the send, the delivery
			// record only after).
			// A reminder made offline sends its stored time late, once
			// (send_late, ADR-0007).
			from := now.Add(-lateAfter)
			if row.NextTz.String == row.Timezone && (row.NextFireAt.Time.After(from) || row.SendLate) {
				from = row.NextFireAt.Time
			}
			for _, last := range []pgtype.Timestamptz{row.LastDeliveryAt, row.LastClaimedAt} {
				if last.Valid && !from.After(last.Time) {
					from = last.Time.Add(time.Second)
				}
			}
			c.at = r.next(from, loc)
			next := c.at
			if due := !c.at.After(now); due {
				next = r.next(c.at.Add(time.Second), loc)
				c.send = !row.Paused
				advance.ClaimedAt = timestamptz(c.at)
			}
			advance.NextFireAt = timestamptz(next)
			advance.NextTz = pgtype.Text{String: row.Timezone, Valid: true}
		}
		if err := q.AdvanceReminder(ctx, advance); err != nil {
			return fmt.Errorf("advance reminder: %w", err)
		}
		return nil
	})
	return c, found, err
}

// keep records a reminder going out in its owner's messages, once per
// occurrence however often the send is retried. A failure never stops it.
func (d *Dispatcher) keep(ctx context.Context, n Notification, now time.Time) {
	m := message.New{Owner: n.Owner, Kind: message.Reminder, Title: n.Message, ReminderID: n.Reminder, At: n.At, Created: now}
	if n.Late {
		m.Body = "It was set for " + n.At.Format("Mon 2 Jan 15:04") + "."
	}
	if n.Card != nil {
		m.CardID = n.Card.ID
	}
	if _, err := message.Add(ctx, d.pool, m); err != nil && !message.NoTable(err) {
		slog.Warn("reminders: can't keep the message", "reminder", n.Reminder, "error", err)
	}
}

// deliver sends a claimed occurrence and records how it went. A send that
// may get through later is put back (and its error returned); any other
// failure is recorded, not retried.
//
// The claim is already committed, so stopping half way would lose the
// occurrence: deliver ignores ctx ending (SIGTERM) and finishes. Every
// target's client has its own timeout, so it can't hold shutdown for long.
func (d *Dispatcher) deliver(ctx context.Context, c claimed, now time.Time) error {
	ctx = context.WithoutCancel(ctx)
	late := now.Sub(c.at) > lateAfter
	rec := dbgen.RecordDeliveryParams{ID: c.id, At: timestamptz(now), Late: late}
	// Read now, not when claimed: a level that can't be read must not lose an
	// occurrence already claimed, so it goes out at the default one.
	alerts, err := d.alerts.Get(ctx, c.owner)
	if err != nil {
		slog.Warn("reminders: can't read the alert settings; using the defaults", "owner", c.owner, "error", err)
		alerts = alert.Default()
	}
	n := Notification{
		Owner: c.owner, Reminder: c.id, Card: c.card, DoneColumn: c.done,
		Topic: c.topic, Message: c.message, At: c.at, Late: late,
		Level: alerts.LevelAt(alerts.Reminders, now.In(c.at.Location()), late),
	}
	if alerts.CoreURL != nil {
		n.CoreURL = *alerts.CoreURL
	}
	d.keep(ctx, n, now)
	err = nil
	if n.Level != alert.Silent {
		err = d.notifier.Notify(ctx, n)
	}
	if errors.Is(err, ErrRetryLater) {
		// A one-off was advanced to nothing (NULL); put it back unless the
		// owner has rescheduled it since. A recurring occurrence is let go,
		// like any other it misses.
		if c.once {
			if rerr := dbgen.New(d.pool).RestoreReminder(ctx, dbgen.RestoreReminderParams{
				ID: c.id, Occurrence: timestamptz(c.at),
			}); rerr != nil {
				return fmt.Errorf("put back %s: %w", c.id, rerr)
			}
		}
		return err
	}
	if err != nil {
		slog.Warn("reminders: send failed", "reminder", c.id, "error", err)
		rec.Error = pgtype.Text{String: err.Error(), Valid: true}
	} else {
		slog.Info("reminders: sent", "reminder", c.id, "late", late)
	}
	if err := dbgen.New(d.pool).RecordDelivery(ctx, rec); err != nil {
		return fmt.Errorf("record delivery of %s: %w", c.id, err)
	}
	return nil
}
