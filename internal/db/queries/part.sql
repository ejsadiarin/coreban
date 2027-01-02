-- The kanban part of an export (coregateway ADR-0008). Import keeps each
-- row's id, or gives every row one derived from the owner when the file is
-- another account's: a row the owner already has is skipped (ON CONFLICT
-- DO NOTHING).

-- name: PartBoards :many
SELECT * FROM boards WHERE owner_id = $1 ORDER BY created_at, id;

-- name: PartColumns :many
SELECT c.* FROM columns c JOIN boards b ON b.id = c.board_id
WHERE b.owner_id = $1 ORDER BY c.board_id, c.position, c.id;

-- name: PartLabels :many
SELECT l.* FROM labels l JOIN boards b ON b.id = l.board_id
WHERE b.owner_id = $1 ORDER BY l.board_id, l.created_at, l.id;

-- name: PartCards :many
SELECT k.* FROM cards k JOIN boards b ON b.id = k.board_id
WHERE b.owner_id = $1 ORDER BY k.board_id, k.column_id, k.position, k.id;

-- name: PartBoardWeeks :many
-- The weeks with a goal or retro note on the owner's boards.
SELECT w.board_id, w.week, w.goal, w.retro FROM board_weeks w JOIN boards b ON b.id = w.board_id
WHERE b.owner_id = $1 AND (w.goal IS NOT NULL OR w.retro IS NOT NULL) ORDER BY w.board_id, w.week;

-- name: PartTemplates :many
SELECT t.* FROM card_templates t JOIN boards b ON b.id = t.board_id
WHERE b.owner_id = $1 ORDER BY t.board_id, t.created_at, t.id;

-- name: PartTemplateLabels :many
SELECT tl.template_id, tl.label_id FROM card_template_labels tl
JOIN card_templates t ON t.id = tl.template_id JOIN boards b ON b.id = t.board_id
WHERE b.owner_id = $1 ORDER BY tl.template_id, tl.label_id;

-- name: PartCardLabels :many
SELECT cl.card_id, cl.label_id FROM card_labels cl
JOIN cards k ON k.id = cl.card_id JOIN boards b ON b.id = k.board_id
WHERE b.owner_id = $1 ORDER BY cl.card_id, cl.label_id;

-- name: PartReminders :many
SELECT * FROM reminders WHERE owner_id = $1 ORDER BY created_at, id;

-- name: PartNotes :many
SELECT * FROM notes WHERE owner_id = $1 ORDER BY seq;

-- Only attachments posted on a note: an upload still in flight isn't data.
-- name: PartAttachments :many
SELECT * FROM attachments WHERE owner_id = $1 AND note_id IS NOT NULL ORDER BY note_id, position;

-- Ids in the file that belong to someone other than the importing owner.
-- name: PartForeignIDs :many
SELECT b.id, 'board'::text AS entity FROM boards b
WHERE b.id = ANY(sqlc.arg(board_ids)::uuid[]) AND b.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT c.id, 'column'::text FROM columns c JOIN boards b ON b.id = c.board_id
WHERE c.id = ANY(sqlc.arg(column_ids)::uuid[]) AND b.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT l.id, 'label'::text FROM labels l JOIN boards b ON b.id = l.board_id
WHERE l.id = ANY(sqlc.arg(label_ids)::uuid[]) AND b.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT k.id, 'card'::text FROM cards k JOIN boards b ON b.id = k.board_id
WHERE k.id = ANY(sqlc.arg(card_ids)::uuid[]) AND b.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT t.id, 'template'::text FROM card_templates t JOIN boards b ON b.id = t.board_id
WHERE t.id = ANY(sqlc.arg(template_ids)::uuid[]) AND b.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT r.id, 'reminder'::text FROM reminders r
WHERE r.id = ANY(sqlc.arg(reminder_ids)::uuid[]) AND r.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT n.id, 'note'::text FROM notes n
WHERE n.id = ANY(sqlc.arg(note_ids)::uuid[]) AND n.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT a.id, 'attachment'::text FROM attachments a
WHERE a.id = ANY(sqlc.arg(attachment_ids)::uuid[]) AND a.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT f.id, 'calendar'::text FROM calendar_feeds f
WHERE f.id = ANY(sqlc.arg(calendar_ids)::uuid[]) AND f.owner_id <> sqlc.arg(owner_id)::uuid
UNION ALL
SELECT q.id, 'quest'::text FROM quests q
WHERE q.id = ANY(sqlc.arg(quest_ids)::uuid[]) AND q.owner_id <> sqlc.arg(owner_id)::uuid;

-- Which of these ids the owner already has, of any kind.
-- name: PartOwnIDs :many
SELECT b.id FROM boards b WHERE b.id = ANY(sqlc.arg(ids)::uuid[]) AND b.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT c.id FROM columns c JOIN boards b ON b.id = c.board_id
WHERE c.id = ANY(sqlc.arg(ids)::uuid[]) AND b.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT l.id FROM labels l JOIN boards b ON b.id = l.board_id
WHERE l.id = ANY(sqlc.arg(ids)::uuid[]) AND b.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT k.id FROM cards k JOIN boards b ON b.id = k.board_id
WHERE k.id = ANY(sqlc.arg(ids)::uuid[]) AND b.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT t.id FROM card_templates t JOIN boards b ON b.id = t.board_id
WHERE t.id = ANY(sqlc.arg(ids)::uuid[]) AND b.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT r.id FROM reminders r WHERE r.id = ANY(sqlc.arg(ids)::uuid[]) AND r.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT n.id FROM notes n WHERE n.id = ANY(sqlc.arg(ids)::uuid[]) AND n.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT a.id FROM attachments a WHERE a.id = ANY(sqlc.arg(ids)::uuid[]) AND a.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT f.id FROM calendar_feeds f WHERE f.id = ANY(sqlc.arg(ids)::uuid[]) AND f.owner_id = sqlc.arg(owner_id)::uuid
UNION ALL
SELECT q.id FROM quests q WHERE q.id = ANY(sqlc.arg(ids)::uuid[]) AND q.owner_id = sqlc.arg(owner_id)::uuid;

-- name: PartImportBoard :execrows
INSERT INTO boards (id, owner_id, name, cadence, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(name), sqlc.arg(cadence),
        COALESCE(sqlc.narg(created_at)::timestamptz, now()), COALESCE(sqlc.narg(updated_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- name: PartColumnExists :one
SELECT EXISTS (SELECT 1 FROM columns WHERE id = $1)::boolean;

-- The next free position on a board, for a column added to one the owner
-- already has.
-- name: PartNextColumnPosition :one
SELECT (COALESCE(max(position), -1) + 1)::double precision FROM columns WHERE board_id = $1;

-- name: PartImportColumn :execrows
INSERT INTO columns (id, board_id, name, status, position, created_at)
VALUES (sqlc.arg(id), sqlc.arg(board_id), sqlc.arg(name), sqlc.arg(status), sqlc.arg(position),
        COALESCE(sqlc.narg(created_at)::timestamptz, now()))
ON CONFLICT (id) DO NOTHING;

-- A board's label of this name, ignoring case.
-- name: PartLabelByName :one
SELECT id FROM labels WHERE board_id = $1 AND lower(name) = lower(sqlc.arg(name)::text);

-- name: PartImportLabel :execrows
INSERT INTO labels (id, board_id, name, color, created_at)
VALUES (sqlc.arg(id), sqlc.arg(board_id), sqlc.arg(name), sqlc.narg(color), COALESCE(sqlc.narg(created_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- name: PartImportCard :execrows
-- A card that was planned (or sent to the Backlog) carries a "week" edit
-- time, so switching its board to weekly won't plan it again (ADR-0008).
INSERT INTO cards (id, board_id, column_id, title, description, position, due_date, due_at, due_start, archived_at,
                   week, weeks, slipped, field_edited_at, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(board_id), sqlc.arg(column_id), sqlc.arg(title), sqlc.arg(description),
        sqlc.arg(position), sqlc.narg(due_date), sqlc.narg(due_at), sqlc.narg(due_start), sqlc.narg(archived_at),
        sqlc.narg(week), sqlc.arg(weeks)::date[], sqlc.arg(slipped)::date[], sqlc.arg(field_edited_at),
        COALESCE(sqlc.narg(created_at)::timestamptz, now()), COALESCE(sqlc.narg(updated_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- name: PartImportBoardWeek :execrows
INSERT INTO board_weeks (board_id, week, goal, retro)
VALUES (sqlc.arg(board_id), sqlc.arg(week), sqlc.narg(goal), sqlc.narg(retro))
ON CONFLICT DO NOTHING;

-- name: PartImportTemplate :execrows
INSERT INTO card_templates (id, board_id, name, title, description, column_id, reminders, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(board_id), sqlc.arg(name), sqlc.arg(title), sqlc.arg(description),
        sqlc.narg(column_id), sqlc.arg(reminders),
        COALESCE(sqlc.narg(created_at)::timestamptz, now()), COALESCE(sqlc.narg(updated_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- name: PartImportTemplateLabel :exec
INSERT INTO card_template_labels (template_id, label_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: PartImportCardParent :exec
-- After the board's cards are in (coreban#72): the card sits under its
-- parent when the parent is on the same board and the link closes no
-- cycle (coreban#73); otherwise it stays a plain card.
WITH RECURSIVE up(id, parent_id) AS (
    SELECT p.id, p.parent_id FROM cards p WHERE p.id = sqlc.arg(parent_id)
    UNION
    SELECT c.id, c.parent_id FROM cards c JOIN up ON c.id = up.parent_id
)
UPDATE cards k
SET parent_id = sqlc.arg(parent_id)
WHERE k.id = sqlc.arg(id) AND k.parent_id IS NULL AND k.id <> sqlc.arg(parent_id)
  AND EXISTS (SELECT 1 FROM cards p WHERE p.id = sqlc.arg(parent_id) AND p.board_id = k.board_id)
  AND k.id NOT IN (SELECT up.id FROM up);

-- name: PartImportCardLabel :exec
INSERT INTO card_labels (card_id, label_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: PartImportReminder :execrows
INSERT INTO reminders (id, owner_id, message, starts_at, rrule, local_start, next_fire_at, next_tz, card_id,
                       last_delivery_at, last_delivery_late, created_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(message), sqlc.narg(starts_at), sqlc.narg(rrule),
        sqlc.narg(local_start), sqlc.narg(next_fire_at), sqlc.narg(next_tz), sqlc.narg(card_id),
        sqlc.narg(last_delivery_at), sqlc.arg(last_delivery_late), COALESCE(sqlc.narg(created_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- name: PartCountReminders :one
SELECT count(*) FROM reminders WHERE owner_id = $1;

-- Which of these ids are the owner's own reminders, cards and notes, for
-- links that must point at something that exists.
-- name: PartOwnedReminders :many
SELECT id FROM reminders WHERE owner_id = sqlc.arg(owner_id) AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: PartOwnedCards :many
SELECT k.id FROM cards k JOIN boards b ON b.id = k.board_id
WHERE b.owner_id = sqlc.arg(owner_id) AND k.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: PartOwnedNotes :many
SELECT id FROM notes WHERE owner_id = sqlc.arg(owner_id) AND id = ANY(sqlc.arg(ids)::uuid[]);

-- name: PartImportNote :execrows
INSERT INTO notes (id, owner_id, body, archived_at, pinned_at, page_made_at, link_kind, reminder_id, card_id, snapshot, archived_card,
                   record_id, attachment_count, posted_at, origin, is_reply, front, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.narg(body), sqlc.narg(archived_at), sqlc.narg(pinned_at), sqlc.narg(page_made_at), sqlc.narg(link_kind),
        sqlc.narg(reminder_id), sqlc.narg(card_id), sqlc.narg(snapshot), sqlc.arg(archived_card),
        sqlc.narg(record_id), sqlc.arg(attachment_count), COALESCE(sqlc.narg(posted_at)::timestamptz, now()),
        sqlc.arg(origin), sqlc.arg(is_reply), sqlc.arg(front),
        COALESCE(sqlc.narg(created_at)::timestamptz, now()), COALESCE(sqlc.narg(updated_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- name: PartSetReplyTo :exec
UPDATE notes SET reply_to_id = sqlc.arg(reply_to_id) WHERE id = sqlc.arg(id) AND owner_id = sqlc.arg(owner_id);

-- name: PartImportAttachment :execrows
INSERT INTO attachments (id, owner_id, note_id, position, kind, content_type, size_bytes, width, height,
                         poster_bytes, name, created_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(note_id), sqlc.arg(position), sqlc.arg(kind),
        sqlc.arg(content_type), sqlc.arg(size_bytes), sqlc.narg(width), sqlc.narg(height), sqlc.narg(poster_bytes),
        sqlc.narg(name), COALESCE(sqlc.narg(created_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- One of the owner's posted attachments, for its file in a full export.
-- name: PartAttachment :one
SELECT * FROM attachments WHERE id = $1 AND owner_id = $2 AND note_id IS NOT NULL;

-- Which of these files are queued for deletion: a restore can't keep one.
-- name: PartQueuedKeys :many
SELECT key FROM attachment_deletions WHERE key = ANY(sqlc.arg(keys)::text[]);

-- An import queues each file it uploads before uploading it, in its own
-- transaction, leased so the cleaner leaves it alone until lease_until.
-- The import's own transaction takes the files back off the queue, so they
-- stay only if it commits; otherwise the cleaner deletes them.
-- name: PartQueueUpload :exec
INSERT INTO attachment_deletions (key, owner_id, size_bytes, next_attempt_at)
VALUES (sqlc.arg(key), sqlc.arg(owner_id), sqlc.arg(size_bytes), sqlc.arg(lease_until))
ON CONFLICT (key) DO UPDATE SET next_attempt_at = EXCLUDED.next_attempt_at, size_bytes = EXCLUDED.size_bytes;

-- name: PartKeepUploads :execrows
DELETE FROM attachment_deletions WHERE key = ANY(sqlc.arg(keys)::text[]);

-- Calendar feeds go in an encrypted export only, with their secret
-- addresses (coreban#59, coregateway ADR-0008).
-- name: PartCalendarFeeds :many
SELECT id, name, color, address, shown, created_at FROM calendar_feeds
WHERE owner_id = $1 ORDER BY created_at, id;

-- A feed is due for a fetch at once (next_sync_at's default).
-- name: PartImportCalendarFeed :execrows
INSERT INTO calendar_feeds (id, owner_id, name, color, address, shown, created_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(name), sqlc.narg(color), sqlc.arg(address), sqlc.arg(shown),
        COALESCE(sqlc.narg(created_at)::timestamptz, now()))
ON CONFLICT DO NOTHING;

-- name: PartCountCalendarFeeds :one
SELECT count(*) FROM calendar_feeds WHERE owner_id = $1;

-- name: PartQuests :many
SELECT * FROM quests WHERE owner_id = $1 ORDER BY position, created_at, id;

-- name: PartQuestDays :many
SELECT d.quest_id, d.day, d.progress, d.goal, d.edited_at, d.parts
FROM quest_days d JOIN quests q ON q.id = d.quest_id
WHERE q.owner_id = $1 ORDER BY d.quest_id, d.day;

-- name: PartImportQuest :execrows
INSERT INTO quests (id, owner_id, title, detail, area, kind, days, goal, unit, step, position,
                    starts_on, settled_through, archived_at, created_at, updated_at, parts)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(title), sqlc.arg(detail), sqlc.arg(area), sqlc.arg(kind),
        sqlc.arg(days), sqlc.arg(goal), sqlc.arg(unit), sqlc.arg(step), sqlc.arg(position), sqlc.arg(starts_on),
        sqlc.arg(settled_through), sqlc.narg(archived_at), COALESCE(sqlc.narg(created_at)::timestamptz, now()),
        COALESCE(sqlc.narg(updated_at)::timestamptz, now()), sqlc.arg(parts))
ON CONFLICT DO NOTHING;

-- name: PartImportQuestDay :execrows
INSERT INTO quest_days (quest_id, day, progress, goal, edited_at, parts)
VALUES ($1, $2, $3, $4, COALESCE(sqlc.narg(edited_at)::timestamptz, 'epoch'), sqlc.arg(parts))
ON CONFLICT DO NOTHING;

-- name: PartCountQuests :one
SELECT count(*) FROM quests WHERE owner_id = $1;
