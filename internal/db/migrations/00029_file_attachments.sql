-- +goose Up
-- A plain note may carry documents too (a PDF, a Word or Excel file):
-- attachments of kind 'file', stored as uploaded. A file keeps the name
-- it was picked under, which Download saves it as; images and videos
-- are named by the Feed, so theirs stays NULL.
ALTER TABLE attachments DROP CONSTRAINT attachments_kind_check;
ALTER TABLE attachments ADD CONSTRAINT attachments_kind_check CHECK (kind IN ('image', 'video', 'file'));
ALTER TABLE attachments
    ADD COLUMN name TEXT CHECK (btrim(name) <> '' AND char_length(name) <= 255),
    ADD CONSTRAINT attachments_name_on_file CHECK ((kind = 'file') = (name IS NOT NULL));

-- +goose Down
DELETE FROM attachments WHERE kind = 'file';
ALTER TABLE attachments DROP COLUMN name;
ALTER TABLE attachments DROP CONSTRAINT attachments_kind_check;
ALTER TABLE attachments ADD CONSTRAINT attachments_kind_check CHECK (kind IN ('image', 'video'));
