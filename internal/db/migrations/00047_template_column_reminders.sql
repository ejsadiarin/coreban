-- +goose Up
-- A template can also start a card in one of its board's columns and give
-- it reminders before its date (coregateway#230). column_id NULL leaves the
-- composer's column as it is; deleting the column clears it. reminders is
-- a list of offsets from the card's date, as the composer adds them:
-- {"minutes": n} before a timed due, {"days": n, "time": "HH:MM"} before a
-- day's, {"start": "HH:MM"} on a range's first day. Both apply by edit
-- time (ADR-0007): "column", "reminders".
ALTER TABLE card_templates
    ADD COLUMN column_id UUID REFERENCES columns (id) ON DELETE SET NULL,
    ADD COLUMN reminders JSONB NOT NULL DEFAULT '[]';
CREATE INDEX card_templates_column_id_idx ON card_templates (column_id);

-- +goose Down
DROP INDEX card_templates_column_id_idx;
ALTER TABLE card_templates DROP COLUMN reminders, DROP COLUMN column_id;
