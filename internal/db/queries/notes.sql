-- Every note statement is scoped by owner_id, so an owner can never read or
-- change another owner's note.

-- name: CreateNote :one
-- A plain note: text, attachments (counted here, attached by
-- AttachToNote in the same transaction), or both. A reply names the note
-- it answers in reply_to_id, which the caller has locked as one of the
-- owner's live notes (LockReplyTarget). posted_at is when the web says it
-- was written, capped at now; NULL is now. An id already taken inserts
-- nothing (no rows): the caller reads it back scoped to the owner.
INSERT INTO notes (id, owner_id, body, attachment_count, reply_to_id, is_reply, posted_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.narg(body), sqlc.arg(attachment_count),
        sqlc.narg(reply_to_id)::uuid, sqlc.narg(reply_to_id)::uuid IS NOT NULL,
        LEAST(sqlc.narg(posted_at)::timestamptz, now()))
ON CONFLICT (id) DO NOTHING
RETURNING *;

-- name: LockReplyTarget :one
-- The owner's note a reply answers, held until the reply is in so it
-- can't be deleted meanwhile; reports whether it is archived.
SELECT archived_at IS NOT NULL AS archived
FROM notes
WHERE id = $1 AND owner_id = $2
FOR SHARE;

-- name: GetNote :one
SELECT *
FROM notes
WHERE id = $1 AND owner_id = $2;

-- name: ListQuotedNotes :many
-- The owner's notes among ids, archived or not: the notes replies quote.
SELECT *
FROM notes
WHERE owner_id = $1 AND id = ANY(@ids::uuid[]);

-- name: ListNotes :many
-- One page of the feed going back in time: the newest notes placed before
-- the cursor (posted_at, then seq), newest first. scope narrows it to
-- 'budget' (expense and income notes) or 'notes' (everything else),
-- only_pinned to pinned notes (coreban#50), and only_pages to pages
-- (coreban#52).
-- Archived notes are left out unless with_archived. The
-- caller asks for one more than it shows to learn whether an older page
-- exists.
SELECT *
FROM notes
WHERE owner_id = sqlc.arg(owner_id)
  AND (sqlc.narg(before_posted_at)::timestamptz IS NULL
       OR (posted_at, seq) < (sqlc.narg(before_posted_at)::timestamptz, sqlc.narg(before_seq)::bigint))
  AND (sqlc.narg(scope)::text IS NULL
       OR (sqlc.narg(scope)::text = 'budget') = COALESCE(link_kind IN ('expense', 'income'), false))
  AND (sqlc.arg(with_archived)::boolean OR archived_at IS NULL)
  AND (NOT sqlc.arg(only_pinned)::boolean OR pinned_at IS NOT NULL)
  AND (NOT sqlc.arg(only_pages)::boolean OR page_made_at IS NOT NULL)
ORDER BY posted_at DESC, seq DESC
LIMIT sqlc.arg(row_limit);

-- name: SearchNotes :many
-- One page of the notes matching a search, going back in time like
-- ListNotes (same cursor, scope, with_archived, only_pinned and only_pages). A note matches when
-- every one of words is in what it shows here, whatever its case, or when
-- it links one of the budget records named (equal-length record_kinds and
-- record_ids): the web matches those live, in corefinance. What a note
-- shows is its text, its reminder's message, or its card's title, board
-- and column; a deleted record's come from the snapshot. amounts[i] is
-- words[i] as digits, or '' when it isn't a number: it matches a snapshot's
-- amount, without commas. strpos, unlike LIKE, has no wildcards. A
-- snapshot's notes lose the marker the web hides (cleanNotes).
SELECT n.*
FROM notes n
LEFT JOIN note_reminders r ON r.id = n.reminder_id AND r.owner_id = n.owner_id
LEFT JOIN note_cards c ON c.id = n.card_id AND c.owner_id = n.owner_id
CROSS JOIN LATERAL (
    SELECT lower(concat_ws(E'\n',
               n.body, r.message, c.title, c.board_name, c.column_name,
               CASE WHEN n.link_kind = 'reminder' THEN n.snapshot->>'message' END,
               CASE WHEN n.link_kind = 'card' THEN
                   concat_ws(E'\n', n.snapshot->>'title', n.snapshot->>'board_name', n.snapshot->>'column_name') END,
               CASE WHEN n.record_id IS NOT NULL THEN
                   concat_ws(E'\n', n.snapshot->>'description',
                       regexp_replace(n.snapshot->>'notes', '\[backfill:[^\]]*\]|\mdump L\d+\M', '', 'g')) END)) AS shown,
           CASE WHEN n.record_id IS NOT NULL AND n.snapshot->>'amount' ~ '^\d{1,15}(\.\d{1,15})?$'
                THEN round((n.snapshot->>'amount')::numeric, 2)::text ELSE '' END AS amount
) m
WHERE n.owner_id = sqlc.arg(owner_id)
  AND (sqlc.narg(before_posted_at)::timestamptz IS NULL
       OR (n.posted_at, n.seq) < (sqlc.narg(before_posted_at)::timestamptz, sqlc.narg(before_seq)::bigint))
  AND (sqlc.narg(scope)::text IS NULL
       OR (sqlc.narg(scope)::text = 'budget') = COALESCE(n.link_kind IN ('expense', 'income'), false))
  AND (sqlc.arg(with_archived)::boolean OR n.archived_at IS NULL)
  AND (NOT sqlc.arg(only_pinned)::boolean OR n.pinned_at IS NOT NULL)
  AND (NOT sqlc.arg(only_pages)::boolean OR n.page_made_at IS NOT NULL)
  AND ((n.link_kind, n.record_id) IN (
           SELECT unnest(sqlc.arg(record_kinds)::text[]), unnest(sqlc.arg(record_ids)::uuid[]))
       OR NOT EXISTS (
           SELECT 1
           FROM (SELECT unnest(sqlc.arg(words)::text[]) AS word, unnest(sqlc.arg(amounts)::text[]) AS amount) w
           WHERE strpos(m.shown, lower(w.word)) = 0
             AND (w.amount = '' OR strpos(m.amount, w.amount) = 0)))
ORDER BY n.posted_at DESC, n.seq DESC
LIMIT sqlc.arg(row_limit);

-- name: GetNoteForUpdate :one
SELECT *
FROM notes
WHERE id = $1 AND owner_id = $2
FOR UPDATE;

-- name: UpdateNote :one
-- The caller has merged the edit by field_edited_at under GetNoteForUpdate.
UPDATE notes
SET body = $3, archived_at = $4, archived_card = $5, field_edited_at = $6, pinned_at = $7, page_made_at = $8,
    front = $9, posted_at = $10, updated_at = now()
WHERE id = $1 AND owner_id = $2
RETURNING *;

-- name: DeleteNote :one
-- Returns how many attachments the note had: their files are now queued
-- for deletion.
DELETE FROM notes
WHERE id = $1 AND owner_id = $2
RETURNING attachment_count;

-- name: CreateLinkedNote :exec
-- A note for a record just captured from the Feed, at the end of the feed.
INSERT INTO notes (id, owner_id, link_kind, reminder_id, card_id)
VALUES ($1, $2, $3, $4, $5);

-- name: LinkNote :execrows
-- Converts one of the owner's live plain notes in place: it keeps its place
-- in the feed and drops its own text for the record's. A note with
-- attachments stays a plain note.
UPDATE notes
SET body = NULL, link_kind = $3, reminder_id = $4, card_id = $5, updated_at = now()
WHERE id = $1 AND owner_id = $2 AND link_kind IS NULL AND archived_at IS NULL AND attachment_count = 0;

-- name: ListNoteReminders :many
-- The owner's reminders among ids, as their notes show them.
SELECT id, message, starts_at, rrule, local_start, next_fire_at, next_tz,
       last_delivery_at, last_delivery_late, last_delivery_error,
       created_at, updated_at,
       card_id, card_board_id, card_title, card_completed, card_archived, send_late
FROM note_reminders
WHERE owner_id = $1 AND id = ANY(@ids::uuid[]);

-- name: ListNoteCards :many
-- The owner's cards among ids, as their notes show them.
SELECT id, board_id, board_name, column_id, column_name, status, title, archived_at
FROM note_cards
WHERE owner_id = $1 AND id = ANY(@ids::uuid[]);

-- name: ListNoteCardDetails :many
-- What a card's note shows beyond where it is: its due and description.
SELECT k.id, k.due_date, k.due_at, k.due_start, k.description
FROM cards k JOIN boards b ON b.id = k.board_id
WHERE b.owner_id = $1 AND k.id = ANY(@ids::uuid[]);

-- name: ListNoteCardLabels :many
-- The labels on the owner's cards among ids, each card's by name.
SELECT cl.card_id, l.id, l.name, l.color
FROM card_labels cl
JOIN labels l ON l.id = cl.label_id
JOIN boards b ON b.id = l.board_id
WHERE b.owner_id = $1 AND cl.card_id = ANY(@ids::uuid[])
ORDER BY cl.card_id, lower(l.name), l.id;

-- name: ArchiveLinkedCard :execrows
-- Archives a note's card along with the note, unless it already is.
UPDATE cards k
SET archived_at = now(), updated_at = now()
FROM boards b
WHERE k.id = $1 AND k.archived_at IS NULL AND b.id = k.board_id AND b.owner_id = $2;

-- name: DeleteLinkedReminder :exec
-- Deletes a note's reminder as the note is archived; the snapshot trigger
-- keeps its last state on the note.
DELETE FROM reminders WHERE id = $1 AND owner_id = $2;

-- name: CreateRecordNote :one
-- A note for an expense or income just captured from the Feed in
-- corefinance, at the end of the feed. record_id is not checked: coreban
-- can't call corefinance.
-- posted_at and an id already taken are as in CreateNote.
INSERT INTO notes (id, owner_id, link_kind, record_id, posted_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(link_kind), sqlc.arg(record_id),
        LEAST(sqlc.narg(posted_at)::timestamptz, now()))
ON CONFLICT (id) DO NOTHING
RETURNING *;

-- name: SaveRecordSnapshot :exec
-- Keeps what the web last showed of a cross-service record it found gone.
-- The first snapshot wins.
UPDATE notes
SET snapshot = $3, updated_at = now()
WHERE id = $1 AND owner_id = $2 AND record_id IS NOT NULL AND snapshot IS NULL;

-- name: SyncRecordNotes :many
-- Gives each budget record its note at posted_at, unless it has one, in
-- one statement. An existing note moves to posted_at only when its local
-- date (in tz) isn't posted_at's, which is the record's date, so it keeps
-- its time of day until the record is re-dated. One row per note created
-- or moved; inserted tells which. The records must be distinct.
INSERT INTO notes (id, owner_id, link_kind, record_id, posted_at, origin)
SELECT r.id, sqlc.arg(owner_id), r.kind, r.record_id, r.posted_at, 'budget'
FROM (
    -- Equal-length arrays unnest side by side, one row per record.
    SELECT unnest(sqlc.arg(ids)::uuid[]) AS id, unnest(sqlc.arg(kinds)::text[]) AS kind,
           unnest(sqlc.arg(record_ids)::uuid[]) AS record_id,
           unnest(sqlc.arg(posted_ats)::timestamptz[]) AS posted_at
) r
ON CONFLICT (owner_id, link_kind, record_id) WHERE record_id IS NOT NULL
DO UPDATE SET posted_at = EXCLUDED.posted_at, updated_at = now()
WHERE (notes.posted_at AT TIME ZONE sqlc.arg(tz)::text)::date
   <> (EXCLUDED.posted_at AT TIME ZONE sqlc.arg(tz)::text)::date
RETURNING (xmax = 0) AS inserted;

-- name: MoveTimedRecordNotes :execrows
-- Moves the note of each budget record that has a time of its own to
-- exactly that time (coreban#30), whoever posted the note. A note already
-- there is left alone, so a repeat sync changes nothing.
UPDATE notes n
SET posted_at = r.posted_at, updated_at = now()
FROM (
    SELECT unnest(sqlc.arg(kinds)::text[]) AS kind,
           unnest(sqlc.arg(record_ids)::uuid[]) AS record_id,
           unnest(sqlc.arg(posted_ats)::timestamptz[]) AS posted_at
) r
WHERE n.owner_id = sqlc.arg(owner_id)
  AND n.link_kind = r.kind AND n.record_id = r.record_id
  AND n.posted_at <> r.posted_at;

-- name: DeleteRecordNote :one
-- Deletes the note of a budget record, if the sync made it. Returns the
-- origin of the note found, so a note posted from the Feed can be told
-- apart: it is kept (ADR-0003).
WITH found AS (
    SELECT n.id, n.origin FROM notes n
    WHERE n.owner_id = $1 AND n.link_kind = $2 AND n.record_id = $3
), gone AS (
    DELETE FROM notes d USING found f
    WHERE d.id = f.id AND f.origin = 'budget'
)
SELECT origin FROM found;

-- name: ListNoteDays :many
-- The local dates (in tz) on which the owner has a note that isn't archived,
-- for notes posted from from_at up to (not including) before_at, in order.
SELECT DISTINCT (posted_at AT TIME ZONE sqlc.arg(tz)::text)::date AS day
FROM notes
WHERE owner_id = sqlc.arg(owner_id)
  AND archived_at IS NULL
  AND posted_at >= sqlc.arg(from_at)::timestamptz
  AND posted_at < sqlc.arg(before_at)::timestamptz
ORDER BY day;

-- name: CreatePageNote :one
-- A page made from a new file in the page vault (coreban#60): a plain
-- note that is a page from the start, so it may hold a page's length. The
-- worker picks the id and writes it into the file first; an id already
-- taken inserts nothing (no rows).
INSERT INTO notes (id, owner_id, body, attachment_count, page_made_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(body), 0, now())
ON CONFLICT (id) DO NOTHING
RETURNING *;

-- name: NoteOwner :one
-- Who holds a note, across owners: only the vault worker asks, to leave
-- alone a file naming another account's page.
SELECT owner_id FROM notes WHERE id = $1;

-- name: CreateConflictCopy :one
-- A note's conflict copy (coreban#61): a note of the same owner holding
-- the edit that didn't become its text, a page if the note is one. A
-- copy's id may be chosen so making it twice makes it once (no rows).
INSERT INTO notes (id, owner_id, body, attachment_count, page_made_at)
VALUES (sqlc.arg(id), sqlc.arg(owner_id), sqlc.arg(body), 0,
        CASE WHEN sqlc.arg(page)::boolean THEN now() END)
ON CONFLICT (id) DO NOTHING
RETURNING *;

-- name: AddNoteConflict :exec
INSERT INTO note_conflicts (copy_id, of_id, owner_id) VALUES ($1, $2, $3)
ON CONFLICT (copy_id) DO NOTHING;

-- name: ListNoteConflicts :many
-- The owner's conflict copies still in the feed, newest first, with the
-- first line of each.
SELECT c.copy_id, c.of_id, c.made_at,
       split_part(coalesce(n.body, ''), E'\n', 1)::text AS first_line
FROM note_conflicts c
JOIN notes n ON n.id = c.copy_id AND n.owner_id = c.owner_id
WHERE c.owner_id = $1 AND n.archived_at IS NULL
ORDER BY c.made_at DESC;
