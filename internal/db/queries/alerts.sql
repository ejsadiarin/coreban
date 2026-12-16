-- Alert settings are keyed by owner_id: an owner only ever reads or writes
-- their own row.

-- name: GetAlertSettings :one
SELECT reminders_level, quiet, quiet_start, quiet_end, core_url
FROM alert_settings
WHERE owner_id = $1;

-- name: PutAlertSettings :exec
-- A null core_url keeps the address already stored.
INSERT INTO alert_settings (owner_id, reminders_level, quiet, quiet_start, quiet_end, core_url)
VALUES ($1, $2, $3, $4, $5, sqlc.narg(core_url))
ON CONFLICT (owner_id) DO UPDATE
SET reminders_level = EXCLUDED.reminders_level,
    quiet = EXCLUDED.quiet,
    quiet_start = EXCLUDED.quiet_start,
    quiet_end = EXCLUDED.quiet_end,
    core_url = COALESCE(EXCLUDED.core_url, alert_settings.core_url),
    updated_at = now();
