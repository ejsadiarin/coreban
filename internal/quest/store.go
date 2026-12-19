package quest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// Store persists quests through internal/db/queries/quests.sql. Every method
// is scoped to one owner; dates are midnight UTC (Date).
type Store struct {
	Pool *pgxpool.Pool
}

// Fields an edit applies by edit time (ADR-0007). The goal, its unit and its
// step change together, and with the parts (coregateway#223).
const (
	fieldTitle    = "title"
	fieldDetail   = "detail"
	fieldArea     = "area"
	fieldKind     = "kind"
	fieldDays     = "days"
	fieldGoal     = "goal"
	fieldPosition = "position"
	fieldArchived = "archived"
)

func pgDate(t time.Time) pgtype.Date { return pgtype.Date{Time: t, Valid: true} }

// New is a quest about to be created: its id, when the device made it, and
// that moment's date for the owner, the first day it counts.
type New struct {
	ID       uuid.UUID
	Made     time.Time
	Day      time.Time
	Position *float64
	Fields
}

// Create adds a quest, last in the list unless it has a position. An id the
// owner already holds is a resend and changes nothing (created false); one
// another owner holds is offline.ErrIDTaken.
func (s *Store) Create(ctx context.Context, owner uuid.UUID, n New) (created bool, err error) {
	times := offline.EditTimes{}
	times.Set(n.Made, fieldTitle, fieldDetail, fieldArea, fieldKind, fieldDays, fieldGoal, fieldPosition)
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := q.LockOwnerQuests(ctx, owner); err != nil {
			return err
		}
		if _, err := q.GetQuest(ctx, dbgen.GetQuestParams{ID: n.ID, OwnerID: owner}); err == nil {
			return nil
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		count, err := q.CountOwnerQuests(ctx, owner)
		if err != nil {
			return err
		}
		if count >= Cap {
			return ErrCapReached
		}
		position := 0.0
		if n.Position != nil {
			position = *n.Position
		} else if position, err = q.LastQuestPosition(ctx, owner); err != nil {
			return err
		} else {
			position++
		}
		rows, err := q.CreateQuest(ctx, dbgen.CreateQuestParams{
			ID: n.ID, OwnerID: owner, Title: n.Title, Detail: n.Detail, Area: n.Area, Kind: n.Kind,
			Days: int16(n.Days), Goal: n.Goal, Unit: n.Unit, Step: n.Step, Position: position,
			StartsOn: pgDate(n.Day), SettledThrough: pgDate(n.Day.AddDate(0, 0, -1)), FieldEditedAt: times.JSON(),
			Parts: PartsJSON(n.Parts),
		})
		if err != nil {
			return fmt.Errorf("insert quest: %w", err)
		}
		if rows == 0 {
			return offline.ErrIDTaken
		}
		created = true
		return nil
	})
	return created, err
}

// Edit is a change to a quest: nil fields stay as they are. At is when the
// device made it, and Day that moment's date for the owner.
type Edit struct {
	At, Day             time.Time
	Title, Detail, Area *string
	Kind, Unit          *string
	Days                *Weekdays
	Goal, Step          *int32
	// Parts, when set, replaces the parts; an empty list takes them away.
	Parts    *[]Part
	Position *float64
	Archived *bool
}

// Edit applies e's fields that are newer than the last change to each. A
// change to the days, the goal or archived counts from the day it was made:
// the days before it are first written down as they stood.
func (s *Store) Edit(ctx context.Context, owner, id uuid.UUID, e Edit) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		old, err := q.LockQuest(ctx, dbgen.LockQuestParams{ID: id, OwnerID: owner})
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
		next := fieldsOf(old)
		take := func(field string, to, from *string) {
			if from != nil && times.Apply(field, e.At) {
				*to = *from
			}
		}
		take(fieldTitle, &next.Title, e.Title)
		take(fieldDetail, &next.Detail, e.Detail)
		take(fieldArea, &next.Area, e.Area)
		take(fieldKind, &next.Kind, e.Kind)
		if e.Days != nil && times.Apply(fieldDays, e.At) {
			next.Days = *e.Days
		}
		if (e.Goal != nil || e.Unit != nil || e.Step != nil || e.Parts != nil) && times.Apply(fieldGoal, e.At) {
			if e.Parts != nil {
				next.Parts = *e.Parts
			}
			if e.Goal != nil {
				next.Goal = *e.Goal
			}
			if e.Unit != nil {
				next.Unit = *e.Unit
			}
			if e.Step != nil {
				next.Step = *e.Step
			}
		}
		if next, err = next.Normalize(); err != nil {
			return err
		}
		position := old.Position
		if e.Position != nil && times.Apply(fieldPosition, e.At) {
			position = *e.Position
		}
		archived := old.ArchivedAt
		if e.Archived != nil && *e.Archived != archived.Valid && times.Apply(fieldArchived, e.At) {
			archived = pgtype.Timestamptz{Time: e.At, Valid: *e.Archived}
		}

		settled := old.SettledThrough.Time
		before := e.Day.AddDate(0, 0, -1)
		oldParts := PartsOf(old.Parts)
		partsChanged := string(PartsJSON(next.Parts)) != string(PartsJSON(oldParts))
		changes := next.Days != Weekdays(old.Days) || next.Goal != old.Goal || partsChanged || archived.Valid != old.ArchivedAt.Valid
		if changes && before.After(settled) {
			// While it was archived no day counted, so none is written.
			if !old.ArchivedAt.Valid {
				if err := q.SettleQuestDays(ctx, dbgen.SettleQuestDaysParams{QuestID: id, Goal: old.Goal,
					FromDay: pgDate(settled.AddDate(0, 0, 1)), ToDay: pgDate(before), Days: int32(old.Days)}); err != nil {
					return err
				}
			}
			settled = before
		}
		if partsChanged {
			if err := refitDay(ctx, q, id, pgDate(e.Day), oldParts, next); err != nil {
				return err
			}
		} else if next.Goal != old.Goal {
			if err := q.SetQuestDayGoal(ctx, dbgen.SetQuestDayGoalParams{QuestID: id, Day: pgDate(e.Day), Goal: next.Goal}); err != nil {
				return err
			}
		}
		return q.UpdateQuest(ctx, dbgen.UpdateQuestParams{
			ID: id, OwnerID: owner, Title: next.Title, Detail: next.Detail, Area: next.Area, Kind: next.Kind,
			Days: int16(next.Days), Goal: next.Goal, Unit: next.Unit, Step: next.Step, Position: position,
			SettledThrough: pgDate(settled), ArchivedAt: archived, FieldEditedAt: times.JSON(),
			Parts: PartsJSON(next.Parts),
		})
	})
}

// refitDay carries the day's counts over to the quest's new parts, by
// name, and works its progress out again. A quest that loses its parts
// starts the day again at 0, since its counts meant something else.
func refitDay(ctx context.Context, q *dbgen.Queries, id uuid.UUID, day pgtype.Date, from []Part, next Fields) error {
	row, err := q.GetQuestDay(ctx, dbgen.GetQuestDayParams{QuestID: id, Day: day})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var counts []int32
	var progress int32
	switch {
	case len(next.Parts) > 0:
		counts, progress = Tally(next.Parts, Refit(from, CountsOf(row.Parts), next.Parts))
	case len(from) == 0:
		progress = min(row.Progress, next.Goal)
	}
	return q.RefitQuestDay(ctx, dbgen.RefitQuestDayParams{QuestID: id, Day: day, Goal: next.Goal,
		Progress: progress, Parts: CountsJSON(counts)})
}

func fieldsOf(q dbgen.Quest) Fields {
	return Fields{Title: q.Title, Detail: q.Detail, Area: q.Area, Kind: q.Kind, Days: Weekdays(q.Days),
		Goal: q.Goal, Unit: q.Unit, Step: q.Step, Parts: PartsOf(q.Parts)}
}

// Delete removes a quest and its history.
func (s *Store) Delete(ctx context.Context, owner, id uuid.UUID) error {
	n, err := dbgen.New(s.Pool).DeleteQuest(ctx, dbgen.DeleteQuestParams{ID: id, OwnerID: owner})
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// PutDay sets how far a quest got on day, as of at: the total, not what was
// added, so a resend changes nothing. An older write than the day's last is
// ignored. A quest with parts takes each part's count instead, and its
// progress is how many reached their goal.
func (s *Store) PutDay(ctx context.Context, owner, id uuid.UUID, day time.Time, progress int32, counts []int32, at time.Time) error {
	return pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		// Held, so an edit can't change the goal between these two.
		quest, err := q.LockQuest(ctx, dbgen.LockQuestParams{ID: id, OwnerID: owner})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		var stored []int32
		if parts := PartsOf(quest.Parts); len(parts) > 0 {
			if counts == nil {
				return errInvalid("this quest has parts: send each part's count")
			}
			stored, progress = Tally(parts, counts)
		}
		return q.PutQuestDay(ctx, dbgen.PutQuestDayParams{QuestID: id, Day: pgDate(day), Progress: progress,
			Goal: quest.Goal, EditedAt: pgtype.Timestamptz{Time: at, Valid: true}, Parts: CountsJSON(stored)})
	})
}

// List is the owner's quests in their order, with each one's days written
// since from.
func (s *Store) List(ctx context.Context, owner uuid.UUID, from time.Time, archived bool, loc *time.Location) ([]Quest, error) {
	rows, days, err := s.load(ctx, owner, from)
	if err != nil {
		return nil, err
	}
	out := []Quest{}
	for _, r := range rows {
		if r.ArchivedAt.Valid && !archived {
			continue
		}
		out = append(out, show(r, days[r.ID], loc))
	}
	return out, nil
}

// Get is one of the owner's quests, as List shows it.
func (s *Store) Get(ctx context.Context, owner, id uuid.UUID, from time.Time, loc *time.Location) (Quest, error) {
	quests, err := s.List(ctx, owner, from, true, loc)
	if err != nil {
		return Quest{}, err
	}
	for _, q := range quests {
		if q.ID == id {
			return q, nil
		}
	}
	return Quest{}, ErrNotFound
}

// Summary is how the owner's quests went over the window days up to today.
func (s *Store) Summary(ctx context.Context, owner uuid.UUID, today time.Time, window int) (Summary, error) {
	records, err := s.records(ctx, owner, today)
	if err != nil {
		return Summary{}, err
	}
	return summarize(records, today, window), nil
}

func (s *Store) records(ctx context.Context, owner uuid.UUID, today time.Time) ([]record, error) {
	rows, days, err := s.load(ctx, owner, today.AddDate(0, 0, -streakDays))
	if err != nil {
		return nil, err
	}
	out := make([]record, len(rows))
	for i, r := range rows {
		out[i] = record{id: r.ID, title: r.Title, area: r.Area, days: Weekdays(r.Days), goal: r.Goal,
			starts: r.StartsOn.Time, settled: r.SettledThrough.Time, made: r.CreatedAt.Time, archived: r.ArchivedAt.Valid,
			written: map[time.Time]Day{}}
		for _, d := range days[r.ID] {
			out[i].written[d.Day.Time] = Day{Progress: d.Progress, Goal: d.Goal}
		}
	}
	return out, nil
}

func (s *Store) load(ctx context.Context, owner uuid.UUID, from time.Time) ([]dbgen.Quest, map[uuid.UUID][]dbgen.ListQuestDaysRow, error) {
	q := dbgen.New(s.Pool)
	rows, err := q.ListQuests(ctx, owner)
	if err != nil {
		return nil, nil, err
	}
	written, err := q.ListQuestDays(ctx, dbgen.ListQuestDaysParams{OwnerID: owner, FromDay: pgDate(from)})
	if err != nil {
		return nil, nil, err
	}
	days := map[uuid.UUID][]dbgen.ListQuestDaysRow{}
	for _, d := range written {
		days[d.QuestID] = append(days[d.QuestID], d)
	}
	return rows, days, nil
}

func show(r dbgen.Quest, days []dbgen.ListQuestDaysRow, loc *time.Location) Quest {
	out := Quest{ID: r.ID, Title: r.Title, Detail: r.Detail, Area: r.Area, Kind: r.Kind, Days: Weekdays(r.Days).List(),
		Goal: r.Goal, Unit: r.Unit, Step: r.Step, Parts: PartsOf(r.Parts), Position: r.Position, StartsOn: r.StartsOn.Time.Format(time.DateOnly),
		Recent: []Day{}, CreatedAt: r.CreatedAt.Time.In(loc), UpdatedAt: r.UpdatedAt.Time.In(loc)}
	if r.ArchivedAt.Valid {
		at := r.ArchivedAt.Time.In(loc)
		out.ArchivedAt = &at
	}
	for _, d := range days {
		out.Recent = append(out.Recent, Day{Date: d.Day.Time.Format(time.DateOnly), Progress: d.Progress, Goal: d.Goal,
			Parts: CountsOf(d.Parts)})
	}
	return out
}
