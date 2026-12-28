-- Owner-facing queries are scoped by owner_id. The dispatcher's queries
-- (ClaimOccurrence onwards) work across owners.

-- name: LockOwnerReminders :exec
-- Serialises an owner's reminder creates for the transaction, so the cap
-- check and the insert can't interleave.
SELECT pg_advisory_xact_lock(hashtextextended('coreban.reminders:' || sqlc.arg(owner_id)::uuid::text, 0));

-- name: CountOwnerReminders :one
SELECT count(*) FROM reminders WHERE owner_id = $1;

-- name: CreateReminder :execrows
-- An id already taken inserts nothing (0 rows).
INSERT INTO reminders (id, owner_id, message, starts_at, rrule, local_start, next_fire_at, next_tz, card_id,
                       field_edited_at, send_late)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (id) DO NOTHING;

-- name: LockReminderEdits :one
-- The reminder as an edit merges into it, held for the transaction, with
-- the last occurrence claimed or sent.
SELECT field_edited_at, GREATEST(last_claimed_at, last_delivery_at)::timestamptz AS last_sent_at
FROM reminders
WHERE id = $1 AND owner_id = $2
FOR UPDATE;

-- name: GetOwnedCard :one
-- A card on one of the owner's boards, with its due.
SELECT k.id, k.board_id, k.title, k.due_date, k.due_at
FROM cards k
JOIN boards b ON b.id = k.board_id
WHERE k.id = $1 AND b.owner_id = $2;

-- name: GetReminder :one
SELECT r.id, r.message, r.starts_at, r.rrule, r.local_start, r.next_fire_at, r.next_tz,
       r.last_delivery_at, r.last_delivery_late, r.last_delivery_error,
       r.created_at, r.updated_at,
       r.card_id, k.board_id AS card_board_id, k.title AS card_title,
       COALESCE(c.status = 'done', false)::boolean AS card_completed,
       COALESCE(k.archived_at IS NOT NULL, false)::boolean AS card_archived,
       r.send_late
FROM reminders r
LEFT JOIN cards k ON k.id = r.card_id
LEFT JOIN columns c ON c.id = k.column_id
WHERE r.id = $1 AND r.owner_id = $2;

-- name: ListOwnerReminders :many
SELECT r.id, r.message, r.starts_at, r.rrule, r.local_start, r.next_fire_at, r.next_tz,
       r.last_delivery_at, r.last_delivery_late, r.last_delivery_error,
       r.created_at, r.updated_at,
       r.card_id, k.board_id AS card_board_id, k.title AS card_title,
       COALESCE(c.status = 'done', false)::boolean AS card_completed,
       COALESCE(k.archived_at IS NOT NULL, false)::boolean AS card_archived,
       r.send_late
FROM reminders r
LEFT JOIN cards k ON k.id = r.card_id
LEFT JOIN columns c ON c.id = k.column_id
WHERE r.owner_id = sqlc.arg(owner_id)
  AND (sqlc.narg(card_id)::uuid IS NULL OR r.card_id = sqlc.narg(card_id))
ORDER BY r.created_at, r.id;

-- name: UpdateReminder :execrows
-- set_schedule replaces the whole schedule, re-arming the reminder. The
-- caller has merged the edit by field_edited_at under LockReminderEdits.
UPDATE reminders
SET message = COALESCE(sqlc.narg(message), message),
    starts_at = CASE WHEN sqlc.arg(set_schedule)::boolean THEN sqlc.narg(starts_at)::timestamptz ELSE starts_at END,
    rrule = CASE WHEN sqlc.arg(set_schedule)::boolean THEN sqlc.narg(rrule)::text ELSE rrule END,
    local_start = CASE WHEN sqlc.arg(set_schedule)::boolean THEN sqlc.narg(local_start)::timestamp ELSE local_start END,
    next_fire_at = CASE WHEN sqlc.arg(set_schedule)::boolean THEN sqlc.narg(next_fire_at)::timestamptz ELSE next_fire_at END,
    next_tz = CASE WHEN sqlc.arg(set_schedule)::boolean THEN sqlc.narg(next_tz)::text ELSE next_tz END,
    send_late = CASE WHEN sqlc.arg(set_schedule)::boolean THEN false ELSE send_late END,
    card_id = CASE WHEN sqlc.arg(set_card)::boolean THEN sqlc.narg(card_id)::uuid ELSE card_id END,
    field_edited_at = sqlc.arg(field_edited_at),
    updated_at = now()
WHERE id = sqlc.arg(id) AND owner_id = sqlc.arg(owner_id);

-- name: DeleteReminder :execrows
DELETE FROM reminders WHERE id = $1 AND owner_id = $2;

-- name: ClaimOccurrence :one
-- The earliest reminder of an owner with a notification target (an ntfy
-- topic or a device subscribed to Web Push) whose
-- moment has come, or (recurring) whose next occurrence was worked out in a
-- timezone the owner has since left. Locked for the claiming transaction;
-- rows another dispatcher holds are skipped.
-- paused: its card is completed (Done) or archived, so this occurrence is
-- skipped, not sent. done_column_id: the card's board's first Done column,
-- which a notification's Done action moves the card to (coreban#57).
-- put_back: the ones this dispatch tried already and put back.
SELECT r.id, r.owner_id, r.message, r.rrule, r.local_start, r.next_fire_at, r.next_tz, r.last_delivery_at, r.last_claimed_at, r.send_late,
       r.card_id, k.board_id AS card_board_id,
       (SELECT d.id FROM columns d WHERE d.board_id = k.board_id AND d.status = 'done'
        ORDER BY d.position, d.id LIMIT 1) AS done_column_id,
       s.ntfy_topic, s.timezone,
       COALESCE(c.status = 'done' OR k.archived_at IS NOT NULL, false)::boolean AS paused
FROM reminders r
JOIN owner_settings s ON s.owner_id = r.owner_id
LEFT JOIN cards k ON k.id = r.card_id
LEFT JOIN columns c ON c.id = k.column_id
WHERE (s.ntfy_topic IS NOT NULL OR EXISTS (SELECT 1 FROM push_subscriptions p WHERE p.owner_id = r.owner_id))
  AND (r.next_fire_at <= sqlc.arg(now) OR r.next_tz <> s.timezone)
  AND r.id <> ALL(sqlc.arg(put_back)::uuid[])
ORDER BY r.next_fire_at, r.id
LIMIT 1
FOR UPDATE OF r SKIP LOCKED;

-- name: AdvanceReminder :exec
-- Claiming an occurrence uses up a late send. claimed_at, when set, is the
-- occurrence claimed for sending (or skipped as paused). sending, when set,
-- is what the reminder says of this send until RecordDelivery: whoever dies
-- in between leaves it behind (coregateway#277).
UPDATE reminders
SET next_fire_at = sqlc.narg(next_fire_at), next_tz = sqlc.narg(next_tz), send_late = false,
    last_claimed_at = COALESCE(sqlc.narg(claimed_at), last_claimed_at),
    last_delivery_at = CASE WHEN sqlc.narg(sending)::text IS NULL THEN last_delivery_at ELSE sqlc.arg(now)::timestamptz END,
    last_delivery_late = CASE WHEN sqlc.narg(sending)::text IS NULL THEN last_delivery_late ELSE sqlc.arg(late)::boolean END,
    last_delivery_error = COALESCE(sqlc.narg(sending)::text, last_delivery_error)
WHERE id = sqlc.arg(id);

-- name: RestoreReminder :exec
-- Puts back an occurrence a send could not deliver yet, unless the owner
-- has rescheduled the reminder since it was claimed: next is where the claim
-- left it, NULL for a one-off. send_late has a recurring one sent for that
-- occurrence, not moved past it.
UPDATE reminders SET next_fire_at = sqlc.arg(occurrence), send_late = rrule IS NOT NULL
WHERE id = sqlc.arg(id)
  AND (rrule IS NULL) = (sqlc.narg(next)::timestamptz IS NULL)
  AND next_fire_at IS NOT DISTINCT FROM sqlc.narg(next)::timestamptz;

-- name: RecordDelivery :exec
UPDATE reminders
SET last_delivery_at = sqlc.arg(at),
    last_delivery_late = sqlc.arg(late),
    last_delivery_error = sqlc.narg(error)
WHERE id = sqlc.arg(id);

-- name: EarliestFireAt :one
-- When the dispatcher next has something to send.
SELECT min(r.next_fire_at)::timestamptz
FROM reminders r
JOIN owner_settings s ON s.owner_id = r.owner_id
WHERE r.next_fire_at IS NOT NULL
  AND (s.ntfy_topic IS NOT NULL OR EXISTS (SELECT 1 FROM push_subscriptions p WHERE p.owner_id = r.owner_id));
