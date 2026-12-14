-- Card statements take a board_id the caller has already resolved through
-- an owner-scoped query (LockOwnedColumn, GetBoard), or join boards to
-- check owner_id themselves. A card's status is always read from its column.

-- name: LockOwnedColumn :one
-- Confirms the column is on the owner's board and serialises card
-- placement within it for the rest of the transaction.
SELECT c.id
FROM columns c
JOIN boards b ON b.id = c.board_id
WHERE c.id = $1 AND c.board_id = $2 AND b.owner_id = $3
FOR UPDATE OF c;

-- name: CreateCard :execrows
-- An id already taken inserts nothing (0 rows).
-- week is NULL (the Backlog, or a continuous board's card) or a Monday.
INSERT INTO cards (id, board_id, column_id, title, position, field_edited_at, week, weeks)
VALUES ($1, $2, $3, $4,
        COALESCE((SELECT max(position) FROM cards WHERE column_id = $3), 0) + 1, $5,
        sqlc.narg(week)::date, sqlc.arg(weeks)::date[])
ON CONFLICT (id) DO NOTHING;

-- name: GetCard :one
SELECT k.id, k.board_id, k.column_id, c.status, k.title, k.description, k.due_date, k.due_at, k.archived_at, k.created_at, k.updated_at, b.cadence, k.week, k.weeks, k.slipped, k.due_start
FROM cards k
JOIN columns c ON c.id = k.column_id
JOIN boards b ON b.id = k.board_id
WHERE k.id = $1 AND k.board_id = $2 AND b.owner_id = $3;

-- name: ListBoardCards :many
-- The board's cards in priority order; archived cards are left out.
SELECT k.id, k.board_id, k.column_id, c.status, k.title, k.description, k.due_date, k.due_at, k.archived_at, k.created_at, k.updated_at, b.cadence, k.week, k.weeks, k.slipped, k.due_start
FROM cards k
JOIN columns c ON c.id = k.column_id
JOIN boards b ON b.id = k.board_id
WHERE k.board_id = $1 AND k.archived_at IS NULL
ORDER BY k.position, k.id;

-- name: ListArchivedCards :many
-- Most recently archived first.
SELECT k.id, k.board_id, k.column_id, c.status, k.title, k.description, k.due_date, k.due_at, k.archived_at, k.created_at, k.updated_at, b.cadence, k.week, k.weeks, k.slipped, k.due_start
FROM cards k
JOIN columns c ON c.id = k.column_id
JOIN boards b ON b.id = k.board_id
WHERE k.board_id = $1 AND k.archived_at IS NOT NULL
ORDER BY k.archived_at DESC, k.id;

-- name: UpdateCard :execrows
-- set_due replaces the due (all three fields, its start too; NULLs clear
-- it), else it's kept.
UPDATE cards k
SET title = COALESCE(sqlc.narg(title), k.title),
    description = COALESCE(sqlc.narg(description), k.description),
    due_date = CASE WHEN sqlc.arg(set_due)::boolean THEN sqlc.narg(due_date)::date ELSE k.due_date END,
    due_at = CASE WHEN sqlc.arg(set_due)::boolean THEN sqlc.narg(due_at)::timestamptz ELSE k.due_at END,
    due_start = CASE WHEN sqlc.arg(set_due)::boolean THEN sqlc.narg(due_start)::date ELSE k.due_start END,
    field_edited_at = sqlc.arg(field_edited_at),
    updated_at = now()
FROM boards b
WHERE k.id = sqlc.arg(id) AND k.board_id = sqlc.arg(board_id)
  AND b.id = k.board_id AND b.owner_id = sqlc.arg(owner_id);

-- name: LockOwnedCard :one
SELECT k.id, k.archived_at, k.field_edited_at, k.week, k.weeks, b.cadence
FROM cards k
JOIN boards b ON b.id = k.board_id
WHERE k.id = $1 AND k.board_id = $2 AND b.owner_id = $3
FOR UPDATE OF k;

-- name: ListColumnPositions :many
-- The column's cards in order, leaving out the card being placed and
-- archived cards (a restored card returns to the bottom).
SELECT id, position
FROM cards
WHERE column_id = $1 AND id <> $2 AND archived_at IS NULL
ORDER BY position, id;

-- name: RenumberColumn :exec
-- Spreads the column's cards (except the one being placed) back to 1..n
-- in their current order. Only needed when repeated inserts between the
-- same neighbours exhaust the gap between them.
UPDATE cards k
SET position = r.ord
FROM (
    SELECT o.id, row_number() OVER (ORDER BY o.position, o.id) AS ord
    FROM cards o
    WHERE o.column_id = $1 AND o.id <> $2 AND o.archived_at IS NULL
) r
WHERE k.id = r.id;

-- name: PlaceCard :exec
UPDATE cards
SET column_id = $2, position = $3, field_edited_at = $4, updated_at = now()
WHERE id = $1;

-- name: SetCardWeek :exec
-- Plans the card into week (NULL: the Backlog), with its week history.
UPDATE cards
SET week = sqlc.narg(week)::date, weeks = sqlc.arg(weeks)::date[],
    field_edited_at = sqlc.arg(field_edited_at), updated_at = now()
WHERE id = sqlc.arg(id);

-- name: ArchiveCard :exec
UPDATE cards SET archived_at = COALESCE(archived_at, now()), updated_at = now() WHERE id = $1;

-- name: RestoreCard :exec
-- Back to the bottom of its column.
UPDATE cards k
SET archived_at = NULL,
    position = COALESCE((SELECT max(o.position) FROM cards o WHERE o.column_id = k.column_id AND o.archived_at IS NULL), 0) + 1,
    updated_at = now()
WHERE k.id = $1 AND k.archived_at IS NOT NULL;

-- name: MergeCardArchiveTimes :exec
-- Records times (an "archived" edit time, and "archived_since" when it was
-- archived) on a card its note archived or restored, unless the card's
-- own archived edit is newer.
UPDATE cards
SET field_edited_at = field_edited_at || sqlc.arg(times)::jsonb
WHERE id = sqlc.arg(id)
  AND (field_edited_at->>'archived' IS NULL
       OR (field_edited_at->>'archived')::timestamptz <= sqlc.arg(at)::timestamptz);

-- name: DeleteCard :execrows
DELETE FROM cards k
USING boards b
WHERE k.id = $1 AND k.board_id = $2 AND b.id = k.board_id AND b.owner_id = $3;

-- name: CarryOverCards :exec
-- Before any read or write of the owner's cards (ADR-0008): every card on
-- their weekly boards still neither completed nor archived in a week that
-- has ended moves into current_week, slipping out of each week it passes
-- through. Nothing changes a card between its week ending and the next
-- time coreban touches the owner's cards, so this gives the same outcome
-- however late it runs. It isn't an edit: the card's "week" edit time
-- stays that of the owner's last plan.
UPDATE cards k
SET weeks = k.weeks || ARRAY(
        SELECT g::date FROM generate_series((k.week + 7)::timestamp, sqlc.arg(current_week)::date::timestamp, interval '7 days') g),
    slipped = k.slipped || ARRAY(
        SELECT g::date FROM generate_series(k.week::timestamp, (sqlc.arg(current_week)::date - 7)::timestamp, interval '7 days') g),
    week = sqlc.arg(current_week)::date
FROM columns c, boards b
WHERE b.owner_id = sqlc.arg(owner_id) AND b.cadence = 'weekly'
  AND k.board_id = b.id AND c.id = k.column_id
  AND k.week < sqlc.arg(current_week)::date
  AND k.archived_at IS NULL AND c.status <> 'done';

-- name: BringBackReopenedCards :exec
-- After a write that CarryOverCards preceded: a card it left in an ended
-- week, completed or archived, that the write reopened or restored (or a
-- board switched back to weekly) comes into current_week without slipping.
UPDATE cards k
SET weeks = array_append(k.weeks, sqlc.arg(current_week)::date),
    week = sqlc.arg(current_week)::date
FROM columns c, boards b
WHERE b.owner_id = sqlc.arg(owner_id) AND b.cadence = 'weekly'
  AND k.board_id = b.id AND c.id = k.column_id
  AND k.week < sqlc.arg(current_week)::date
  AND k.archived_at IS NULL AND c.status <> 'done';

-- name: LockBoardLinks :exec
-- Serialises the links between the board's cards for the transaction
-- (coreban#73): two links made at once can't close a cycle between them.
SELECT pg_advisory_xact_lock(hashtextextended('coreban.card_links:' || sqlc.arg(board_id)::text, 0));

-- name: CardUnder :one
-- Whether card is ancestor or any card above it (coreban#73): linking
-- ancestor under card would then close a cycle.
WITH RECURSIVE up(id, parent_id) AS (
    SELECT k.id, k.parent_id FROM cards k WHERE k.id = sqlc.arg(card)
    UNION
    SELECT c.id, c.parent_id FROM cards c JOIN up ON c.id = up.parent_id
)
SELECT (count(*) > 0)::boolean AS under FROM up WHERE up.id = sqlc.arg(ancestor)::uuid;

-- name: LockCardsForParent :many
-- Holds a card and the card it is to sit under (coreban#72), in id order
-- so two links between the same cards can't wait on each other.
SELECT k.id, k.parent_id, k.week, k.archived_at
FROM cards k
JOIN boards b ON b.id = k.board_id
WHERE k.id = ANY(sqlc.arg(ids)::uuid[]) AND k.board_id = sqlc.arg(board_id) AND b.owner_id = sqlc.arg(owner_id)
ORDER BY k.id
FOR UPDATE OF k;

-- name: SetCardParent :exec
UPDATE cards
SET parent_id = sqlc.narg(parent_id), field_edited_at = sqlc.arg(field_edited_at), updated_at = now()
WHERE id = sqlc.arg(id);

-- name: ListBoardCardFamilies :many
-- The board's cards that have a parent or subtasks (coreban#72), archived
-- ones too, oldest first at every level: a card's subtasks list in the
-- order they were made, wherever they sit on the board.
SELECT k.id, k.parent_id, k.column_id, c.status, k.title, k.archived_at
FROM cards k
JOIN columns c ON c.id = k.column_id
WHERE k.board_id = $1
  AND (k.parent_id IS NOT NULL OR EXISTS (SELECT 1 FROM cards s WHERE s.parent_id = k.id))
ORDER BY k.created_at, k.id;

-- name: ListCardTree :many
-- A card and every card under it, at any depth, archived ones too
-- (coreban#74), with each one's status.
WITH RECURSIVE tree(id) AS (
    SELECT k.id FROM cards k WHERE k.id = sqlc.arg(id)
    UNION
    SELECT c.id FROM cards c JOIN tree ON c.parent_id = tree.id
)
SELECT k.id, c.status
FROM cards k
JOIN tree ON tree.id = k.id
JOIN columns c ON c.id = k.column_id;

-- name: ColumnForStatus :one
-- The board's first column of status, else its first column.
SELECT id FROM columns
WHERE board_id = sqlc.arg(board_id)
ORDER BY (status = sqlc.arg(status)) DESC, position, id
LIMIT 1;

-- name: TransferCard :exec
-- Moves one card to another board's column, at its bottom: its plan
-- starts again there, and the card at the top of what moves leaves its
-- parent (root).
UPDATE cards k
SET board_id = sqlc.arg(board_id), column_id = sqlc.arg(column_id),
    position = COALESCE((SELECT max(o.position) FROM cards o WHERE o.column_id = sqlc.arg(column_id) AND o.id <> k.id), 0) + 1,
    parent_id = CASE WHEN sqlc.arg(root)::boolean THEN NULL ELSE k.parent_id END,
    week = sqlc.narg(week)::date, weeks = sqlc.arg(weeks)::date[], slipped = '{}',
    field_edited_at = k.field_edited_at || sqlc.arg(times)::jsonb,
    updated_at = now()
WHERE k.id = sqlc.arg(id);

-- name: MapCardLabels :exec
-- Gives moved cards the board's labels named as theirs were, ignoring case.
INSERT INTO card_labels (card_id, label_id)
SELECT cl.card_id, t.id
FROM card_labels cl
JOIN labels l ON l.id = cl.label_id
JOIN labels t ON t.board_id = sqlc.arg(board_id) AND lower(t.name) = lower(l.name)
WHERE cl.card_id = ANY(sqlc.arg(ids)::uuid[]) AND l.board_id <> sqlc.arg(board_id)
ON CONFLICT DO NOTHING;

-- name: DropOtherBoardLabels :exec
-- Takes off moved cards the labels of boards they are no longer on.
DELETE FROM card_labels cl
USING labels l
WHERE l.id = cl.label_id AND cl.card_id = ANY(sqlc.arg(ids)::uuid[]) AND l.board_id <> sqlc.arg(board_id);
