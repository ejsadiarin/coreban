-- +goose Up
-- The latest modification time the vault worker has seen on a page's file,
-- when it wrote or read it (coreban#66). A file found changed but older
-- than this is a stale copy (a worker started on an out-of-date folder),
-- not an edit: Core keeps its text and the file's is kept as a conflict
-- copy. NULL for rows from before this column: trusted, as before.
ALTER TABLE vault_pages ADD COLUMN file_mtime TIMESTAMPTZ;

-- +goose Down
ALTER TABLE vault_pages DROP COLUMN file_mtime;
