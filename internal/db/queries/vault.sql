-- The page vault (coreban#60): one admin's pages kept as Markdown files by
-- the coreban-vault-worker. The vault row is shared by everyone, holding
-- who mirrors; the rest is scoped by owner_id.

-- name: GetVault :one
SELECT * FROM vault WHERE singleton;

-- name: ClaimVault :execrows
-- Makes owner the account that mirrors, unless another one does.
UPDATE vault
SET owner_id = sqlc.arg(owner_id)::uuid,
    bound_at = CASE WHEN owner_id = sqlc.arg(owner_id)::uuid THEN bound_at ELSE now() END,
    last_error = CASE WHEN owner_id = sqlc.arg(owner_id)::uuid THEN last_error END,
    last_error_at = CASE WHEN owner_id = sqlc.arg(owner_id)::uuid THEN last_error_at END
WHERE singleton AND (owner_id IS NULL OR owner_id = sqlc.arg(owner_id)::uuid);

-- name: ForgetOtherVaultOwners :exec
-- A new holder starts from what is on disk: the files the previous one
-- left are no longer kept for them.
WITH p AS (DELETE FROM vault_pages WHERE vault_pages.owner_id <> $1)
DELETE FROM vault_attachments WHERE vault_attachments.owner_id <> $1;

-- name: ReleaseVault :execrows
UPDATE vault SET owner_id = NULL, bound_at = NULL, last_error = NULL, last_error_at = NULL
WHERE singleton AND owner_id = $1;

-- name: MarkVaultSeen :exec
UPDATE vault SET worker_seen_at = now() WHERE singleton;

-- name: RecordVaultError :exec
-- The worker's last problem, for Settings to show; NULL clears it.
UPDATE vault
SET last_error = sqlc.narg(last_error),
    last_error_at = CASE WHEN sqlc.narg(last_error)::text IS NULL THEN NULL ELSE now() END
WHERE singleton AND owner_id = sqlc.arg(owner_id)::uuid;

-- name: ListVaultPageStamps :many
-- The owner's live pages, and when each last changed: what the vault holds
-- a file for. Only the stamps: a pass reads a page's text only when its
-- file must be written.
SELECT id, updated_at
FROM notes
WHERE owner_id = $1 AND page_made_at IS NOT NULL AND archived_at IS NULL
  AND link_kind IS NULL AND body IS NOT NULL
ORDER BY posted_at, seq;

-- name: VaultNoteStates :many
-- Notes the vault keeps a file for that aren't live pages any more: what
-- became of each (missing: deleted for good).
SELECT id, body, front, posted_at, updated_at,
       (archived_at IS NOT NULL)::boolean AS archived,
       (page_made_at IS NOT NULL AND link_kind IS NULL AND body IS NOT NULL)::boolean AS page
FROM notes
WHERE owner_id = $1 AND id = ANY(@ids::uuid[]);

-- name: CountVaultPages :one
SELECT count(*)::int FROM vault_pages WHERE owner_id = $1;

-- name: ListVaultPages :many
SELECT * FROM vault_pages WHERE owner_id = $1;

-- name: SaveVaultPage :exec
INSERT INTO vault_pages (note_id, owner_id, path, hash, note_updated_at, named_for, base, file_mtime, base_front)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
ON CONFLICT (note_id) DO UPDATE
SET path = EXCLUDED.path, hash = EXCLUDED.hash, note_updated_at = EXCLUDED.note_updated_at,
    named_for = EXCLUDED.named_for, base = EXCLUDED.base, file_mtime = EXCLUDED.file_mtime,
    base_front = EXCLUDED.base_front;

-- name: DeleteVaultPage :exec
DELETE FROM vault_pages WHERE note_id = $1 AND owner_id = $2;

-- name: ListVaultAttachments :many
SELECT * FROM vault_attachments WHERE owner_id = $1;

-- name: SaveVaultAttachment :exec
INSERT INTO vault_attachments (attachment_id, owner_id, note_id, path, hash)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (attachment_id) DO UPDATE SET path = EXCLUDED.path, hash = EXCLUDED.hash, note_id = EXCLUDED.note_id;

-- name: DeleteVaultAttachment :exec
DELETE FROM vault_attachments WHERE attachment_id = $1 AND owner_id = $2;

-- name: AttachmentNamesFrom :many
-- The names already taken in the vault's attachments folder that start
-- with prefix, lowercased: the owner's attachments' names (reserved ones
-- too) and the files the vault keeps there (coreban#64).
SELECT lower(name)::text AS name FROM attachments
WHERE attachments.owner_id = @owner::uuid AND name IS NOT NULL AND starts_with(lower(name), lower(@prefix::text))
UNION
SELECT lower(substr(path, length('attachments/') + 1))::text FROM vault_attachments
WHERE starts_with(lower(path), lower('attachments/' || @prefix::text));
