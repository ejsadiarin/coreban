-- A board's weeks (ADR-0008). Statements take a board_id the caller has
-- already resolved through an owner-scoped board query.

-- name: GetBoardWeek :one
SELECT goal, retro, field_edited_at FROM board_weeks WHERE board_id = $1 AND week = $2;

-- name: LockBoardWeek :one
-- The week as an edit merges into it, held for the transaction; a week
-- never written gets its row first.
INSERT INTO board_weeks (board_id, week) VALUES ($1, $2)
ON CONFLICT (board_id, week) DO UPDATE SET board_id = EXCLUDED.board_id
RETURNING goal, retro, field_edited_at;

-- name: UpdateBoardWeek :exec
-- The caller has merged the edit by field_edited_at under LockBoardWeek.
UPDATE board_weeks
SET goal = $3, retro = $4, field_edited_at = $5, updated_at = now()
WHERE board_id = $1 AND week = $2;

-- name: ListWeekCards :many
-- Every card a week of the board holds or that slipped out of it,
-- archived ones too, in priority order (a Week review).
SELECT k.id, k.board_id, k.column_id, c.status, k.title, k.description, k.due_date, k.due_at, k.archived_at, k.created_at, k.updated_at, b.cadence, k.week, k.weeks, k.slipped, k.due_start
FROM cards k
JOIN columns c ON c.id = k.column_id
JOIN boards b ON b.id = k.board_id
WHERE k.board_id = sqlc.arg(board_id)
  AND (k.week = sqlc.arg(week)::date OR sqlc.arg(week)::date = ANY(k.slipped))
ORDER BY k.position, k.id;
