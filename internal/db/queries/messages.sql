-- Messages (coregateway#212). Every query is scoped by owner_id.

-- name: AddMessage :one
-- One already there (the same quest message that day, or the same occurrence
-- of a reminder) adds nothing and returns no row.
INSERT INTO messages (owner_id, kind, title, body, day, reminder_id, at, card_id, created_at)
VALUES ($1, $2, $3, $4, sqlc.narg(day), sqlc.narg(reminder_id), sqlc.narg(at), sqlc.narg(card_id), $5)
ON CONFLICT DO NOTHING
RETURNING id;

-- name: AddMoneyMessage :execrows
-- One already kept for the same occasion adds nothing.
INSERT INTO messages (owner_id, kind, title, body, subject, created_at)
VALUES (@owner_id, 'money', @title, @body, @subject::text, @created_at)
ON CONFLICT DO NOTHING;

-- name: DropOldMessages :exec
DELETE FROM messages WHERE owner_id = $1 AND created_at < $2;

-- name: ListMessages :many
-- Newest first. The card's board and first Done column are read now, so a
-- message acts on the card where it is; none once the card is gone.
SELECT m.id, m.kind, m.title, m.body, m.day, m.reminder_id, m.created_at, m.read_at,
       k.id AS card_id, k.board_id,
       (SELECT d.id FROM columns d WHERE d.board_id = k.board_id AND d.status = 'done'
        ORDER BY d.position, d.id LIMIT 1) AS done_column_id
FROM messages m
LEFT JOIN cards k ON k.id = m.card_id
WHERE m.owner_id = $1 AND m.created_at >= sqlc.arg(since)
ORDER BY m.created_at DESC, m.id
LIMIT sqlc.arg(lim);

-- name: CountUnreadMessages :one
SELECT count(*) FROM messages WHERE owner_id = $1 AND read_at IS NULL AND created_at >= sqlc.arg(since);

-- name: ReadMessages :exec
UPDATE messages SET read_at = sqlc.arg(at)
WHERE owner_id = sqlc.arg(owner_id) AND id = ANY (sqlc.arg(ids)::uuid[]) AND read_at IS NULL;
