-- +goose Up
-- The occurrence a dispatcher last claimed, written in the claim's own
-- transaction (coreban#68). last_delivery_at is written only after the
-- send, so a second dispatcher re-anchoring the reminder to a new zone
-- while the first was still sending could find the same occurrence due
-- and send it again; it now starts after this one instead.
ALTER TABLE reminders ADD COLUMN last_claimed_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE reminders DROP COLUMN last_claimed_at;
