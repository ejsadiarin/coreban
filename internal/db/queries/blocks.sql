-- Links between cards that wait for each other (coreban#77). Callers have
-- resolved the board through an owner-scoped query.

-- name: ListBoardCardBlocks :many
-- Every link on the board, oldest first, with both of its cards.
SELECT l.card_id, l.blocked_by_id,
       k.title AS card_title, kc.status AS card_status, k.archived_at AS card_archived_at,
       b.title AS blocker_title, bc.status AS blocker_status, b.archived_at AS blocker_archived_at
FROM card_blocks l
JOIN cards k ON k.id = l.card_id
JOIN columns kc ON kc.id = k.column_id
JOIN cards b ON b.id = l.blocked_by_id
JOIN columns bc ON bc.id = b.column_id
WHERE k.board_id = $1
ORDER BY l.created_at, l.card_id, l.blocked_by_id;

-- name: CardOnBoard :one
SELECT EXISTS (SELECT 1 FROM cards WHERE id = $1 AND board_id = $2);

-- name: CardWaitsFor :one
-- Whether card is target, or waits for it through any number of links:
-- making target wait for card would then close a circle.
WITH RECURSIVE up(id) AS (
    SELECT sqlc.arg(card)::uuid
    UNION
    SELECT l.blocked_by_id FROM card_blocks l JOIN up ON l.card_id = up.id
)
SELECT (count(*) > 0)::boolean AS waits FROM up WHERE up.id = sqlc.arg(target)::uuid;

-- name: AddCardBlock :exec
INSERT INTO card_blocks (card_id, blocked_by_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: RemoveCardBlock :exec
DELETE FROM card_blocks WHERE card_id = $1 AND blocked_by_id = $2;

-- name: DropOtherBoardBlocks :exec
-- Takes off moved cards the links to cards that stayed on another board.
DELETE FROM card_blocks l
USING cards k, cards b
WHERE k.id = l.card_id AND b.id = l.blocked_by_id AND k.board_id <> b.board_id
  AND (l.card_id = ANY(sqlc.arg(ids)::uuid[]) OR l.blocked_by_id = ANY(sqlc.arg(ids)::uuid[]));

-- name: PartCardBlocks :many
SELECT l.card_id, l.blocked_by_id FROM card_blocks l
JOIN cards k ON k.id = l.card_id JOIN boards b ON b.id = k.board_id
WHERE b.owner_id = $1 ORDER BY l.card_id, l.created_at, l.blocked_by_id;

-- name: PartImportCardBlock :exec
-- After the board's cards are in: the link holds when both cards are on one
-- board and it closes no circle.
WITH RECURSIVE up(id) AS (
    SELECT sqlc.arg(blocked_by_id)::uuid
    UNION
    SELECT l.blocked_by_id FROM card_blocks l JOIN up ON l.card_id = up.id
)
INSERT INTO card_blocks (card_id, blocked_by_id)
SELECT k.id, b.id FROM cards k JOIN cards b ON b.board_id = k.board_id
WHERE k.id = sqlc.arg(card_id) AND b.id = sqlc.arg(blocked_by_id)
  AND k.id NOT IN (SELECT up.id FROM up)
ON CONFLICT DO NOTHING;
