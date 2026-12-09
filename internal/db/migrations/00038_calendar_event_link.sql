-- +goose Up
-- The link to join a calendar event online (coreban#63): Google's
-- conference link, the event's URL, or a meeting link in its location or
-- description. Filled in on each feed's next fetch.
ALTER TABLE calendar_events ADD COLUMN link TEXT NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE calendar_events DROP COLUMN link;
