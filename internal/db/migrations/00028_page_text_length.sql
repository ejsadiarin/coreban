-- +goose Up
-- A page holds up to 100000 characters, a plain note still 4000
-- (coreban#53). The check reads the row as written, so a note made a
-- page and lengthened in one edit passes.
ALTER TABLE notes DROP CONSTRAINT notes_body_check;
ALTER TABLE notes ADD CONSTRAINT notes_body_check
    CHECK (btrim(body) <> '' AND char_length(body) <= CASE WHEN page_made_at IS NULL THEN 4000 ELSE 100000 END);

-- +goose Down
ALTER TABLE notes DROP CONSTRAINT notes_body_check;
ALTER TABLE notes ADD CONSTRAINT notes_body_check CHECK (btrim(body) <> '' AND char_length(body) <= 4000);
