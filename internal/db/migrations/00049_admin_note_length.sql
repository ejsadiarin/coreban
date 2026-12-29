-- +goose Up
-- An admin's plain note holds up to 12000 characters (coregateway#284).
-- A row doesn't know its owner's role, so the check allows every plain note
-- that much; the app holds everyone else's to 4000.
ALTER TABLE notes DROP CONSTRAINT notes_body_check;
ALTER TABLE notes ADD CONSTRAINT notes_body_check
    CHECK (btrim(body) <> '' AND char_length(body) <= CASE WHEN page_made_at IS NULL THEN 12000 ELSE 100000 END);

-- +goose Down
-- A note too long for the old limit becomes a page, keeping all its text.
UPDATE notes SET page_made_at = now() WHERE page_made_at IS NULL AND char_length(body) > 4000;
ALTER TABLE notes DROP CONSTRAINT notes_body_check;
ALTER TABLE notes ADD CONSTRAINT notes_body_check
    CHECK (btrim(body) <> '' AND char_length(body) <= CASE WHEN page_made_at IS NULL THEN 4000 ELSE 100000 END);
