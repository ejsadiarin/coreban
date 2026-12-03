-- Every board statement is scoped by owner_id, so an owner can never read
-- or change another owner's board. Column statements take a board_id the
-- caller has already resolved through an owner-scoped board query.

-- name: CreateBoard :one
-- An id already taken inserts nothing (no rows): the caller reads it back
-- scoped to the owner. field_edited_at is the create's edit times.
INSERT INTO boards (id, owner_id, name, field_edited_at)
VALUES ($1, $2, $3, $4)
ON CONFLICT (id) DO NOTHING
RETURNING created_at, updated_at;

-- name: ListBoards :many
SELECT id, name, cadence, is_default, created_at, updated_at
FROM boards
WHERE owner_id = $1
ORDER BY created_at, id;

-- name: ListBoardProgress :many
-- Each of the owner's boards' unarchived cards by status: on a
-- weekly board, only those planned into week, the owner's current one.
SELECT k.board_id, c.status, count(*)::int AS cards
FROM cards k
JOIN columns c ON c.id = k.column_id
JOIN boards b ON b.id = k.board_id
WHERE b.owner_id = $1 AND k.archived_at IS NULL
  AND (b.cadence <> 'weekly' OR k.week = sqlc.arg(week)::date)
GROUP BY k.board_id, c.status;

-- name: GetBoard :one
SELECT name, cadence, is_default, created_at, updated_at
FROM boards
WHERE id = $1 AND owner_id = $2;

-- name: LockBoardEdits :one
-- The board as an edit merges into it, held for the transaction.
SELECT name, cadence, field_edited_at, created_at, updated_at
FROM boards
WHERE id = $1 AND owner_id = $2
FOR UPDATE;

-- name: RenameBoard :one
-- The caller has merged the edit by field_edited_at under LockBoardEdits.
UPDATE boards
SET name = $3, field_edited_at = $4, updated_at = now()
WHERE id = $1 AND owner_id = $2
RETURNING created_at, updated_at;

-- name: SetBoardCadence :one
-- The caller has merged the edit by field_edited_at under LockBoardEdits.
UPDATE boards
SET cadence = $3, field_edited_at = $4, updated_at = now()
WHERE id = $1 AND owner_id = $2
RETURNING created_at, updated_at;

-- name: PlanCardsNeverPlanned :exec
-- Switching a board to weekly (ADR-0008): every card on it that isn't
-- archived or completed, and has never been planned or sent to the
-- Backlog (no "week" edit time), goes into the given week. Its "week" edit
-- time is the cadence edit's: that edit is what planned it.
UPDATE cards k
SET week = sqlc.arg(week)::date,
    weeks = array_append(k.weeks, sqlc.arg(week)::date),
    field_edited_at = k.field_edited_at || jsonb_build_object('week', sqlc.arg(at)::timestamptz),
    updated_at = now()
FROM columns c
WHERE k.board_id = sqlc.arg(board_id) AND c.id = k.column_id
  AND k.archived_at IS NULL AND c.status <> 'done'
  AND NOT k.field_edited_at ? 'week';

-- name: SlipCardsLeftWhileContinuous :exec
-- Switching a board back to weekly: each card still neither completed nor
-- archived in a week that ended while the board was continuous slips out
-- of that week, only (the continuous weeks after it are never slips), and
-- comes into the given current week (ADR-0008).
UPDATE cards k
SET slipped = array_append(k.slipped, k.week),
    weeks = array_append(k.weeks, sqlc.arg(week)::date),
    week = sqlc.arg(week)::date
FROM columns c
WHERE k.board_id = sqlc.arg(board_id) AND c.id = k.column_id
  AND k.week < sqlc.arg(week)::date
  AND k.archived_at IS NULL AND c.status <> 'done';

-- name: DeleteBoard :execrows
DELETE FROM boards
WHERE id = $1 AND owner_id = $2;

-- name: CreateColumn :execrows
-- An id already taken inserts nothing (0 rows).
INSERT INTO columns (id, board_id, name, status, position, field_edited_at)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (id) DO NOTHING;

-- name: ListColumns :many
-- In board order: by position, equal positions by id (ADR-0007).
SELECT id, name, status, position
FROM columns
WHERE board_id = $1
ORDER BY position, id;

-- name: GetOwnedColumn :one
-- The board of one of the owner's columns, whichever board it is on.
SELECT c.board_id
FROM columns c
JOIN boards b ON b.id = c.board_id
WHERE c.id = $1 AND b.owner_id = $2;

-- name: LockOwnedBoard :one
-- Confirms the board is the owner's and serialises changes to its set of
-- columns (the per-status invariant) for the rest of the transaction.
SELECT id, cadence FROM boards WHERE id = $1 AND owner_id = $2 FOR UPDATE;

-- name: GetColumn :one
SELECT id, name, status, position, field_edited_at
FROM columns
WHERE id = $1 AND board_id = $2;

-- name: NextColumnPosition :one
SELECT (COALESCE(max(position), -1) + 1)::double precision
FROM columns
WHERE board_id = $1;

-- name: UpdateColumn :exec
UPDATE columns
SET name = COALESCE(sqlc.narg(name), name),
    status = COALESCE(sqlc.narg(status), status),
    field_edited_at = sqlc.arg(field_edited_at)
WHERE id = sqlc.arg(id) AND board_id = sqlc.arg(board_id);

-- name: CountStatusColumns :one
SELECT count(*) FROM columns WHERE board_id = $1 AND status = $2;

-- name: CountColumnCards :one
-- Every card counts, archived or not.
SELECT count(*) FROM cards WHERE column_id = $1;

-- name: DeleteColumn :exec
DELETE FROM columns WHERE id = $1 AND board_id = $2;

-- name: SetColumnPosition :exec
UPDATE columns SET position = $3, field_edited_at = $4 WHERE id = $1 AND board_id = $2;

-- name: RenumberColumns :exec
-- Spreads the board's columns (except the one being placed) back to
-- 1..n in their current order. Only needed when repeated moves between
-- the same neighbours exhaust the gap between them.
UPDATE columns c
SET position = r.ord
FROM (
    SELECT o.id, row_number() OVER (ORDER BY o.position, o.id) AS ord
    FROM columns o
    WHERE o.board_id = $1 AND o.id <> $2
) r
WHERE c.id = r.id;

-- name: FirstColumn :one
-- The board's first column, where a card goes whose column is gone.
SELECT id FROM columns WHERE board_id = $1 ORDER BY position, id LIMIT 1;

-- name: LockOwnerBoardDefaults :many
-- Every one of the owner's boards' default edit time, held for the
-- transaction so two default edits don't race, in id order.
SELECT id, field_edited_at
FROM boards
WHERE owner_id = $1
ORDER BY id
FOR UPDATE;

-- name: ClearOtherDefaultBoards :exec
-- Takes the default off the owner's other boards, before SetBoardDefault
-- makes id the default (one statement could trip the one-default index).
UPDATE boards
SET is_default = false
WHERE owner_id = $1 AND id <> $2 AND is_default;

-- name: SetBoardDefault :exec
-- The caller has merged the edit under LockOwnerBoardDefaults and
-- LockBoardEdits.
UPDATE boards
SET is_default = $3, field_edited_at = $4, updated_at = now()
WHERE id = $1 AND owner_id = $2;
