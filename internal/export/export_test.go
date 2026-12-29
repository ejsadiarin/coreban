package export_test

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

// seeded is one owner's kanban data, written straight to the database.
type seeded struct {
	owner                                      uuid.UUID
	board, todo, done, label, card             uuid.UUID
	once, daily, past                          uuid.UUID
	text, reply, cardNote, budgetNote, photoNt uuid.UUID
	photo, record                              uuid.UUID
}

func seed(t *testing.T, pool *pgxpool.Pool, owner uuid.UUID) seeded {
	t.Helper()
	s := seeded{owner: owner, board: uuid.New(), todo: uuid.New(), done: uuid.New(), label: uuid.New(), card: uuid.New(),
		once: uuid.New(), daily: uuid.New(), past: uuid.New(), text: uuid.New(), reply: uuid.New(), cardNote: uuid.New(),
		budgetNote: uuid.New(), photoNt: uuid.New(), photo: uuid.New(), record: uuid.New()}
	future := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	exec(t, pool, `INSERT INTO boards (id, owner_id, name) VALUES ($1, $2, 'Homelab')`, s.board, owner)
	exec(t, pool, `INSERT INTO columns (id, board_id, name, status, position) VALUES ($1, $2, 'Todo', 'todo', 0), ($3, $2, 'Done', 'done', 1)`,
		s.todo, s.board, s.done)
	exec(t, pool, `INSERT INTO labels (id, board_id, name) VALUES ($1, $2, 'urgent')`, s.label, s.board)
	exec(t, pool, `INSERT INTO cards (id, board_id, column_id, title, position, due_date) VALUES ($1, $2, $3, 'Fix the NAS', 1, '2026-12-01')`,
		s.card, s.board, s.todo)
	exec(t, pool, `INSERT INTO card_labels (card_id, label_id) VALUES ($1, $2)`, s.card, s.label)
	// A quest with one cleared day (coregateway#209).
	quest := uuid.New()
	exec(t, pool, `INSERT INTO quests (id, owner_id, title, area, kind, days, goal, unit, step, position, starts_on, settled_through)
		VALUES ($1, $2, 'Learn', 'craft', 'plain', 127, 20, 'min', 5, 1, '2026-12-01', '2026-12-02')`, quest, owner)
	exec(t, pool, `INSERT INTO quest_days (quest_id, day, progress, goal, edited_at) VALUES ($1, '2026-12-01', 20, 20, now())`, quest)
	// One in parts, with a day's counts (coregateway#223).
	move := uuid.New()
	exec(t, pool, `INSERT INTO quests (id, owner_id, title, area, kind, days, goal, unit, step, position, starts_on, settled_through, parts)
		VALUES ($1, $2, 'Move', 'body', 'plain', 127, 2, '', 1, 2, '2026-12-01', '2026-12-02',
		'[{"name":"Walk","goal":1,"unit":"","step":1},{"name":"Push-ups","goal":100,"unit":"reps","step":10}]')`, move, owner)
	exec(t, pool, `INSERT INTO quest_days (quest_id, day, progress, goal, edited_at, parts) VALUES ($1, '2026-12-01', 1, 2, now(), '[1, 60]')`, move)
	// A card template with the label (coreban#58), a column and reminders
	// (coregateway#230).
	template := uuid.New()
	exec(t, pool, `INSERT INTO card_templates (id, board_id, name, title, description, column_id, reminders)
		VALUES ($1, $2, 'NAS chore', '[NAS] ', '- [ ] check disks', $3, '[{"minutes":60},{"days":1,"time":"09:00"}]')`,
		template, s.board, s.todo)
	exec(t, pool, `INSERT INTO card_template_labels (template_id, label_id) VALUES ($1, $2)`, template, s.label)
	exec(t, pool, `INSERT INTO reminders (id, owner_id, message, starts_at, next_fire_at, card_id) VALUES ($1, $2, 'check the NAS', $3, $3, $4)`,
		s.once, owner, future, s.card)
	// A daily reminder last sent yesterday, whose stored next is in the past.
	exec(t, pool, `INSERT INTO reminders (id, owner_id, message, rrule, local_start, next_fire_at, next_tz, last_delivery_at)
		VALUES ($1, $2, 'stretch', 'FREQ=DAILY', '2026-11-01 07:00', now() - interval '20 hours', 'Asia/Manila', now() - interval '20 hours')`,
		s.daily, owner)
	exec(t, pool, `INSERT INTO reminders (id, owner_id, message, starts_at, last_delivery_at) VALUES ($1, $2, 'sent already', now() - interval '3 days', now() - interval '3 days')`,
		s.past, owner)
	exec(t, pool, `INSERT INTO notes (id, owner_id, body, posted_at, pinned_at, page_made_at) VALUES ($1, $2, 'hello', now() - interval '3 hours', '2026-11-20T08:00:00Z', '2026-11-21T09:00:00Z')`, s.text, owner)
	exec(t, pool, `INSERT INTO notes (id, owner_id, body, is_reply, reply_to_id, posted_at) VALUES ($1, $2, 'and again', true, $3, now() - interval '2 hours')`,
		s.reply, owner, s.text)
	exec(t, pool, `INSERT INTO notes (id, owner_id, link_kind, card_id, posted_at) VALUES ($1, $2, 'card', $3, now() - interval '90 minutes')`,
		s.cardNote, owner, s.card)
	exec(t, pool, `INSERT INTO notes (id, owner_id, link_kind, record_id, origin, posted_at) VALUES ($1, $2, 'expense', $3, 'budget', now() - interval '1 hour')`,
		s.budgetNote, owner, s.record)
	exec(t, pool, `INSERT INTO notes (id, owner_id, attachment_count, posted_at) VALUES ($1, $2, 1, now() - interval '30 minutes')`, s.photoNt, owner)
	exec(t, pool, `INSERT INTO attachments (id, owner_id, note_id, position, kind, content_type, size_bytes, width, height)
		VALUES ($1, $2, $3, 0, 'image', 'image/webp', 4, 640, 480)`, s.photo, owner, s.photoNt)
	return s
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// clear deletes an owner's kanban data, so their exported ids are free and
// another owner's import keeps them.
func clear(t *testing.T, pool *pgxpool.Pool, owner uuid.UUID) {
	t.Helper()
	exec(t, pool, `DELETE FROM attachments WHERE owner_id = $1`, owner)
	exec(t, pool, `DELETE FROM notes WHERE owner_id = $1`, owner)
	exec(t, pool, `DELETE FROM reminders WHERE owner_id = $1`, owner)
	exec(t, pool, `DELETE FROM quests WHERE owner_id = $1`, owner)
	exec(t, pool, `DELETE FROM cards WHERE board_id IN (SELECT id FROM boards WHERE owner_id = $1)`, owner)
	exec(t, pool, `DELETE FROM boards WHERE owner_id = $1`, owner)
}

func call(t *testing.T, h http.Handler, method, path string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, bytes.NewReader(body)))
	return rec
}

func exportOf(t *testing.T, h http.Handler) []byte {
	t.Helper()
	rec := call(t, h, http.MethodGet, "/api/coreban/export", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("export: status = %d, body %s", rec.Code, rec.Body)
	}
	return rec.Body.Bytes()
}

func importInto(t *testing.T, h http.Handler, file []byte, query string) (int, export.Result) {
	t.Helper()
	rec := call(t, h, http.MethodPost, "/api/coreban/import"+query, file)
	var res export.Result
	if rec.Code == http.StatusOK || rec.Code == http.StatusUnprocessableEntity {
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode %s: %v", rec.Body, err)
		}
	}
	return rec.Code, res
}

func router(t *testing.T, owner uuid.UUID, b *attachment.Bucket, scopes ...string) http.Handler {
	t.Helper()
	s := testharness.Server(t, testharness.Identity{Owner: owner, Scopes: scopes, Timezone: "Asia/Manila"})
	if b != nil {
		s.UseAttachments(b, 0)
	}
	return s.Routes()
}

func TestKanbanPartValidatesAgainstItsSchema(t *testing.T) {
	pool := testharness.Postgres(t)
	owner := uuid.New()
	seed(t, pool, owner)
	file := exportOf(t, router(t, owner, nil))
	schema := partSchema(t)
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(inst); err != nil {
		t.Fatalf("export does not validate: %v\n%s", err, file)
	}
	var loose map[string]any
	_ = json.Unmarshal(file, &loose)
	loose["data"].(map[string]any)["notes"].([]any)[0].(map[string]any)["owner_id"] = owner.String()
	if schema.Validate(loose) == nil {
		t.Error("a stray owner_id validates")
	}
}

// partSchema is the kanban part's published JSON schema, compiled.
func partSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	raw, err := os.ReadFile("../../schemas/kanban.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(export.PartSchema, doc); err != nil {
		t.Fatal(err)
	}
	schema, err := c.Compile(export.PartSchema)
	if err != nil {
		t.Fatal(err)
	}
	return schema
}

// Importing your own export changes nothing: every row is already yours.
func TestKanbanReimportSkipsEverything(t *testing.T) {
	pool := testharness.Postgres(t)
	owner := uuid.New()
	seed(t, pool, owner)
	h := router(t, owner, nil, "coreban:write")
	file := exportOf(t, h)

	code, res := importInto(t, h, file, "")
	if code != http.StatusOK || res.Status != export.StatusImported {
		t.Fatalf("status %d, result %+v", code, res)
	}
	for entity, c := range res.Counts {
		if c.Created != 0 {
			t.Errorf("%s: created %d, want 0", entity, c.Created)
		}
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings for rows already here: %+v", res.Warnings)
	}
	if again := exportOf(t, h); !sameData(t, file, again) {
		t.Errorf("data changed:\n%s\n%s", file, again)
	}
}

// Into an owner without the data, the same rows come back with the same
// ids. Reminders carry on from now and never send for the past; a reply
// finds its quote; a budget record is still linked by id; an attachment
// whose file isn't in storage is left out with its photo-only note.
func TestKanbanImportIntoAnEmptyOwner(t *testing.T) {
	pool := testharness.Postgres(t)
	source, target := uuid.New(), uuid.New()
	s := seed(t, pool, source)
	file := exportOf(t, router(t, source, nil))
	clear(t, pool, source)

	before := time.Now()
	code, res := importInto(t, router(t, target, nil, "coreban:write"), file, "")
	if code != http.StatusOK || res.Status != export.StatusImported {
		t.Fatalf("status %d, result %+v", code, res)
	}
	want := map[string]export.Count{"boards": {Created: 1}, "columns": {Created: 2}, "labels": {Created: 1},
		"cards": {Created: 1}, "templates": {Created: 1}, "reminders": {Created: 3}, "notes": {Created: 4, Skipped: 1}, "attachments": {Skipped: 1}}
	for entity, c := range want {
		if *res.Counts[entity] != c {
			t.Errorf("%s = %+v, want %+v", entity, *res.Counts[entity], c)
		}
	}
	if len(res.Warnings) != 2 {
		t.Errorf("warnings = %+v, want the attachment and its note", res.Warnings)
	}

	ctx := context.Background()
	var owner uuid.UUID
	var label uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT b.owner_id, cl.label_id FROM cards k JOIN boards b ON b.id = k.board_id
		JOIN card_labels cl ON cl.card_id = k.id WHERE k.id = $1`, s.card).Scan(&owner, &label); err != nil {
		t.Fatalf("card: %v", err)
	}
	var tplColumn uuid.UUID
	var tplReminders string
	if err := pool.QueryRow(ctx, `SELECT column_id, reminders::text FROM card_templates t JOIN boards b ON b.id = t.board_id
		WHERE b.owner_id = $1`, target).Scan(&tplColumn, &tplReminders); err != nil {
		t.Fatalf("template: %v", err)
	}
	if tplColumn != s.todo || tplReminders != `[{"minutes": 60}, {"days": 1, "time": "09:00"}]` {
		t.Errorf("template column %s reminders %s", tplColumn, tplReminders)
	}
	if owner != target || label != s.label {
		t.Errorf("card owner %s label %s", owner, label)
	}

	var next *time.Time
	if err := pool.QueryRow(ctx, `SELECT next_fire_at FROM reminders WHERE id = $1`, s.daily).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if next == nil || next.Before(before) {
		t.Errorf("daily next = %v, want after %v", next, before)
	}
	if err := pool.QueryRow(ctx, `SELECT next_fire_at FROM reminders WHERE id = $1`, s.past).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if next != nil {
		t.Errorf("a one-off already sent fires again at %v", next)
	}
	if err := pool.QueryRow(ctx, `SELECT next_fire_at FROM reminders WHERE id = $1`, s.once).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if next == nil || !next.After(before) {
		t.Errorf("future one-off next = %v", next)
	}

	var replyTo, record, cardID uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT reply_to_id FROM notes WHERE id = $1`, s.reply).Scan(&replyTo); err != nil || replyTo != s.text {
		t.Errorf("reply_to = %s (%v), want %s", replyTo, err, s.text)
	}
	if err := pool.QueryRow(ctx, `SELECT record_id FROM notes WHERE id = $1`, s.budgetNote).Scan(&record); err != nil || record != s.record {
		t.Errorf("record = %s (%v), want %s", record, err, s.record)
	}
	if err := pool.QueryRow(ctx, `SELECT card_id FROM notes WHERE id = $1`, s.cardNote).Scan(&cardID); err != nil || cardID != s.card {
		t.Errorf("card link = %s (%v), want %s", cardID, err, s.card)
	}
	// A pin travels with its note; a note without one stays unpinned.
	var pinnedAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT pinned_at FROM notes WHERE id = $1`, s.text).Scan(&pinnedAt); err != nil ||
		pinnedAt == nil || !pinnedAt.Equal(time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)) {
		t.Errorf("pinned_at = %v (%v), want 2026-11-20T08:00:00Z", pinnedAt, err)
	}
	if err := pool.QueryRow(ctx, `SELECT pinned_at FROM notes WHERE id = $1`, s.reply).Scan(&pinnedAt); err != nil || pinnedAt != nil {
		t.Errorf("unpinned reply's pinned_at = %v (%v), want null", pinnedAt, err)
	}
	// So does being a page.
	var pageMadeAt *time.Time
	if err := pool.QueryRow(ctx, `SELECT page_made_at FROM notes WHERE id = $1`, s.text).Scan(&pageMadeAt); err != nil ||
		pageMadeAt == nil || !pageMadeAt.Equal(time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("page_made_at = %v (%v), want 2026-11-21T09:00:00Z", pageMadeAt, err)
	}
	var photoNotes int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM notes WHERE id = $1`, s.photoNt).Scan(&photoNotes)
	if photoNotes != 0 {
		t.Error("a photo-only note without its file was imported")
	}
}

// An attachment whose file is in storage under the owner comes back.
func TestKanbanImportKeepsAttachmentsWhoseFilesAreThere(t *testing.T) {
	pool := testharness.Postgres(t)
	b := testharness.Bucket(t)
	owner := uuid.New()
	s := seed(t, pool, owner)
	link, err := b.UploadLink(context.Background(), attachment.Key(owner, s.photo), "image/webp", 4)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(link.Method, link.URL, bytes.NewReader([]byte{1, 2, 3, 4}))
	for k, v := range link.Headers {
		req.Header.Set(k, v)
	}
	if res, err := http.DefaultClient.Do(req); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("upload: %v %v", res, err)
	}

	h := router(t, owner, b, "coreban:write")
	file := exportOf(t, h)
	// Losing the database but not the bucket: the notes go, and so does
	// the queue that would have deleted the file.
	clear(t, pool, owner)
	exec(t, pool, `DELETE FROM attachment_deletions WHERE owner_id = $1`, owner)

	code, res := importInto(t, h, file, "")
	if code != http.StatusOK || *res.Counts["attachments"] != (export.Count{Created: 1}) || len(res.Warnings) != 0 {
		t.Fatalf("status %d, result %+v", code, res)
	}
}

// A file from another account is copied: the source keeps its rows, and the
// target gets them under ids derived for it, every link following, the
// budget record's included. Importing it again, even after the source has
// deleted everything, adds nothing.
func TestKanbanImportCopiesAnotherAccountsFile(t *testing.T) {
	pool := testharness.Postgres(t)
	ctx := context.Background()
	source, target := uuid.New(), uuid.New()
	s := seed(t, pool, source)
	// Snapshots as the trigger and the web save them: with the account in.
	category := uuid.New()
	exec(t, pool, `UPDATE notes SET snapshot = jsonb_build_object('owner_id', $2::uuid, 'id', $3::uuid, 'board_id', $4::uuid,
		'column_id', $5::uuid, 'title', 'Fix the NAS') WHERE id = $1`, s.cardNote, source, s.card, s.board, s.todo)
	exec(t, pool, `UPDATE notes SET snapshot = jsonb_build_object('user_id', $2::uuid, 'id', $3::uuid, 'category_id', $4::uuid,
		'description', 'coffee') WHERE id = $1`, s.budgetNote, source, s.record, category)
	file := exportOf(t, router(t, source, nil))
	if bytes.Contains(file, []byte(source.String())) {
		t.Fatalf("the export names its account: %s", file)
	}
	h := router(t, target, nil, "coreban:write")

	code, res := importInto(t, h, file, "")
	if code != http.StatusOK || res.Status != export.StatusImported {
		t.Fatalf("status %d, result %+v", code, res)
	}
	want := map[string]export.Count{"boards": {Created: 1}, "columns": {Created: 2}, "labels": {Created: 1},
		"cards": {Created: 1}, "templates": {Created: 1}, "reminders": {Created: 3}, "notes": {Created: 4, Skipped: 1}, "attachments": {Skipped: 1}}
	for entity, c := range want {
		if *res.Counts[entity] != c {
			t.Errorf("%s = %+v, want %+v", entity, *res.Counts[entity], c)
		}
	}

	var n int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM boards WHERE owner_id = $1 AND id = $2`, source, s.board).Scan(&n)
	if n != 1 {
		t.Error("the source lost its board")
	}

	d := func(id uuid.UUID) uuid.UUID { return export.DeriveID(target, id) }
	var owner, column, label uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT b.owner_id, k.column_id, cl.label_id FROM cards k JOIN boards b ON b.id = k.board_id
		JOIN card_labels cl ON cl.card_id = k.id WHERE k.id = $1`, d(s.card)).Scan(&owner, &column, &label); err != nil {
		t.Fatalf("copied card: %v", err)
	}
	if owner != target || column != d(s.todo) || label != d(s.label) {
		t.Errorf("card owner %s column %s label %s", owner, column, label)
	}
	var reminderCard, replyTo, record, cardLink uuid.UUID
	checks := []struct {
		sql  string
		id   uuid.UUID
		into *uuid.UUID
		want uuid.UUID
	}{
		{`SELECT card_id FROM reminders WHERE id = $1`, d(s.once), &reminderCard, d(s.card)},
		{`SELECT reply_to_id FROM notes WHERE id = $1`, d(s.reply), &replyTo, d(s.text)},
		{`SELECT record_id FROM notes WHERE id = $1`, d(s.budgetNote), &record, d(s.record)},
		{`SELECT card_id FROM notes WHERE id = $1`, d(s.cardNote), &cardLink, d(s.card)},
	}
	for _, c := range checks {
		if err := pool.QueryRow(ctx, c.sql, c.id).Scan(c.into); err != nil || *c.into != c.want {
			t.Errorf("%s: %s (%v), want %s", c.sql, *c.into, err, c.want)
		}
	}

	snapshot := func(note uuid.UUID) map[string]string {
		var m map[string]string
		if err := pool.QueryRow(ctx, `SELECT snapshot FROM notes WHERE id = $1`, d(note)).Scan(&m); err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		return m
	}
	if got, want := snapshot(s.cardNote), map[string]string{"id": d(s.card).String(), "board_id": d(s.board).String(),
		"column_id": d(s.todo).String(), "title": "Fix the NAS"}; !maps.Equal(got, want) {
		t.Errorf("card snapshot = %v, want %v", got, want)
	}
	if got, want := snapshot(s.budgetNote), map[string]string{"id": d(s.record).String(), "category_id": category.String(),
		"description": "coffee"}; !maps.Equal(got, want) {
		t.Errorf("budget snapshot = %v, want %v", got, want)
	}

	for _, cleared := range []bool{false, true} {
		if cleared {
			clear(t, pool, source)
		}
		code, again := importInto(t, h, file, "")
		if code != http.StatusOK {
			t.Fatalf("again: status %d, result %+v", code, again)
		}
		for entity, c := range again.Counts {
			if c.Created != 0 {
				t.Errorf("again (source cleared: %v): %s created %d", cleared, entity, c.Created)
			}
		}
	}
}

func TestKanbanImportRefusals(t *testing.T) {
	pool := testharness.Postgres(t)

	t.Run("a dry run writes nothing", func(t *testing.T) {
		source, target := uuid.New(), uuid.New()
		seed(t, pool, source)
		file := exportOf(t, router(t, source, nil))
		clear(t, pool, source)
		h := router(t, target, nil, "coreban:write")
		code, dry := importInto(t, h, file, "?dry_run=true")
		if code != http.StatusOK || !dry.DryRun || dry.Counts["boards"].Created != 1 {
			t.Fatalf("status %d, result %+v", code, dry)
		}
		var n int
		_ = pool.QueryRow(context.Background(), `SELECT count(*) FROM notes WHERE owner_id = $1`, target).Scan(&n)
		if n != 0 {
			t.Errorf("%d notes written", n)
		}
		_, real := importInto(t, h, file, "")
		if real.Counts["notes"].Created != dry.Counts["notes"].Created {
			t.Errorf("dry %+v, real %+v", dry.Counts, real.Counts)
		}
	})

	t.Run("the demo guest can't import", func(t *testing.T) {
		owner := uuid.New()
		code, _ := importInto(t, router(t, owner, nil, "guest"), []byte(`{"format":"coregateway.kanban","version":1,"data":{}}`), "")
		if code != http.StatusForbidden {
			t.Fatalf("status %d", code)
		}
	})

	t.Run("files it can't read are 400s", func(t *testing.T) {
		h := router(t, uuid.New(), nil, "coreban:write")
		for _, body := range []string{`nope`, `{"format":"coregateway.budget","version":1}`, `{"format":"coregateway.kanban","version":2,"data":{}}`} {
			if code, _ := importInto(t, h, []byte(body), ""); code != http.StatusBadRequest {
				t.Errorf("%s: status %d", body, code)
			}
		}
	})

	t.Run("a note only an admin's Feed may hold fails anyone else's part", func(t *testing.T) {
		file := []byte(`{"format":"coregateway.kanban","version":1,"data":{"notes":[{"id":"` + uuid.NewString() +
			`","body":"` + strings.Repeat("a", 4001) + `","posted_at":"2026-12-01T00:00:00Z"}]}}`)
		code, res := importInto(t, router(t, uuid.New(), nil, "coreban:write"), file, "")
		if code != http.StatusUnprocessableEntity || res.Errors[0].Entity != "note" {
			t.Errorf("a user's: status %d, result %+v", code, res)
		}
		if code, res := importInto(t, router(t, uuid.New(), nil, "admin"), file, ""); code != http.StatusOK || res.Counts["notes"].Created != 1 {
			t.Errorf("an admin's: status %d, result %+v", code, res)
		}
	})

	t.Run("more reminders than the cap fails the part", func(t *testing.T) {
		source, target := uuid.New(), uuid.New()
		seed(t, pool, source)
		file := exportOf(t, router(t, source, nil))
		clear(t, pool, source)
		s := testharness.Server(t, testharness.Identity{Owner: target, Scopes: []string{"coreban:write"}})
		s.Reminders.Cap = 2
		code, res := importInto(t, s.Routes(), file, "")
		if code != http.StatusUnprocessableEntity || res.Errors[0].Entity != "reminder" {
			t.Fatalf("status %d, result %+v", code, res)
		}
	})
}

// sameData compares two exports' data, ignoring when each was made.
func sameData(t *testing.T, a, b []byte) bool {
	t.Helper()
	var x, y struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return bytes.Equal(x.Data, y.Data)
}

// A file exported before snapshots were cleaned comes in without the
// account its snapshots named.
func TestKanbanImportCleansOlderSnapshots(t *testing.T) {
	pool := testharness.Postgres(t)
	source, target := uuid.New(), uuid.New()
	s := seed(t, pool, source)
	file := exportOf(t, router(t, source, nil))
	clear(t, pool, source)

	var part map[string]any
	if err := json.Unmarshal(file, &part); err != nil {
		t.Fatal(err)
	}
	for _, n := range part["data"].(map[string]any)["notes"].([]any) {
		if note := n.(map[string]any); note["id"] == s.cardNote.String() {
			note["snapshot"] = map[string]any{"owner_id": source.String(), "id": s.card.String(), "title": "Fix the NAS"}
		}
	}
	old, _ := json.Marshal(part)
	if code, res := importInto(t, router(t, target, nil, "coreban:write"), old, ""); code != http.StatusOK {
		t.Fatalf("status %d, result %+v", code, res)
	}
	var m map[string]string
	if err := pool.QueryRow(context.Background(), `SELECT snapshot FROM notes WHERE id = $1`, s.cardNote).Scan(&m); err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"id": s.card.String(), "title": "Fix the NAS"}; !maps.Equal(m, want) {
		t.Errorf("snapshot = %v, want %v", m, want)
	}
}
