package export_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// What blocks a card, and its parent, come through an export and import
// (coreban#77), into the same account or as a copy in another.
func TestKanbanImportKeepsBlocksAndParents(t *testing.T) {
	for _, copied := range []bool{false, true} {
		pool := testharness.Postgres(t)
		source, target := uuid.New(), uuid.New()
		s := seed(t, pool, source)
		waits := uuid.New()
		exec(t, pool, `INSERT INTO cards (id, board_id, column_id, title, position, parent_id) VALUES ($1, $2, $3, 'Waits', 0, $4)`,
			waits, s.board, s.todo, s.card)
		exec(t, pool, `INSERT INTO card_blocks (card_id, blocked_by_id) VALUES ($1, $2)`, waits, s.card)
		file := exportOf(t, router(t, source, nil))
		wantCard, wantOther := waits, s.card
		if copied {
			wantCard, wantOther = export.DeriveID(target, waits), export.DeriveID(target, s.card)
		} else {
			clear(t, pool, source)
		}

		code, res := importInto(t, router(t, target, nil, "coreban:write"), file, "")
		if code != http.StatusOK || res.Status != export.StatusImported {
			t.Fatalf("copied %v: status %d, result %+v", copied, code, res)
		}
		var linked bool
		if err := pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM card_blocks l JOIN cards k ON k.id = l.card_id
			WHERE l.card_id = $1 AND l.blocked_by_id = $2 AND k.parent_id = $2)`, wantCard, wantOther).Scan(&linked); err != nil {
			t.Fatal(err)
		}
		if !linked {
			t.Errorf("copied %v: the card lost its block or its parent", copied)
		}
	}
}
