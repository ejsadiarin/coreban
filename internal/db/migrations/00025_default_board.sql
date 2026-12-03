-- +goose Up
-- An owner's default board: the one the Feed's New card picks first. At
-- most one per owner. Which is the default follows the latest edit to any
-- of the owner's boards' "default" edit time (ADR-0007); deleting the
-- default board leaves none.
ALTER TABLE boards ADD COLUMN is_default BOOLEAN NOT NULL DEFAULT false;
CREATE UNIQUE INDEX boards_one_default_per_owner ON boards (owner_id) WHERE is_default;

-- +goose Down
DROP INDEX boards_one_default_per_owner;
ALTER TABLE boards DROP COLUMN is_default;
