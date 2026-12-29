-- +goose Up
-- A card can be blocked by other cards on its board (coreban#77): it waits
-- for them. The store keeps both on one board and the links free of
-- circles, under the board's link lock. A deleted card takes its links with
-- it.
CREATE TABLE card_blocks (
    card_id       UUID NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
    blocked_by_id UUID NOT NULL REFERENCES cards(id) ON DELETE CASCADE,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (card_id, blocked_by_id),
    CONSTRAINT card_blocks_not_self CHECK (card_id <> blocked_by_id)
);
CREATE INDEX card_blocks_blocked_by_id_idx ON card_blocks (blocked_by_id);

-- +goose Down
DROP TABLE card_blocks;
