-- +goose Up
-- Web Push as a notification target beside ntfy (coreban#56): one row per
-- device (browser) the owner turned notifications on for. The endpoint is
-- the push service's URL for that device, unique across owners: a browser
-- that a second account subscribes moves to that account. p256dh and auth
-- are the device's keys the payload is encrypted to.
CREATE TABLE push_subscriptions (
    endpoint   TEXT PRIMARY KEY CHECK (endpoint ~ '^https://' AND char_length(endpoint) <= 2048),
    owner_id   UUID NOT NULL,
    p256dh     TEXT NOT NULL CHECK (char_length(p256dh) BETWEEN 1 AND 256),
    auth       TEXT NOT NULL CHECK (char_length(auth) BETWEEN 1 AND 256),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX push_subscriptions_owner_idx ON push_subscriptions (owner_id);

-- coreban's VAPID key pair, which signs every push so the push services
-- know it came from coreban. Made on first use and kept, so there is no
-- key to deploy; one row only.
CREATE TABLE vapid_keys (
    singleton   BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
    public_key  TEXT NOT NULL,
    private_key TEXT NOT NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE vapid_keys;
DROP TABLE push_subscriptions;
