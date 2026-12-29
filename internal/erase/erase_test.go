package erase_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/auth"
	"github.com/ejsadiarin/coreban/internal/erase"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// fingerprint is every row of every table, so it changes with any row.
func fingerprint(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT table_name FROM information_schema.tables
		WHERE table_schema = 'coreban' AND table_type = 'BASE TABLE' AND table_name <> 'goose_db_version'`)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, name := range names {
		var all string
		if err := pool.QueryRow(ctx, `SELECT COALESCE(string_agg(x::text, E'\n' ORDER BY x::text), '') FROM `+name+` x`).Scan(&all); err != nil {
			t.Fatal(err)
		}
		out[name] = all
	}
	return out
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// Every table that names a user is on a list here, so one added later can't
// be forgotten when a user is deleted.
func TestEveryTableWithAUserIsListed(t *testing.T) {
	pool := testharness.Postgres(t)
	rows, err := pool.Query(context.Background(), `SELECT DISTINCT c.table_name FROM information_schema.columns c
		JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE c.table_schema = 'coreban' AND t.table_type = 'BASE TABLE' AND c.column_name IN ('owner_id', 'user_id') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	inSchema, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	listed := slices.Concat(erase.Tables, erase.Singletons, erase.Kept)
	slices.Sort(listed)
	if !slices.Equal(inSchema, listed) {
		t.Errorf("tables naming a user: %v\nlisted in erase.go:      %v", inSchema, listed)
	}
}

func eraseAs(t *testing.T, pool *pgxpool.Pool, ctx context.Context) int {
	t.Helper()
	rec := httptest.NewRecorder()
	(&erase.Handler{Pool: pool}).ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/", nil).WithContext(ctx))
	return rec.Code
}

func TestErasingAUserLeavesNothingOfThemAndEverythingElse(t *testing.T) {
	pool := testharness.Postgres(t)
	gone, stays := uuid.New(), uuid.New()
	seed(t, pool, stays)
	before := fingerprint(t, pool)
	seed(t, pool, gone)
	for name, was := range before {
		if fingerprint(t, pool)[name] == was && !slices.Contains([]string{"vault", "journal", "vapid_keys", "attachment_deletions"}, name) {
			t.Errorf("the test puts nothing in %s, so it can't show it is erased", name)
		}
	}

	if code := eraseAs(t, pool, auth.WithUserID(context.Background(), gone, []string{erase.Scope})); code != http.StatusNoContent {
		t.Fatalf("status = %d", code)
	}
	after := fingerprint(t, pool)
	// Their files are queued for the cleaner, which still needs to know whose.
	for _, key := range []string{gone.String()} {
		if n := strings.Count(after["attachment_deletions"], key+"/"); n < 2 {
			t.Errorf("queued files = %d, want both attachments': %s", n, after["attachment_deletions"])
		}
	}
	delete(before, "attachment_deletions")
	for name, was := range before {
		if after[name] != was {
			t.Errorf("%s isn't as it was before the erased user:\nwas  %s\nis   %s", name, was, after[name])
		}
	}
	if code := eraseAs(t, pool, auth.WithUserID(context.Background(), gone, []string{erase.Scope})); code != http.StatusNoContent {
		t.Errorf("a second time: status = %d", code)
	}
}

func TestOnlyTheGatewayErases(t *testing.T) {
	pool := testharness.Postgres(t)
	owner, other := uuid.New(), uuid.New()
	seed(t, pool, owner)
	before := fingerprint(t, pool)
	for name, ctx := range map[string]context.Context{
		"nobody":                  context.Background(),
		"the user's own session":  auth.WithUserID(context.Background(), owner, nil),
		"an admin":                auth.WithUserID(context.Background(), owner, []string{"admin"}),
		"acting for another user": auth.WithActAs(auth.WithUserID(context.Background(), other, []string{erase.Scope}), owner),
	} {
		if code := eraseAs(t, pool, ctx); code != http.StatusForbidden {
			t.Errorf("%s: status = %d, want 403", name, code)
		}
	}
	for name, now := range fingerprint(t, pool) {
		if now != before[name] {
			t.Errorf("%s changed", name)
		}
	}
}

// seed puts a row of owner's in every table.
func seed(t *testing.T, pool *pgxpool.Pool, owner uuid.UUID) {
	t.Helper()
	board, column, label, card, template := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	reminder, page, copied, linked, photoNote, photo, loose, quest, feed := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(t, pool, `INSERT INTO boards (id, owner_id, name) VALUES ($1, $2, 'Homelab')`, board, owner)
	exec(t, pool, `INSERT INTO columns (id, board_id, name, status, position) VALUES ($1, $2, 'Todo', 'todo', 0)`, column, board)
	exec(t, pool, `INSERT INTO labels (id, board_id, name) VALUES ($1, $2, 'urgent')`, label, board)
	exec(t, pool, `INSERT INTO cards (id, board_id, column_id, title, position) VALUES ($1, $2, $3, 'Fix the NAS', 1)`, card, board, column)
	exec(t, pool, `INSERT INTO cards (id, board_id, column_id, title, position, parent_id) VALUES ($1, $2, $3, 'A subtask', 2, $4)`, uuid.New(), board, column, card)
	exec(t, pool, `INSERT INTO card_blocks (card_id, blocked_by_id) SELECT id, $1 FROM cards WHERE parent_id = $1`, card)
	exec(t, pool, `INSERT INTO card_labels (card_id, label_id) VALUES ($1, $2)`, card, label)
	exec(t, pool, `INSERT INTO card_templates (id, board_id, name, title, column_id) VALUES ($1, $2, 'chore', 'x', $3)`, template, board, column)
	exec(t, pool, `INSERT INTO card_template_labels (template_id, label_id) VALUES ($1, $2)`, template, label)
	exec(t, pool, `INSERT INTO board_weeks (board_id, week) VALUES ($1, '2026-12-28')`, board)
	exec(t, pool, `INSERT INTO reminders (id, owner_id, message, starts_at, next_fire_at, card_id) VALUES ($1, $2, 'check', now(), now(), $3)`, reminder, owner, card)
	exec(t, pool, `INSERT INTO quests (id, owner_id, title, area, kind, days, goal, unit, step, position, starts_on, settled_through)
		VALUES ($1, $2, 'Learn', 'craft', 'plain', 127, 20, 'min', 5, 1, '2026-12-01', '2026-12-02')`, quest, owner)
	exec(t, pool, `INSERT INTO quest_days (quest_id, day, progress, goal, edited_at) VALUES ($1, '2026-12-01', 20, 20, now())`, quest)
	exec(t, pool, `INSERT INTO quest_alerts (owner_id) VALUES ($1)`, owner)
	exec(t, pool, `INSERT INTO notes (id, owner_id, body, posted_at, page_made_at) VALUES ($1, $2, 'page', now(), now()), ($3, $2, 'copy', now(), now())`, page, owner, copied)
	exec(t, pool, `INSERT INTO notes (id, owner_id, link_kind, card_id, posted_at) VALUES ($1, $2, 'card', $3, now())`, linked, owner, card)
	exec(t, pool, `INSERT INTO note_conflicts (copy_id, of_id, owner_id) VALUES ($1, $2, $3)`, copied, page, owner)
	exec(t, pool, `INSERT INTO notes (id, owner_id, attachment_count, posted_at) VALUES ($1, $2, 1, now())`, photoNote, owner)
	exec(t, pool, `INSERT INTO attachments (id, owner_id, note_id, position, kind, content_type, size_bytes, width, height)
		VALUES ($1, $2, $3, 0, 'image', 'image/webp', 4, 640, 480), ($4, $2, NULL, NULL, 'image', 'image/webp', 4, 640, 480)`, photo, owner, photoNote, loose)
	exec(t, pool, `INSERT INTO vault_pages (note_id, owner_id, path, hash, note_updated_at, named_for) VALUES ($1, $2, $3, 'h', now(), 'page')`, page, owner, page.String()+".md")
	exec(t, pool, `INSERT INTO vault_attachments (attachment_id, owner_id, note_id, path, hash) VALUES ($1, $2, $3, $4, 'h')`, photo, owner, photoNote, photo.String()+".webp")
	exec(t, pool, `INSERT INTO calendar_feeds (id, owner_id, name, address) VALUES ($1, $2, 'Work', $3)`, feed, owner, "https://calendar.test/"+feed.String())
	exec(t, pool, `INSERT INTO calendar_events (feed_id, uid, title, all_day, starts_at, ends_at) VALUES ($1, 'u', 'Standup', false, now(), now())`, feed)
	exec(t, pool, `INSERT INTO messages (owner_id, kind, day, title, body, created_at) VALUES ($1, 'quests_morning', '2026-12-28', 't', 'b', now())`, owner)
	exec(t, pool, `INSERT INTO push_subscriptions (endpoint, owner_id, p256dh, auth) VALUES ($1, $2, 'k', 'a')`, "https://push.test/"+owner.String(), owner)
	exec(t, pool, `INSERT INTO alert_settings (owner_id, reminders_level, quiet, quiet_start, quiet_end) VALUES ($1, 'normal', false, 1320, 420)`, owner)
	exec(t, pool, `INSERT INTO owner_settings (owner_id, timezone) VALUES ($1, 'Asia/Manila')`, owner)
}
