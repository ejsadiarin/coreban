-- Quests and their days (coregateway#209). Every query is scoped by owner_id.

-- name: LockOwnerQuests :exec
-- Serialises an owner's quest creates for the transaction, so the cap check
-- and the insert can't interleave.
SELECT pg_advisory_xact_lock(hashtextextended('coreban.quests:' || sqlc.arg(owner_id)::uuid::text, 0));

-- name: CountOwnerQuests :one
SELECT count(*) FROM quests WHERE owner_id = $1;

-- name: LastQuestPosition :one
SELECT COALESCE(max(position), 0)::double precision FROM quests WHERE owner_id = $1;

-- name: CreateQuest :execrows
-- An id already taken inserts nothing (0 rows).
INSERT INTO quests (id, owner_id, title, detail, area, kind, days, goal, unit, step, position,
                    starts_on, settled_through, field_edited_at, parts)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15)
ON CONFLICT (id) DO NOTHING;

-- name: GetQuest :one
SELECT * FROM quests WHERE id = $1 AND owner_id = $2;

-- name: LockQuest :one
SELECT * FROM quests WHERE id = $1 AND owner_id = $2 FOR UPDATE;

-- name: ListQuests :many
SELECT * FROM quests WHERE owner_id = $1 ORDER BY position, created_at, id;

-- name: UpdateQuest :exec
UPDATE quests
SET title = $3, detail = $4, area = $5, kind = $6, days = $7, goal = $8, unit = $9, step = $10, position = $11,
    settled_through = $12, archived_at = $13, field_edited_at = $14, parts = $15, updated_at = now()
WHERE id = $1 AND owner_id = $2;

-- name: DeleteQuest :execrows
DELETE FROM quests WHERE id = $1 AND owner_id = $2;

-- name: SettleQuestDays :exec
-- Writes down each scheduled day from one date to another that has no row
-- yet, as not started, with the goal the quest had. Its edit time is the
-- beginning of time, so a tick made offline that day still applies.
INSERT INTO quest_days (quest_id, day, progress, goal, edited_at)
SELECT sqlc.arg(quest_id), d::date, 0, sqlc.arg(goal), 'epoch'
FROM generate_series(sqlc.arg(from_day)::date, sqlc.arg(to_day)::date, interval '1 day') d
WHERE (sqlc.arg(days)::int >> (extract(isodow FROM d)::int - 1)) & 1 = 1
ON CONFLICT (quest_id, day) DO NOTHING;

-- name: SetQuestDayGoal :exec
UPDATE quest_days SET goal = $3 WHERE quest_id = $1 AND day = $2;

-- name: PutQuestDay :exec
-- The latest edit of a day wins. A day keeps the goal it already has.
INSERT INTO quest_days (quest_id, day, progress, goal, edited_at, parts)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (quest_id, day) DO UPDATE
SET progress = EXCLUDED.progress, edited_at = EXCLUDED.edited_at, parts = EXCLUDED.parts
WHERE quest_days.edited_at <= EXCLUDED.edited_at;

-- name: GetQuestDay :one
SELECT * FROM quest_days WHERE quest_id = $1 AND day = $2;

-- name: RefitQuestDay :exec
-- A day whose quest's parts changed: its goal, progress and counts as the
-- new parts read them.
UPDATE quest_days SET goal = $3, progress = $4, parts = $5 WHERE quest_id = $1 AND day = $2;

-- name: ListQuestDays :many
SELECT d.quest_id, d.day, d.progress, d.goal, d.parts
FROM quest_days d
JOIN quests q ON q.id = d.quest_id
WHERE q.owner_id = $1 AND d.day >= sqlc.arg(from_day)::date
ORDER BY d.quest_id, d.day;
