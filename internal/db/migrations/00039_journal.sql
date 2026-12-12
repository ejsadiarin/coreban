-- +goose Up
-- The journal (coregateway#177): one admin's Obsidian journal, read and
-- written straight from its folder on the homelab's disk. Nothing of it is
-- kept here but who holds it: one account at a time, like the page vault.
CREATE TABLE journal (
    singleton  BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
    owner_id   UUID,
    bound_at   TIMESTAMPTZ,
    CONSTRAINT journal_bound_with_owner CHECK ((owner_id IS NULL) = (bound_at IS NULL))
);
INSERT INTO journal DEFAULT VALUES;

-- +goose Down
DROP TABLE journal;
