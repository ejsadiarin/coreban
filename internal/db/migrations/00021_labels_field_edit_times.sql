-- +goose Up
-- Labels apply edits by edit time (ADR-0007), as boards, columns and cards
-- do (00019): field_edited_at maps each field a write has changed to the
-- device's edit time of that write, capped at coreban's now. Field: a
-- label's "name". A card's labels are one field of the card, "labels" in
-- cards.field_edited_at, which needs no column of its own. Existing rows
-- start empty: any write to them applies.
ALTER TABLE labels ADD COLUMN field_edited_at JSONB NOT NULL DEFAULT '{}';

-- +goose Down
UPDATE cards SET field_edited_at = field_edited_at - 'labels';
ALTER TABLE labels DROP COLUMN field_edited_at;
