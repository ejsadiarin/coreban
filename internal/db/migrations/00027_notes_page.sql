-- +goose Up
-- A note made a page (coreban#51): read and edited on its own screen in
-- the web, still in its place in the Feed. page_made_at is when it became
-- one, NULL when it isn't. It applies by the "page" edit time (ADR-0007).
-- The index serves the Feed narrowed to pages (coreban#52), read newest
-- first like the whole Feed.
ALTER TABLE notes ADD COLUMN page_made_at TIMESTAMPTZ;
CREATE INDEX notes_pages ON notes (owner_id, posted_at DESC, seq DESC) WHERE page_made_at IS NOT NULL;

-- +goose Down
DROP INDEX notes_pages;
ALTER TABLE notes DROP COLUMN page_made_at;
