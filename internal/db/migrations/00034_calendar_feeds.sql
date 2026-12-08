-- +goose Up
-- A calendar feed is an external calendar an owner reads into Core by its
-- iCal address (coreban#59), such as a Google calendar's secret address.
-- The address is a secret: anyone holding it can read that calendar, so
-- it is never logged or returned once saved. coreban fetches each feed by
-- next_sync_at and keeps the last good fetch's occurrences.
CREATE TABLE calendar_feeds (
    id             UUID PRIMARY KEY,
    owner_id       UUID NOT NULL,
    name           TEXT NOT NULL CHECK (btrim(name) <> ''),
    color          TEXT CHECK (color IN ('chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'danger', 'neutral', 'orange', 'yellow', 'green', 'teal', 'blue', 'purple', 'pink')),
    address        TEXT NOT NULL,
    shown          BOOLEAN NOT NULL DEFAULT true,
    last_synced_at TIMESTAMPTZ,
    last_error     TEXT,
    next_sync_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX calendar_feeds_owner_id_idx ON calendar_feeds (owner_id);
CREATE INDEX calendar_feeds_next_sync_at_idx ON calendar_feeds (next_sync_at);

-- One occurrence of an event read from a feed: timed (starts_at, ends_at)
-- or all-day (start_date, end_date, the end exclusive as in iCal).
-- Replaced in full on every successful fetch.
CREATE TABLE calendar_events (
    feed_id     UUID NOT NULL REFERENCES calendar_feeds (id) ON DELETE CASCADE,
    uid         TEXT NOT NULL,
    title       TEXT NOT NULL,
    location    TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    all_day     BOOLEAN NOT NULL,
    starts_at   TIMESTAMPTZ,
    ends_at     TIMESTAMPTZ,
    start_date  DATE,
    end_date    DATE,
    CHECK (CASE WHEN all_day
        THEN start_date IS NOT NULL AND end_date > start_date AND starts_at IS NULL AND ends_at IS NULL
        ELSE starts_at IS NOT NULL AND ends_at >= starts_at AND start_date IS NULL AND end_date IS NULL END)
);
CREATE INDEX calendar_events_feed_starts_idx ON calendar_events (feed_id, starts_at);
CREATE INDEX calendar_events_feed_start_date_idx ON calendar_events (feed_id, start_date);

-- +goose Down
DROP TABLE calendar_events;
DROP TABLE calendar_feeds;
