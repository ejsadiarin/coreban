-- +goose Up
-- Carry-over (ADR-0008): when a card's week ends with the card neither
-- completed nor archived, it moves into the next week and slips out of
-- the one it left. slipped is every week a card slipped out of, oldest
-- first. A card reopened or restored after its week ended comes into the
-- current week without slipping, and weeks a board spends continuous are
-- never slips, so slipped can't be worked out from weeks alone.
ALTER TABLE cards ADD COLUMN slipped DATE[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE cards DROP COLUMN slipped;
