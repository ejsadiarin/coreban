-- +goose Up
-- A label's colour, picked by its owner from the theme's swatches; null
-- means automatic (its name hashed onto the chart colours, urgent-like
-- names red). A field of its own in field_edited_at: "color".
ALTER TABLE labels ADD COLUMN color TEXT
    CHECK (color IN ('chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'danger', 'neutral'));

-- +goose Down
UPDATE labels SET field_edited_at = field_edited_at - 'color';
ALTER TABLE labels DROP COLUMN color;
