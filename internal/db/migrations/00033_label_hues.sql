-- +goose Up
-- Named hues beside the theme swatches (00031), so a label can be blue,
-- purple, green and the like whatever the theme. Widening only: every
-- colour already stored stays allowed.
ALTER TABLE labels DROP CONSTRAINT labels_color_check;
ALTER TABLE labels ADD CONSTRAINT labels_color_check
    CHECK (color IN ('chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'danger', 'neutral', 'orange', 'yellow', 'green', 'teal', 'blue', 'purple', 'pink'));

-- +goose Down
UPDATE labels SET color = NULL WHERE color NOT IN ('chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'danger', 'neutral');
ALTER TABLE labels DROP CONSTRAINT labels_color_check;
ALTER TABLE labels ADD CONSTRAINT labels_color_check
    CHECK (color IN ('chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'danger', 'neutral'));
