-- +goose Up
-- The page vault (coreban#60, ADR-0009): one admin's pages mirrored, both
-- ways, as Markdown files in a folder on the homelab's disk, which the
-- coreban-vault-worker keeps. One account holds the vault at a time: the
-- single row of vault names it (owner_id NULL: nobody mirrors). The worker
-- marks the row as it runs, so Settings can tell it is there.
CREATE TABLE vault (
    singleton       BOOLEAN PRIMARY KEY DEFAULT true CHECK (singleton),
    owner_id        UUID,
    bound_at        TIMESTAMPTZ,
    worker_seen_at  TIMESTAMPTZ,
    last_error      TEXT,
    last_error_at   TIMESTAMPTZ,
    CONSTRAINT vault_bound_with_owner CHECK ((owner_id IS NULL) = (bound_at IS NULL))
);
INSERT INTO vault DEFAULT VALUES;

-- Each page the worker keeps as a file: where it is (relative to the
-- vault), the SHA-256 of the bytes last written or read there, the note's
-- updated_at it matches, and the title its name was made from. A rename
-- in the vault moves path; Core renames the file only when the title
-- changes. No foreign key: the row outlives its note just long enough for
-- the worker to remove the file.
CREATE TABLE vault_pages (
    note_id          UUID PRIMARY KEY,
    owner_id         UUID NOT NULL,
    path             TEXT NOT NULL UNIQUE CHECK (path <> ''),
    hash             TEXT NOT NULL,
    note_updated_at  TIMESTAMPTZ NOT NULL,
    named_for        TEXT NOT NULL
);
CREATE INDEX vault_pages_owner ON vault_pages (owner_id);

-- Each attachment the worker keeps as a file beside the pages, and the
-- SHA-256 of its bytes. Like vault_pages, no foreign key.
CREATE TABLE vault_attachments (
    attachment_id  UUID PRIMARY KEY,
    owner_id       UUID NOT NULL,
    note_id        UUID NOT NULL,
    path           TEXT NOT NULL UNIQUE CHECK (path <> ''),
    hash           TEXT NOT NULL
);
CREATE INDEX vault_attachments_owner ON vault_attachments (owner_id);

-- An admin's page takes attachments after it is posted, as many as it
-- needs (the rule of ten stays for everyone else, in the API). An image or
-- video may keep the name it had in the vault, so the page's text can
-- embed it by that name; a file still must have one.
ALTER TABLE attachments
    DROP CONSTRAINT attachments_position_check,
    ADD CONSTRAINT attachments_position_check CHECK (position >= 0),
    DROP CONSTRAINT attachments_name_on_file,
    ADD CONSTRAINT attachments_name_on_file CHECK (kind <> 'file' OR name IS NOT NULL);
ALTER TABLE notes
    DROP CONSTRAINT notes_attachment_count_check,
    ADD CONSTRAINT notes_attachment_count_check CHECK (attachment_count >= 0);

-- +goose Down
DELETE FROM attachments WHERE position > 9;
UPDATE attachments SET name = NULL WHERE kind <> 'file';
UPDATE notes SET attachment_count = 10 WHERE attachment_count > 10;
ALTER TABLE notes
    DROP CONSTRAINT notes_attachment_count_check,
    ADD CONSTRAINT notes_attachment_count_check CHECK (attachment_count BETWEEN 0 AND 10);
ALTER TABLE attachments
    DROP CONSTRAINT attachments_name_on_file,
    ADD CONSTRAINT attachments_name_on_file CHECK ((kind = 'file') = (name IS NOT NULL)),
    DROP CONSTRAINT attachments_position_check,
    ADD CONSTRAINT attachments_position_check CHECK (position BETWEEN 0 AND 9);
DROP TABLE vault_attachments;
DROP TABLE vault_pages;
DROP TABLE vault;
