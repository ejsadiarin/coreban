package export_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// A subtask keeps its parent through an export and import (coreban#72),
// even when the file lists it before its parent.
func TestKanbanImportKeepsSubtasksUnderTheirParents(t *testing.T) {
	pool := testharness.Postgres(t)
	source, target := uuid.New(), uuid.New()
	s := seed(t, pool, source)
	sub := uuid.New()
	exec(t, pool, `INSERT INTO cards (id, board_id, column_id, title, position, parent_id) VALUES ($1, $2, $3, 'Check the disks', 0, $4)`,
		sub, s.board, s.todo, s.card)
	// And one under it, listed first (coreban#73).
	deeper := uuid.New()
	exec(t, pool, `INSERT INTO cards (id, board_id, column_id, title, position, parent_id) VALUES ($1, $2, $3, 'Disk 1', -1, $4)`,
		deeper, s.board, s.todo, sub)
	file := exportOf(t, router(t, source, nil))
	clear(t, pool, source)

	code, res := importInto(t, router(t, target, nil, "coreban:write"), file, "")
	if code != http.StatusOK || res.Status != export.StatusImported {
		t.Fatalf("status %d, result %+v", code, res)
	}
	var parent *uuid.UUID
	if err := pool.QueryRow(context.Background(), `SELECT parent_id FROM cards WHERE id = $1`, sub).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if parent == nil || *parent != s.card {
		t.Errorf("imported subtask's parent = %v, want %s", parent, s.card)
	}
	if err := pool.QueryRow(context.Background(), `SELECT parent_id FROM cards WHERE id = $1`, deeper).Scan(&parent); err != nil {
		t.Fatal(err)
	}
	if parent == nil || *parent != sub {
		t.Errorf("imported nested subtask's parent = %v, want %s", parent, sub)
	}
}
