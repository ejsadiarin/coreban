-- +goose Up
-- A reply is a note that answers one earlier note of its owner's (CONTEXT
-- "Reply"). reply_to_id is the note it answers, and turns NULL when that
-- note is permanently deleted; is_reply keeps telling that reply from a
-- note that never was one. The insert checks that reply_to_id is the
-- owner's own note, which a foreign key can't.
ALTER TABLE notes
    ADD COLUMN reply_to_id UUID REFERENCES notes (id) ON DELETE SET NULL,
    ADD COLUMN is_reply BOOLEAN NOT NULL DEFAULT false,
    ADD CONSTRAINT notes_reply_to_is_reply CHECK (reply_to_id IS NULL OR is_reply);
-- Deleting a note finds its replies through this.
CREATE INDEX notes_reply_to_id_idx ON notes (reply_to_id) WHERE reply_to_id IS NOT NULL;

-- +goose Down
DROP INDEX notes_reply_to_id_idx;
ALTER TABLE notes
    DROP CONSTRAINT notes_reply_to_is_reply,
    DROP COLUMN is_reply,
    DROP COLUMN reply_to_id;
