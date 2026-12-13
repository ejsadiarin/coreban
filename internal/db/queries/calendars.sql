-- Calendar feeds (coreban#59). Every owner-facing statement is scoped by
-- owner_id; the syncer's work by feed id.

-- name: ListCalendarFeeds :many
SELECT id, name, color, address, shown, last_synced_at, last_error,
       (SELECT count(*) FROM calendar_events e WHERE e.feed_id = f.id)::int AS events
FROM calendar_feeds f
WHERE owner_id = $1
ORDER BY lower(name), created_at, id;

-- name: GetCalendarFeed :one
SELECT id, name, color, address, shown, last_synced_at, last_error,
       (SELECT count(*) FROM calendar_events e WHERE e.feed_id = f.id)::int AS events
FROM calendar_feeds f
WHERE id = $1 AND owner_id = $2;

-- name: CountCalendarFeeds :one
SELECT count(*)::int FROM calendar_feeds WHERE owner_id = $1;

-- name: CreateCalendarFeed :execrows
-- An id already taken inserts nothing (0 rows).
INSERT INTO calendar_feeds (id, owner_id, name, color, address)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (id) DO NOTHING;

-- name: UpdateCalendarFeed :execrows
UPDATE calendar_feeds
SET name = $3, color = $4, shown = $5, updated_at = now()
WHERE id = $1 AND owner_id = $2;

-- name: ReplaceCalendarAddress :execrows
-- A new address drops the old one's events and sync state, and is due
-- for a fetch now.
UPDATE calendar_feeds
SET address = $3, last_synced_at = NULL, last_error = NULL, next_sync_at = now(), updated_at = now()
WHERE id = $1 AND owner_id = $2;

-- name: ClearCalendarEvents :exec
DELETE FROM calendar_events WHERE feed_id = $1;

-- name: DeleteCalendarFeed :execrows
DELETE FROM calendar_feeds WHERE id = $1 AND owner_id = $2;

-- name: ClaimCalendarFeed :one
-- The feed most overdue for a fetch, put off by sqlc.arg(retry_after) so
-- no other syncer takes it meanwhile.
UPDATE calendar_feeds SET next_sync_at = sqlc.arg(now)::timestamptz + sqlc.arg(retry_after)::interval
WHERE id = (
    SELECT id FROM calendar_feeds
    WHERE next_sync_at <= sqlc.arg(now)::timestamptz
    ORDER BY next_sync_at
    LIMIT 1 FOR UPDATE SKIP LOCKED
)
RETURNING id, address;

-- name: EarliestCalendarSync :one
SELECT min(next_sync_at)::timestamptz FROM calendar_feeds;

-- name: LockCalendarFeedAddress :one
-- The feed held for a fetch's result, if it still reads this address.
SELECT id FROM calendar_feeds WHERE id = $1 AND address = $2 FOR UPDATE;

-- name: RecordCalendarSync :exec
UPDATE calendar_feeds
SET last_synced_at = sqlc.arg(at)::timestamptz, last_error = NULL,
    next_sync_at = sqlc.arg(at)::timestamptz + sqlc.arg(every)::interval
WHERE id = sqlc.arg(id);

-- name: RecordCalendarError :exec
UPDATE calendar_feeds
SET last_error = sqlc.arg(error)::text,
    next_sync_at = sqlc.arg(at)::timestamptz + sqlc.arg(every)::interval
WHERE id = sqlc.arg(id);

-- name: RenameCalendarFeed :exec
UPDATE calendar_feeds SET name = $2 WHERE id = $1;

-- name: InsertCalendarEvents :copyfrom
INSERT INTO calendar_events (feed_id, uid, title, location, description, link, all_day, starts_at, ends_at, start_date, end_date)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11);

-- name: ListCalendarEvents :many
-- The owner's shown feeds' events that overlap [from_at, to_at) (timed)
-- or [from_date, to_date) (all-day), by start.
SELECT e.feed_id, e.uid, e.title, e.location, e.description, e.link, e.all_day,
       e.starts_at, e.ends_at, e.start_date, e.end_date
FROM calendar_events e
JOIN calendar_feeds f ON f.id = e.feed_id
WHERE f.owner_id = sqlc.arg(owner_id) AND f.shown
  AND ((NOT e.all_day AND e.starts_at < sqlc.arg(to_at)::timestamptz
        AND (e.ends_at > sqlc.arg(from_at)::timestamptz OR e.starts_at >= sqlc.arg(from_at)::timestamptz))
    OR (e.all_day AND e.start_date < sqlc.arg(to_date)::date AND e.end_date > sqlc.arg(from_date)::date))
ORDER BY coalesce(e.start_date::timestamp AT TIME ZONE 'UTC', e.starts_at), e.all_day DESC, lower(e.title), e.uid;

-- name: GetCalendarAddress :one
SELECT address FROM calendar_feeds WHERE id = $1 AND owner_id = $2;
