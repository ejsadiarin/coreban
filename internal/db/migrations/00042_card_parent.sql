-- +goose Up
-- A card can be a subtask of another card on its board, its parent
-- (coreban#72). One level deep, on the same board, and never its own
-- parent; the store checks the first two under row locks. Deleting the
-- parent makes its subtasks plain cards.
ALTER TABLE cards ADD COLUMN parent_id UUID REFERENCES cards(id) ON DELETE SET NULL;
ALTER TABLE cards ADD CONSTRAINT cards_parent_not_self CHECK (parent_id IS NULL OR parent_id <> id);
CREATE INDEX cards_parent_id_idx ON cards (parent_id) WHERE parent_id IS NOT NULL;

-- +goose Down
ALTER TABLE cards DROP COLUMN parent_id;
