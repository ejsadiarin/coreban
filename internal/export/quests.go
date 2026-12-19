package export

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/quest"
)

// Quest is a quest with every day written for it (coregateway#209). Days
// after SettledThrough with no entry are worked out from its schedule.
type Quest struct {
	ID             uuid.UUID    `json:"id"`
	Title          string       `json:"title"`
	Detail         string       `json:"detail"`
	Area           string       `json:"area"`
	Kind           string       `json:"kind"`
	Days           []int        `json:"days"`
	Goal           int32        `json:"goal"`
	Unit           string       `json:"unit"`
	Step           int32        `json:"step"`
	Parts          []quest.Part `json:"parts,omitempty"`
	Position       float64      `json:"position"`
	StartsOn       string       `json:"starts_on"`
	SettledThrough string       `json:"settled_through"`
	ArchivedAt     *time.Time   `json:"archived_at"`
	History        []QuestDay   `json:"history"`
	CreatedAt      *time.Time   `json:"created_at,omitempty"`
	UpdatedAt      *time.Time   `json:"updated_at,omitempty"`
}

// QuestDay is how far a quest got on one date, and the goal it had.
type QuestDay struct {
	Date     string     `json:"date"`
	Progress int32      `json:"progress"`
	Goal     int32      `json:"goal"`
	Parts    []int32    `json:"parts,omitempty"`
	EditedAt *time.Time `json:"edited_at,omitempty"`
}

// questsOf is the owner's quests. A database the quests migration hasn't
// reached has none, so an export never waits for it.
func questsOf(ctx context.Context, q *dbgen.Queries, owner uuid.UUID) ([]Quest, error) {
	rows, err := q.PartQuests(ctx, owner)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "42P01" { // undefined_table
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	days, err := q.PartQuestDays(ctx, owner)
	if err != nil {
		return nil, err
	}
	history := map[uuid.UUID][]QuestDay{}
	for _, d := range days {
		history[d.QuestID] = append(history[d.QuestID], QuestDay{Date: dateOf(d.Day), Progress: d.Progress, Goal: d.Goal,
			Parts: quest.CountsOf(d.Parts), EditedAt: stamp(d.EditedAt)})
	}
	var out []Quest
	for _, r := range rows {
		e := Quest{ID: r.ID, Title: r.Title, Detail: r.Detail, Area: r.Area, Kind: r.Kind, Days: quest.Weekdays(r.Days).List(),
			Goal: r.Goal, Unit: r.Unit, Step: r.Step, Parts: quest.PartsOf(r.Parts), Position: r.Position, StartsOn: dateOf(r.StartsOn),
			SettledThrough: dateOf(r.SettledThrough), ArchivedAt: stamp(r.ArchivedAt), History: history[r.ID],
			CreatedAt: stamp(r.CreatedAt), UpdatedAt: stamp(r.UpdatedAt)}
		if len(e.Parts) == 0 {
			e.Parts = nil
		}
		if e.History == nil {
			e.History = []QuestDay{}
		}
		out = append(out, e)
	}
	return out, nil
}

func partDate(s string) (pgtype.Date, error) {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return pgtype.Date{}, fmt.Errorf("%q is not a date written as YYYY-MM-DD", s)
	}
	return pgtype.Date{Time: t, Valid: true}, nil
}

// quests imports each quest, checked as one the owner makes, with its days,
// then holds the owner to the quest cap. A quest they already have is
// skipped with its days.
func (in *importer) quests(ctx context.Context) error {
	for _, e := range in.data.Quests {
		days, err := quest.WeekdaysOf(e.Days)
		if err != nil {
			return fail("quest", e.ID, err.Error())
		}
		f, err := quest.Fields{Title: e.Title, Detail: e.Detail, Area: e.Area, Kind: e.Kind, Days: days,
			Goal: e.Goal, Unit: e.Unit, Step: e.Step, Parts: e.Parts}.Normalize()
		if err != nil {
			return fail("quest", e.ID, err.Error())
		}
		starts, err := partDate(e.StartsOn)
		if err != nil {
			return fail("quest", e.ID, "starts_on: "+err.Error())
		}
		settled, err := partDate(e.SettledThrough)
		if err != nil {
			return fail("quest", e.ID, "settled_through: "+err.Error())
		}
		n, err := in.q.PartImportQuest(ctx, dbgen.PartImportQuestParams{ID: e.ID, OwnerID: in.owner, Title: f.Title,
			Detail: f.Detail, Area: f.Area, Kind: f.Kind, Days: int16(f.Days), Goal: f.Goal, Unit: f.Unit, Step: f.Step,
			Position: e.Position, StartsOn: starts, SettledThrough: settled, ArchivedAt: ts(e.ArchivedAt),
			CreatedAt: ts(e.CreatedAt), UpdatedAt: ts(e.UpdatedAt), Parts: quest.PartsJSON(f.Parts)})
		if err != nil {
			return rowFailure("quest", e.ID, err)
		}
		in.count("quests", n)
		if n == 0 {
			continue
		}
		for _, d := range e.History {
			day, err := partDate(d.Date)
			if err != nil {
				return fail("quest", e.ID, "history: "+err.Error())
			}
			if _, err := in.q.PartImportQuestDay(ctx, dbgen.PartImportQuestDayParams{QuestID: e.ID, Day: day,
				Progress: d.Progress, Goal: d.Goal, EditedAt: ts(d.EditedAt), Parts: quest.CountsJSON(d.Parts)}); err != nil {
				return rowFailure("quest", e.ID, err)
			}
		}
	}
	if in.res.Counts["quests"].Created > 0 {
		total, err := in.q.PartCountQuests(ctx, in.owner)
		if err != nil {
			return err
		}
		if total > quest.Cap {
			return &failure{problems: []Problem{{Entity: "quest",
				Reason: fmt.Sprintf("this would make %d quests; each owner may have %d", total, quest.Cap)}}}
		}
	}
	return nil
}
