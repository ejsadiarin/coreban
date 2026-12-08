-- +goose Up
-- A card's due can start on an earlier day (coreban#62): the card then runs
-- from due_start to its due, a span the calendars show as one bar. It is
-- part of the due, set and cleared with it, and needs one.
ALTER TABLE cards ADD COLUMN due_start DATE;
ALTER TABLE cards ADD CONSTRAINT cards_due_start_needs_due
    CHECK (due_start IS NULL OR due_date IS NOT NULL OR due_at IS NOT NULL);

-- +goose Down
ALTER TABLE cards DROP CONSTRAINT cards_due_start_needs_due;
ALTER TABLE cards DROP COLUMN due_start;
