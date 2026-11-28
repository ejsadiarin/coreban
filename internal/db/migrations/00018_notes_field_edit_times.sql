-- +goose Up
-- A note's edits apply field by field by edit time (ADR-0007): the web's
-- Outbox queue may deliver an edit late, after another device changed the
-- note. field_edited_at maps each field a write has changed ("text",
-- "archived") to the device's edit time of that write, capped at
-- coreban's now, as an RFC 3339 string; a write changes a field only when
-- its time is no older than the one stored. One JSON object rather than a
-- column per field keeps every table that takes edits the same shape. A
-- field missing from it hasn't been edited since edit times were kept, so
-- any write to it applies: existing notes start empty.
ALTER TABLE notes ADD COLUMN field_edited_at JSONB NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE notes DROP COLUMN field_edited_at;
