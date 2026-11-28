-- +goose Up
-- Reminders apply edits field by field by edit time (ADR-0007), as notes
-- (00018) and kanban (00019) do: field_edited_at maps "message",
-- "schedule" and "card" to the device's edit time of the write that last
-- changed them, capped at coreban's now. Existing rows start empty.
--
-- send_late marks a recurring reminder made offline whose first time
-- passed, less than a day ago, before it synced: the dispatcher sends that
-- stored next_fire_at once, late, instead of skipping it as missed, then
-- clears the mark. A one-off needs no mark: its next_fire_at is sent
-- whenever it has come. An imported reminder never has it.
ALTER TABLE reminders
    ADD COLUMN field_edited_at JSONB NOT NULL DEFAULT '{}',
    ADD COLUMN send_late BOOLEAN NOT NULL DEFAULT false;

-- The Feed shows a reminder's late time as its next, like the API does.
CREATE OR REPLACE VIEW note_reminders AS
SELECT r.owner_id, r.id, r.message, r.starts_at, r.rrule, r.local_start, r.next_fire_at, r.next_tz,
       r.last_delivery_at, r.last_delivery_late, r.last_delivery_error,
       r.created_at, r.updated_at,
       r.card_id, k.board_id AS card_board_id, k.title AS card_title,
       COALESCE(c.status = 'done', false)::boolean AS card_completed,
       COALESCE(k.archived_at IS NOT NULL, false)::boolean AS card_archived,
       r.send_late
FROM reminders r
LEFT JOIN cards k ON k.id = r.card_id
LEFT JOIN columns c ON c.id = k.column_id;

-- +goose Down
DROP VIEW note_reminders;
CREATE VIEW note_reminders AS
SELECT r.owner_id, r.id, r.message, r.starts_at, r.rrule, r.local_start, r.next_fire_at, r.next_tz,
       r.last_delivery_at, r.last_delivery_late, r.last_delivery_error,
       r.created_at, r.updated_at,
       r.card_id, k.board_id AS card_board_id, k.title AS card_title,
       COALESCE(c.status = 'done', false)::boolean AS card_completed,
       COALESCE(k.archived_at IS NOT NULL, false)::boolean AS card_archived
FROM reminders r
LEFT JOIN cards k ON k.id = r.card_id
LEFT JOIN columns c ON c.id = k.column_id;
ALTER TABLE reminders DROP COLUMN send_late, DROP COLUMN field_edited_at;
