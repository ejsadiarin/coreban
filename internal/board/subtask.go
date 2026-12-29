package board

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
)

// ErrParentNotFound is returned for a parent that is not a card on the
// card's board (coreban#72).
var ErrParentNotFound = errors.New("parent_id is not a card on this board")

// ErrParentSelf is returned for a card named as its own parent.
var ErrParentSelf = errors.New("a card can't be its own parent")

// ErrParentCycle is returned for a link that would put a card under
// itself: under one of its own subtasks, at any depth (coreban#73).
var ErrParentCycle = errors.New("a card can't sit under one of its own subtasks")

// lockParent holds card (uuid.Nil for one being created) and parent for a
// link of card under parent, and says what keeps the link from being
// made: ErrParentNotFound, ErrParentSelf or ErrParentCycle (problem), or
// nil. A card that isn't on the board is left for the caller to find. err
// is a failure of the database. Links to an existing card take the
// board's link lock first, so no other link on the board can close a
// cycle with this one before the transaction ends; a new card has no
// subtasks, so its link can't.
func lockParent(ctx context.Context, q *dbgen.Queries, owner, boardID, card, parent uuid.UUID) (week pgtype.Date, problem, err error) {
	if card == parent {
		return week, ErrParentSelf, nil
	}
	ids := []uuid.UUID{parent}
	if card != uuid.Nil {
		if err := q.LockBoardLinks(ctx, boardID.String()); err != nil {
			return week, nil, err
		}
		ids = append(ids, card)
	}
	rows, err := q.LockCardsForParent(ctx, dbgen.LockCardsForParentParams{Ids: ids, BoardID: boardID, OwnerID: owner})
	if err != nil {
		return week, nil, err
	}
	found := false
	for _, r := range rows {
		if r.ID == parent {
			found, week = true, r.Week
		}
	}
	if !found {
		return week, ErrParentNotFound, nil
	}
	if card != uuid.Nil {
		under, err := q.CardUnder(ctx, dbgen.CardUnderParams{Card: parent, Ancestor: card})
		if err != nil {
			return week, nil, err
		}
		if under {
			return week, ErrParentCycle, nil
		}
	}
	return week, nil, nil
}

// setParent writes card's parent (nil: none) with its edit times.
func setParent(ctx context.Context, q *dbgen.Queries, card uuid.UUID, parent *uuid.UUID, times []byte) error {
	p := dbgen.SetCardParentParams{ID: card, FieldEditedAt: times}
	if parent != nil {
		p.ParentID = pgtype.UUID{Bytes: *parent, Valid: true}
	}
	return q.SetCardParent(ctx, p)
}

// attachCardDetails sets what a card shows beyond its own row: its labels,
// its parent or subtasks, and what blocks it or waits for it.
func attachCardDetails(ctx context.Context, q *dbgen.Queries, boardID uuid.UUID, cards []Card) error {
	if err := attachLabels(ctx, q, boardID, cards); err != nil {
		return err
	}
	if err := attachFamilies(ctx, q, boardID, cards); err != nil {
		return err
	}
	return attachBlocks(ctx, q, boardID, cards)
}

// attachFamilies sets each card's parent, and its unarchived subtasks as a
// tree: each with its own (coreban#73). An archived subtask leaves its
// subtasks out with it.
func attachFamilies(ctx context.Context, q *dbgen.Queries, boardID uuid.UUID, cards []Card) error {
	if len(cards) == 0 {
		return nil
	}
	rows, err := q.ListBoardCardFamilies(ctx, boardID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	refs := map[uuid.UUID]CardRef{}
	parents := map[uuid.UUID]uuid.UUID{}
	children := map[uuid.UUID][]dbgen.ListBoardCardFamiliesRow{}
	for _, r := range rows {
		refs[r.ID] = CardRef{ID: r.ID, Title: r.Title, Archived: r.ArchivedAt.Valid}
		if !r.ParentID.Valid {
			continue
		}
		parent := uuid.UUID(r.ParentID.Bytes)
		parents[r.ID] = parent
		if !r.ArchivedAt.Valid {
			children[parent] = append(children[parent], r)
		}
	}
	// tree is id's subtasks, each with its own. seen guards the walk,
	// though links never form a cycle.
	var tree func(id uuid.UUID, seen map[uuid.UUID]bool) []Subtask
	tree = func(id uuid.UUID, seen map[uuid.UUID]bool) []Subtask {
		var out []Subtask
		for _, r := range children[id] {
			if seen[r.ID] {
				continue
			}
			seen[r.ID] = true
			out = append(out, Subtask{ID: r.ID, Title: r.Title, Status: Status(r.Status), ColumnID: r.ColumnID,
				Subtasks: tree(r.ID, seen)})
		}
		return out
	}
	for i := range cards {
		if parent, ok := parents[cards[i].ID]; ok {
			ref := refs[parent]
			cards[i].ParentID, cards[i].Parent = &parent, &ref
		}
		cards[i].Subtasks = tree(cards[i].ID, map[uuid.UUID]bool{cards[i].ID: true})
	}
	return nil
}
