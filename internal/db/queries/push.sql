-- Web Push targets (coreban#56). A subscription is keyed by its endpoint;
-- every read and delete an owner makes is scoped to them.

-- name: PutPushSubscription :exec
-- A browser subscribed again (new keys) or by another account takes the
-- row over.
INSERT INTO push_subscriptions (endpoint, owner_id, p256dh, auth)
VALUES ($1, $2, $3, $4)
ON CONFLICT (endpoint) DO UPDATE
SET owner_id = EXCLUDED.owner_id,
    p256dh = EXCLUDED.p256dh,
    auth = EXCLUDED.auth,
    created_at = now();

-- name: DeleteOwnerPushSubscription :execrows
DELETE FROM push_subscriptions WHERE endpoint = $1 AND owner_id = $2;

-- name: DeletePushSubscription :exec
-- The push service says the subscription is gone (404/410).
DELETE FROM push_subscriptions WHERE endpoint = $1;

-- name: ListPushSubscriptions :many
SELECT endpoint, p256dh, auth
FROM push_subscriptions
WHERE owner_id = $1
ORDER BY created_at, endpoint;

-- name: CountPushSubscriptions :one
SELECT count(*)::int FROM push_subscriptions WHERE owner_id = $1;

-- name: GetVAPIDKeys :one
SELECT public_key, private_key FROM vapid_keys;

-- name: InsertVAPIDKeys :exec
-- Two coreban processes making keys at once keep the first.
INSERT INTO vapid_keys (public_key, private_key)
VALUES ($1, $2)
ON CONFLICT (singleton) DO NOTHING;
