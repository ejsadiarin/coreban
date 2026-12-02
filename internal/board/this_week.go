package board

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/helper"
)

// ThisWeek is the current week across every one of the owner's weekly
// boards: each board under its own columns, with its week goal.
type ThisWeek struct {
	Week   string          `json:"week"`
	Boards []ThisWeekBoard `json:"boards"`
}

// ThisWeekBoard is a weekly board showing the current week under its own
// columns, with that week's goal.
type ThisWeekBoard struct {
	Board
	Goal *string `json:"goal"`
}

// inZone renders each board's cards as Board.inZone does.
func (t ThisWeek) inZone(loc *time.Location) ThisWeek {
	boards := make([]ThisWeekBoard, len(t.Boards))
	for i, b := range t.Boards {
		b.Board = b.Board.inZone(loc)
		boards[i] = b
	}
	t.Boards = boards
	return t
}

// ThisWeek returns the owner's weekly boards, oldest first, each showing
// the current week (carried over first), read from one snapshot.
func (s *Store) ThisWeek(ctx context.Context, owner uuid.UUID) (ThisWeek, error) {
	current, err := s.catchUp(ctx, owner)
	if err != nil {
		return ThisWeek{}, err
	}
	t := ThisWeek{Week: formatWeek(current), Boards: []ThisWeekBoard{}}
	err = pgx.BeginTxFunc(ctx, s.Pool, snapshot, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		rows, err := q.ListBoards(ctx, owner)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if Cadence(r.Cadence) != CadenceWeekly {
				continue
			}
			b, err := readBoard(ctx, q, boardFromRow(r.ID, r.Name, r.Cadence, r.CreatedAt, r.UpdatedAt), current)
			if err != nil {
				return err
			}
			week, err := readWeek(ctx, q, r.ID, current)
			if err != nil {
				return err
			}
			t.Boards = append(t.Boards, ThisWeekBoard{Board: b, Goal: week.Goal})
		}
		return nil
	})
	return t, err
}

// thisWeek serves GET /boards/this-week.
func (h *Handler) thisWeek(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	t, err := h.Store.ThisWeek(r.Context(), owner)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to read this week")
		return
	}
	respondZoned(h, w, r, owner, http.StatusOK, t)
}
