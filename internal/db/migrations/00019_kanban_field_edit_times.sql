-- +goose Up
-- Boards, columns and cards apply edits field by field by edit time
-- (ADR-0007), as notes do (00018): field_edited_at maps each field a write
-- has changed to the device's edit time of that write, capped at
-- coreban's now, as an RFC 3339 string, and a write changes a field only
-- when its time is no older. Fields: a board's "name"; a column's "name",
-- "status" and "position"; a card's "title", "description", "due",
-- "archived" and "place" (its column and position, which a move changes
-- together). Existing rows start empty: any write to them applies.
ALTER TABLE boards ADD COLUMN field_edited_at JSONB NOT NULL DEFAULT '{}';
ALTER TABLE columns ADD COLUMN field_edited_at JSONB NOT NULL DEFAULT '{}';
ALTER TABLE cards ADD COLUMN field_edited_at JSONB NOT NULL DEFAULT '{}';

-- A column's position becomes a decimal midpoint like a card's, and may
-- repeat: two devices reordering one board offline would otherwise
-- collide at sync. Equal positions order by id. Today's integers keep
-- every board's order.
ALTER TABLE columns DROP CONSTRAINT columns_board_id_position_key;
ALTER TABLE columns ALTER COLUMN position TYPE DOUBLE PRECISION;
CREATE INDEX columns_board_id_position_idx ON columns (board_id, position);

-- +goose Down
DROP INDEX columns_board_id_position_idx;
-- Back to distinct integers 0..n-1 per board, in the order they show.
UPDATE columns c
SET position = r.ord - 1
FROM (SELECT id, row_number() OVER (PARTITION BY board_id ORDER BY position, id) AS ord FROM columns) r
WHERE c.id = r.id;
ALTER TABLE columns ALTER COLUMN position TYPE INTEGER;
ALTER TABLE columns ADD CONSTRAINT columns_board_id_position_key
    UNIQUE (board_id, position) DEFERRABLE INITIALLY IMMEDIATE;
ALTER TABLE cards DROP COLUMN field_edited_at;
ALTER TABLE columns DROP COLUMN field_edited_at;
ALTER TABLE boards DROP COLUMN field_edited_at;
