-- +goose Up
-- A pinned note (coreban#50): marked to keep close at hand, still in its
-- place in the Feed. pinned_at is when it was pinned, NULL when it isn't.
-- Pinning applies by the "pinned" edit time (ADR-0007). The index serves
-- the Feed narrowed to pinned notes, read newest first like the whole Feed.
ALTER TABLE notes ADD COLUMN pinned_at TIMESTAMPTZ;
CREATE INDEX notes_pinned ON notes (owner_id, posted_at DESC, seq DESC) WHERE pinned_at IS NOT NULL;

-- +goose Down
DROP INDEX notes_pinned;
ALTER TABLE notes DROP COLUMN pinned_at;
