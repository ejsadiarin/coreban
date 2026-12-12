-- The journal's holder (coregateway#177): one account at a time.

-- name: GetJournalOwner :one
SELECT owner_id FROM journal WHERE singleton;

-- name: ClaimJournal :execrows
-- Makes owner the journal's holder, unless another account is.
UPDATE journal
SET owner_id = sqlc.arg(owner_id)::uuid,
    bound_at = CASE WHEN owner_id = sqlc.arg(owner_id)::uuid THEN bound_at ELSE now() END
WHERE singleton AND (owner_id IS NULL OR owner_id = sqlc.arg(owner_id)::uuid);

-- name: ReleaseJournal :execrows
UPDATE journal SET owner_id = NULL, bound_at = NULL
WHERE singleton AND owner_id = $1;
