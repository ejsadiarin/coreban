-- +goose Up
-- Conflict copies (coreban#61): when two edits of one note's text were
-- made from the same text and changed the same lines, one becomes the
-- note's text and the other is kept as a new note, its conflict copy,
-- instead of being dropped. Each row ties a copy to the note it came from;
-- the copy is an ordinary note, and goes when it is deleted.
CREATE TABLE note_conflicts (
    copy_id   UUID PRIMARY KEY REFERENCES notes (id) ON DELETE CASCADE,
    of_id     UUID NOT NULL REFERENCES notes (id) ON DELETE CASCADE,
    owner_id  UUID NOT NULL,
    made_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX note_conflicts_owner ON note_conflicts (owner_id);
CREATE INDEX note_conflicts_of ON note_conflicts (of_id);

-- The text the vault and Core last agreed on for each page's file: what a
-- file edit started from, so the page vault can tell an edit made over a
-- newer one in Core from a later edit. NULL until Core next writes or
-- reads the file; a file Core wrote for the note as it is now holds the
-- note's text.
ALTER TABLE vault_pages ADD COLUMN base TEXT;
UPDATE vault_pages v SET base = n.body
FROM notes n
WHERE n.id = v.note_id AND n.updated_at = v.note_updated_at;

-- +goose Down
ALTER TABLE vault_pages DROP COLUMN base;
DROP TABLE note_conflicts;
