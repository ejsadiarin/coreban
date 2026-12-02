-- +goose Up
-- A board runs continuously or weekly (ADR-0008). On a weekly board a card
-- is planned into one week, named by its Monday in the owner's timezone,
-- or sits in the Backlog (week NULL). weeks is every week the card has
-- been planned into, oldest first; planning out of a week that hasn't
-- ended drops it again. A board switched back to continuous keeps both,
-- unread. Edit times: a board's "cadence" and a card's "week".
ALTER TABLE boards ADD COLUMN cadence TEXT NOT NULL DEFAULT 'continuous'
    CHECK (cadence IN ('continuous', 'weekly'));
ALTER TABLE cards ADD COLUMN week DATE
    CHECK (week IS NULL OR extract(isodow FROM week) = 1);
ALTER TABLE cards ADD COLUMN weeks DATE[] NOT NULL DEFAULT '{}';
CREATE INDEX cards_board_id_week_idx ON cards (board_id, week);

-- +goose Down
DROP INDEX cards_board_id_week_idx;
UPDATE cards SET field_edited_at = field_edited_at - 'week';
UPDATE boards SET field_edited_at = field_edited_at - 'cadence';
ALTER TABLE cards DROP COLUMN weeks;
ALTER TABLE cards DROP COLUMN week;
ALTER TABLE boards DROP COLUMN cadence;
