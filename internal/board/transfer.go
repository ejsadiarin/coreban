package board

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// ErrSameBoard is returned for a move of a card to the board it is on.
var ErrSameBoard = errors.New("the card is already on that board")

// TransferCard moves a card to another of the owner's boards (coreban#74),
// with every card under it at any depth, archived ones too. The card goes
// to the bottom of column on the target, or of the target's first column
// with its status (its first column when none has it); each card under it
// to the target's first column with its own. The card leaves its parent.
// Labels become the target's labels of the same name, ignoring case; one
// the target lacks is dropped. Blocks among the cards that move stay, those
// with cards left behind go (coreban#77). On a weekly target the cards go into the
// current week, their week history starting there; on a continuous one
// they have no week. Reminders and notes stay with the cards. A target the
// owner doesn't hold is ErrNotFound; a column not on it ErrColumnNotFound.
func (s *Store) TransferCard(ctx context.Context, owner, boardID, id, target, column uuid.UUID, at time.Time) (Card, error) {
	if target == boardID {
		return Card{}, ErrSameBoard
	}
	var c Card
	err := s.write(ctx, owner, func(q *dbgen.Queries, current time.Time) error {
		to, err := q.GetBoard(ctx, dbgen.GetBoardParams{ID: target, OwnerID: owner})
		if err != nil {
			return notFound(err)
		}
		// No link on either board changes while the tree moves, in one
		// order so two moves the other way can't wait on each other.
		first, second := boardID, target
		if bytes.Compare(first[:], second[:]) > 0 {
			first, second = second, first
		}
		for _, b := range []uuid.UUID{first, second} {
			if err := q.LockBoardLinks(ctx, b.String()); err != nil {
				return err
			}
		}
		if _, err := q.LockOwnedCard(ctx, dbgen.LockOwnedCardParams{ID: id, BoardID: boardID, OwnerID: owner}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrCardNotFound
			}
			return err
		}
		if column != uuid.Nil {
			if _, err := q.LockOwnedColumn(ctx, dbgen.LockOwnedColumnParams{ID: column, BoardID: target, OwnerID: owner}); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return ErrColumnNotFound
				}
				return err
			}
		}
		tree, err := q.ListCardTree(ctx, id)
		if err != nil {
			return err
		}
		var week *time.Time
		var weeks []time.Time
		if Cadence(to.Cadence) == CadenceWeekly {
			week, weeks = &current, []time.Time{current}
		}
		ids := make([]uuid.UUID, len(tree))
		for i, k := range tree {
			ids[i] = k.ID
			root := k.ID == id
			col := column
			if !root || col == uuid.Nil {
				if col, err = q.ColumnForStatus(ctx, dbgen.ColumnForStatusParams{BoardID: target, Status: k.Status}); err != nil {
					return fmt.Errorf("target column: %w", err)
				}
			}
			times := offline.EditTimes{}
			times.Set(at, fieldPlace, fieldWeek)
			if root {
				times.Set(at, fieldParent)
			}
			err := q.TransferCard(ctx, dbgen.TransferCardParams{
				ID: k.ID, BoardID: target, ColumnID: col, Root: root,
				Week: pgWeek(week), Weeks: pgWeeks(weeks), Times: times.JSON(),
			})
			if err != nil {
				return fmt.Errorf("move card %s: %w", k.ID, err)
			}
		}
		if err := q.MapCardLabels(ctx, dbgen.MapCardLabelsParams{BoardID: target, Ids: ids}); err != nil {
			return fmt.Errorf("map labels: %w", err)
		}
		if err := q.DropOtherBoardLabels(ctx, dbgen.DropOtherBoardLabelsParams{BoardID: target, Ids: ids}); err != nil {
			return fmt.Errorf("drop labels: %w", err)
		}
		if err := q.DropOtherBoardBlocks(ctx, ids); err != nil {
			return fmt.Errorf("drop blocks: %w", err)
		}
		return nil
	}, func(q *dbgen.Queries) (err error) {
		c, err = readCard(ctx, q, owner, target, id)
		return err
	})
	return c, err
}

// transferCardRequest names the board a card moves to and, optionally, the
// column there.
type transferCardRequest struct {
	offlineWrite
	BoardID  uuid.UUID `json:"board_id"`
	ColumnID uuid.UUID `json:"column_id"`
}

func (h *Handler) transferCard(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	boardID, cardID, ok := cardIDs(w, r)
	if !ok {
		return
	}
	var req transferCardRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.BoardID == uuid.Nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "board_id is required")
		return
	}
	at, ok := req.editedAt(w)
	if !ok {
		return
	}
	c, err := h.Store.TransferCard(r.Context(), owner, boardID, cardID, req.BoardID, req.ColumnID, at)
	if errors.Is(err, ErrSameBoard) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	if !respondCardError(w, err, "failed to move card to the board") {
		respondZoned(h, w, r, owner, http.StatusOK, c)
	}
}
