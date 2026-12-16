package quest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/ejsadiarin/coreban/internal/alert"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/message"
	"github.com/ejsadiarin/coreban/internal/moment"
	"github.com/ejsadiarin/coreban/internal/reminder"
)

// Alerts times each owner's two quest messages (coregateway#212): in the
// morning, that the day's quests arrived; in the evening, what is still open.
// It is a reminder.Source, so the reminder dispatcher sleeps until the next
// one and sends it.
//
// Each date is decided once, in quest_alerts, whether or not there was
// anything to say. That claim commits with the message and before anything is
// sent, so however many dispatchers run it goes out at most once (ADR-0002),
// and a date that comes round again after a move west is not repeated.
type Alerts struct {
	Store *Store
}

// lateAfter is how far past its time a quest message still rings as set.
const lateAfter = time.Minute

// times is one owner's quest messages as the dispatcher times them.
type times struct {
	dbgen.ListQuestAlertsRow
	loc *time.Location
}

func (a *Alerts) owners(ctx context.Context) ([]times, error) {
	rows, err := dbgen.New(a.Store.Pool).ListQuestAlerts(ctx)
	if message.NoTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("list quest alerts: %w", err)
	}
	out := make([]times, len(rows))
	for i, r := range rows {
		loc, err := moment.LoadZone(r.Timezone)
		if err != nil {
			loc = time.UTC
		}
		out[i] = times{r, loc}
	}
	return out, nil
}

// at is the moment minute (after midnight) comes on day for the owner.
func (t times) at(day time.Time, minute int16) time.Time {
	return time.Date(day.Year(), day.Month(), day.Day(), int(minute)/60, int(minute)%60, 0, 0, t.loc)
}

// next is when the message at minute, last decided for last, next comes.
func (t times) next(today time.Time, minute int16, last pgtype.Date) time.Time {
	if last.Valid && !last.Time.Before(today) {
		today = last.Time.AddDate(0, 0, 1)
	}
	return t.at(today, minute)
}

// Next is when the next quest message is to be decided, past if one is
// overdue, and zero if no owner has any quest.
func (a *Alerts) Next(ctx context.Context, now time.Time) (time.Time, error) {
	owners, err := a.owners(ctx)
	if err != nil {
		return time.Time{}, err
	}
	var next time.Time
	for _, t := range owners {
		today := Date(now, t.loc)
		for _, at := range []time.Time{t.next(today, t.Morning, t.MorningDay), t.next(today, t.Evening, t.EveningDay)} {
			if next.IsZero() || at.Before(next) {
				next = at
			}
		}
	}
	return next, nil
}

// Due decides every quest message whose time has come, keeps those with
// something to say, and returns them to send. One owner's failure doesn't
// hold up the others'.
func (a *Alerts) Due(ctx context.Context, now time.Time) ([]reminder.Notification, error) {
	owners, err := a.owners(ctx)
	if err != nil {
		return nil, err
	}
	var out []reminder.Notification
	var errs []error
	for _, t := range owners {
		n, err := a.decide(ctx, t, now)
		if err != nil {
			errs = append(errs, fmt.Errorf("quest messages of %s: %w", t.OwnerID, err))
		} else if n != nil {
			out = append(out, *n)
		}
	}
	return out, errors.Join(errs...)
}

func (a *Alerts) decide(ctx context.Context, t times, now time.Time) (*reminder.Notification, error) {
	today := Date(now, t.loc)
	morning, evening := t.next(today, t.Morning, t.MorningDay), t.next(today, t.Evening, t.EveningDay)
	claim := dbgen.ClaimQuestAlertsParams{OwnerID: t.OwnerID}
	// The evening one, when it is due, stands for a missed morning one too.
	var kind message.Kind
	var at time.Time
	if !morning.After(now) {
		claim.MorningDay, kind, at = pgDate(today), message.QuestsMorning, morning
	}
	if !evening.After(now) {
		claim.EveningDay, kind, at = pgDate(today), message.QuestsEvening, evening
	}
	if kind == "" {
		return nil, nil
	}

	var m message.New
	// A time the owner has just moved into the past waits for tomorrow.
	if !t.TimesSetAt.Valid || t.TimesSetAt.Time.Before(at) {
		records, err := a.Store.records(ctx, t.OwnerID, today)
		if err != nil {
			return nil, err
		}
		m = compose(kind, records, today, at)
		m.Owner, m.Kind, m.Day, m.Created = t.OwnerID, kind, today, now
	}
	added := false
	err := pgx.BeginFunc(ctx, a.Store.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := q.EnsureQuestAlerts(ctx, t.OwnerID); err != nil {
			return err
		}
		n, err := q.ClaimQuestAlerts(ctx, claim)
		if err != nil || n == 0 || m.Title == "" {
			return err
		}
		added, err = message.Add(ctx, tx, m)
		return err
	})
	if err != nil || !added {
		return nil, err
	}

	// Already kept, so a setting that can't be read must not lose the send.
	settings, err := (&alert.Store{Pool: a.Store.Pool}).Get(ctx, t.OwnerID)
	if err != nil {
		settings = alert.Default()
	}
	n := &reminder.Notification{
		Owner: t.OwnerID, Kind: kind, Heading: m.Title, Message: m.Body, Topic: t.NtfyTopic.String, At: at.In(t.loc),
		Level: settings.LevelAt(settings.Quests.Level, now.In(t.loc), now.Sub(at) > lateAfter),
	}
	if settings.CoreURL != nil {
		n.CoreURL = *settings.CoreURL
	}
	return n, nil
}

// compose words a message about today's quests, with no title if there is
// nothing to say. Quests made after the message's time don't count: their
// owner has just been looking at them.
func compose(kind message.Kind, quests []record, today, at time.Time) message.New {
	var titles []string
	for _, q := range quests {
		d, ok := q.on(today)
		if !ok || q.made.After(at) || (kind == message.QuestsEvening && d.cleared()) {
			continue
		}
		titles = append(titles, q.title)
	}
	switch {
	case len(titles) == 0:
		return message.New{}
	case kind == message.QuestsMorning:
		return message.New{Title: "Your daily quests have arrived", Body: fmt.Sprintf("%d today: %s.", len(titles), names(titles))}
	case len(titles) == 1:
		return message.New{Title: "1 quest left today", Body: titles[0] + " is still open."}
	}
	return message.New{Title: fmt.Sprintf("%d quests left today", len(titles)), Body: names(titles) + " are still open."}
}

// names lists titles in words, at most four of them.
func names(titles []string) string {
	const most = 4
	if n := len(titles); n > most {
		return fmt.Sprintf("%s and %d more", strings.Join(titles[:most-1], ", "), n-most+1)
	} else if n > 1 {
		return strings.Join(titles[:n-1], ", ") + " and " + titles[n-1]
	}
	return titles[0]
}

// cleared keeps the message that every quest of today is cleared, if they
// are: once a date, and it stays if one is undone later. It is never pushed:
// the owner has just done it.
func (s *Store) cleared(ctx context.Context, owner uuid.UUID, today, now time.Time) error {
	records, err := s.records(ctx, owner, today)
	if err != nil {
		return err
	}
	total := 0
	for _, q := range records {
		d, ok := q.on(today)
		if ok && !d.cleared() {
			return nil
		}
		if ok {
			total++
		}
	}
	if total == 0 {
		return nil
	}
	body := fmt.Sprintf("All %d done. The rest of the day is yours.", total)
	if total == 1 {
		body = "The one you set is done. The rest of the day is yours."
	}
	_, err = message.Add(ctx, s.Pool, message.New{Owner: owner, Kind: message.QuestsCleared, Day: today,
		Title: "Daily quests cleared", Body: body, Created: now})
	if message.NoTable(err) {
		return nil
	}
	return err
}
