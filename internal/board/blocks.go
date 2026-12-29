package board

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// ErrBlockerNotFound is returned for a blocker that is not a card on the
// card's board (coreban#77).
var ErrBlockerNotFound = errors.New("the blocking card is not on this board")

// ErrBlockSelf is returned for a card named as its own blocker.
var ErrBlockSelf = errors.New("a card can't block itself")

// ErrBlockCycle is returned for a link that would make a card wait, through
// any number of others, for itself.
var ErrBlockCycle = errors.New("that card already waits for this one")

// LinkedCard is a card at the other end of a block: one a card waits for,
// or one that waits for it. It is still in the way until it is done or
// archived.
type LinkedCard struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	Status   Status    `json:"status"`
	Archived bool      `json:"archived"`
}

// SetCardBlocker makes the card wait for blocker (on) or no longer. Both
// are safe to repeat. Each link keeps its own edit time on the waiting card
// (ADR-0007): the change applies only when at is no older than the last one.
// A blocker must be another card on the board (ErrBlockSelf,
// ErrBlockerNotFound) that doesn't wait for this one (ErrBlockCycle). Taking
// off one that is gone changes nothing.
func (s *Store) SetCardBlocker(ctx context.Context, owner, boardID, cardID, blocker uuid.UUID, on bool, at time.Time) (c Card, err error) {
	if cardID == blocker {
		return Card{}, ErrBlockSelf
	}
	if _, err := s.catchUp(ctx, owner); err != nil {
		return Card{}, err
	}
	err = pgx.BeginFunc(ctx, s.Pool, func(tx pgx.Tx) error {
		q := dbgen.New(tx)
		if err := ownedBoard(ctx, q, owner, boardID); err != nil {
			return err
		}
		// No other link on the board can close a circle with this one.
		if err := q.LockBoardLinks(ctx, boardID.String()); err != nil {
			return err
		}
		raw, err := q.LockCardLabels(ctx, dbgen.LockCardLabelsParams{ID: cardID, BoardID: boardID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCardNotFound
		}
		if err != nil {
			return err
		}
		times, err := offline.ParseEditTimes(raw)
		if err != nil {
			return err
		}
		if times.Apply(fieldBlocker+blocker.String(), at) {
			if err := writeBlocker(ctx, q, boardID, cardID, blocker, on); err != nil {
				return err
			}
			if err := q.SetCardEditTimes(ctx, dbgen.SetCardEditTimesParams{ID: cardID, FieldEditedAt: times.JSON()}); err != nil {
				return err
			}
		}
		c, err = readCard(ctx, q, owner, boardID, cardID)
		return err
	})
	return c, err
}

// writeBlocker adds the link, once it is known to be sound, or removes it.
func writeBlocker(ctx context.Context, q *dbgen.Queries, boardID, cardID, blocker uuid.UUID, on bool) error {
	if !on {
		return q.RemoveCardBlock(ctx, dbgen.RemoveCardBlockParams{CardID: cardID, BlockedByID: blocker})
	}
	there, err := q.CardOnBoard(ctx, dbgen.CardOnBoardParams{ID: blocker, BoardID: boardID})
	if err != nil {
		return err
	}
	if !there {
		return ErrBlockerNotFound
	}
	waits, err := q.CardWaitsFor(ctx, dbgen.CardWaitsForParams{Card: blocker, Target: cardID})
	if err != nil {
		return err
	}
	if waits {
		return ErrBlockCycle
	}
	return q.AddCardBlock(ctx, dbgen.AddCardBlockParams{CardID: cardID, BlockedByID: blocker})
}

// attachBlocks sets the cards each card waits for and those waiting for it.
func attachBlocks(ctx context.Context, q *dbgen.Queries, boardID uuid.UUID, cards []Card) error {
	if len(cards) == 0 {
		return nil
	}
	rows, err := q.ListBoardCardBlocks(ctx, boardID)
	if err != nil {
		return err
	}
	blockedBy, blocks := map[uuid.UUID][]LinkedCard{}, map[uuid.UUID][]LinkedCard{}
	for _, r := range rows {
		blockedBy[r.CardID] = append(blockedBy[r.CardID], LinkedCard{ID: r.BlockedByID, Title: r.BlockerTitle,
			Status: Status(r.BlockerStatus), Archived: r.BlockerArchivedAt.Valid})
		blocks[r.BlockedByID] = append(blocks[r.BlockedByID], LinkedCard{ID: r.CardID, Title: r.CardTitle,
			Status: Status(r.CardStatus), Archived: r.CardArchivedAt.Valid})
	}
	for i := range cards {
		cards[i].BlockedBy = append(cards[i].BlockedBy, blockedBy[cards[i].ID]...)
		cards[i].Blocks = append(cards[i].Blocks, blocks[cards[i].ID]...)
	}
	return nil
}

func (h *Handler) setCardBlocker(on bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := helper.GetUserID(w, r)
		if !ok {
			return
		}
		boardID, cardID, ok := cardIDs(w, r)
		if !ok {
			return
		}
		blocker, err := uuid.Parse(chi.URLParam(r, "blockerID"))
		if err != nil {
			helper.RespondErrorJSON(w, http.StatusNotFound, ErrBlockerNotFound.Error())
			return
		}
		var req offlineWrite
		if !decodeOptionalBody(w, r, &req) {
			return
		}
		at, ok := req.editedAt(w)
		if !ok {
			return
		}
		c, err := h.Store.SetCardBlocker(r.Context(), owner, boardID, cardID, blocker, on, at)
		switch {
		case errors.Is(err, ErrBlockerNotFound):
			helper.RespondErrorJSON(w, http.StatusNotFound, err.Error())
		case errors.Is(err, ErrBlockSelf):
			helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, ErrBlockCycle):
			helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
		case !respondCardError(w, err, "failed to change what blocks this card"):
			respondZoned(h, w, r, owner, http.StatusOK, c)
		}
	}
}
