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

// ErrSubtaskDepth is returned for a link that would make subtasks two
// levels deep: a parent that is itself a subtask, or a card with subtasks
// put under another.
var ErrSubtaskDepth = errors.New("subtasks are one level deep: a subtask can't have subtasks of its own")

// lockParent holds card (uuid.Nil for one being created) and parent for a
// link of card under parent, and says what keeps the link from being
// made: ErrParentNotFound, ErrParentSelf or ErrSubtaskDepth (problem), or
// nil. A card that isn't on the board is left for the caller to find. err
// is a failure of the database. While the locks are held, no other link
// can change whether either card has a parent or subtasks.
func lockParent(ctx context.Context, q *dbgen.Queries, owner, boardID, card, parent uuid.UUID) (week pgtype.Date, problem, err error) {
	if card == parent {
		return week, ErrParentSelf, nil
	}
	ids := []uuid.UUID{parent}
	if card != uuid.Nil {
		ids = append(ids, card)
	}
	rows, err := q.LockCardsForParent(ctx, dbgen.LockCardsForParentParams{Ids: ids, BoardID: boardID, OwnerID: owner})
	if err != nil {
		return week, nil, err
	}
	found := false
	for _, r := range rows {
		switch {
		case r.ID == parent:
			found, week = true, r.Week
			if r.ParentID.Valid {
				problem = ErrSubtaskDepth
			}
		case r.HasSubtasks:
			problem = ErrSubtaskDepth
		}
	}
	if !found {
		return week, ErrParentNotFound, nil
	}
	return week, problem, nil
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
// and its parent or subtasks.
func attachCardDetails(ctx context.Context, q *dbgen.Queries, boardID uuid.UUID, cards []Card) error {
	if err := attachLabels(ctx, q, boardID, cards); err != nil {
		return err
	}
	return attachFamilies(ctx, q, boardID, cards)
}

// attachFamilies sets each card's parent and unarchived subtasks from the
// board's links.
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
	subtasks := map[uuid.UUID][]Subtask{}
	for _, r := range rows {
		refs[r.ID] = CardRef{ID: r.ID, Title: r.Title, Archived: r.ArchivedAt.Valid}
		if !r.ParentID.Valid {
			continue
		}
		parent := uuid.UUID(r.ParentID.Bytes)
		parents[r.ID] = parent
		if !r.ArchivedAt.Valid {
			subtasks[parent] = append(subtasks[parent], Subtask{ID: r.ID, Title: r.Title, Status: Status(r.Status), ColumnID: r.ColumnID})
		}
	}
	for i := range cards {
		if parent, ok := parents[cards[i].ID]; ok {
			ref := refs[parent]
			cards[i].ParentID, cards[i].Parent = &parent, &ref
		}
		cards[i].Subtasks = subtasks[cards[i].ID]
	}
	return nil
}
