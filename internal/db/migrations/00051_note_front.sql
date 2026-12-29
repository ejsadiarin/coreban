-- +goose Up
-- A page's own front matter (coreban#78): the owner's properties for it as
-- text, such as its tags and date, without the --- lines. Kept beside the
-- text, never in it. The vault remembers the front matter each file was
-- last in step with, as it does the text (base).
ALTER TABLE notes ADD COLUMN front TEXT NOT NULL DEFAULT '' CHECK (char_length(front) <= 10000);
ALTER TABLE vault_pages ADD COLUMN base_front TEXT;

-- +goose Down
ALTER TABLE vault_pages DROP COLUMN base_front;
ALTER TABLE notes DROP COLUMN front;
