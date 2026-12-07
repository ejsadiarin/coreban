-- Label statements take a board_id the caller has already resolved through
-- an owner-scoped query (GetBoard), and are scoped by it.

-- name: ListLabels :many
SELECT id, name, color FROM labels WHERE board_id = $1 ORDER BY lower(name), id;

-- name: CreateLabel :execrows
-- An id already taken inserts nothing (0 rows).
INSERT INTO labels (id, board_id, name, color, field_edited_at) VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO NOTHING;

-- name: GetOwnedLabel :one
-- One of the owner's labels, whichever board it is on.
SELECT l.id, l.name, l.color
FROM labels l
JOIN boards b ON b.id = l.board_id
WHERE l.id = $1 AND b.owner_id = $2;

-- name: GetLabelByName :one
-- The board's label with this name, ignoring case.
SELECT id, name, color FROM labels WHERE board_id = sqlc.arg(board_id) AND lower(name) = lower(sqlc.arg(name)::text);

-- name: LockLabel :one
-- The label as an edit merges into it, held for the transaction.
SELECT name, color, field_edited_at FROM labels WHERE id = $1 AND board_id = $2 FOR UPDATE;

-- name: UpdateLabel :exec
-- The caller has merged the edit by field_edited_at under LockLabel.
UPDATE labels SET name = $3, color = $4, field_edited_at = $5 WHERE id = $1 AND board_id = $2;

-- name: DeleteLabel :execrows
DELETE FROM labels WHERE id = $1 AND board_id = $2;

-- name: LabelOnBoard :one
SELECT id FROM labels WHERE id = $1 AND board_id = $2;

-- name: LockCardLabels :one
-- The card's edit times as a change to its labels merges into them, held
-- for the transaction.
SELECT field_edited_at FROM cards WHERE id = $1 AND board_id = $2 FOR UPDATE;

-- name: SetCardEditTimes :exec
UPDATE cards SET field_edited_at = $2 WHERE id = $1;

-- name: ApplyLabel :exec
INSERT INTO card_labels (card_id, label_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: RemoveLabel :exec
DELETE FROM card_labels WHERE card_id = $1 AND label_id = $2;

-- name: ListBoardCardLabels :many
-- Every card's labels on the board, each card's by name.
SELECT cl.card_id, l.id, l.name, l.color
FROM card_labels cl
JOIN labels l ON l.id = cl.label_id
WHERE l.board_id = $1
ORDER BY cl.card_id, lower(l.name), l.id;
