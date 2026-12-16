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

-- name: GetQuestAlerts :one
SELECT level, morning, evening FROM quest_alerts WHERE owner_id = $1;

-- name: PutQuestAlerts :exec
-- Changing a time dates it, so one already past today waits for tomorrow.
INSERT INTO quest_alerts (owner_id, level, morning, evening, times_set_at)
VALUES ($1, $2, $3, $4, now())
ON CONFLICT (owner_id) DO UPDATE
SET level = EXCLUDED.level,
    times_set_at = CASE WHEN (quest_alerts.morning, quest_alerts.evening) = (EXCLUDED.morning, EXCLUDED.evening)
                        THEN quest_alerts.times_set_at ELSE EXCLUDED.times_set_at END,
    morning = EXCLUDED.morning,
    evening = EXCLUDED.evening;

-- name: ListQuestAlerts :many
-- Every owner with a quest, whose messages the dispatcher times. These two
-- work across owners.
SELECT s.owner_id, s.timezone, s.ntfy_topic,
       COALESCE(a.morning, 420)::smallint AS morning, COALESCE(a.evening, 1200)::smallint AS evening,
       a.times_set_at, a.morning_day, a.evening_day
FROM owner_settings s
LEFT JOIN quest_alerts a ON a.owner_id = s.owner_id
WHERE EXISTS (SELECT 1 FROM quests q WHERE q.owner_id = s.owner_id AND q.archived_at IS NULL);

-- name: EnsureQuestAlerts :exec
INSERT INTO quest_alerts (owner_id) VALUES ($1) ON CONFLICT DO NOTHING;

-- name: ClaimQuestAlerts :execrows
-- Decides a date's messages for this dispatcher alone (0 rows: another has).
-- A null day leaves that one as it is.
UPDATE quest_alerts
SET morning_day = GREATEST(morning_day, sqlc.narg(morning_day)::date),
    evening_day = GREATEST(evening_day, sqlc.narg(evening_day)::date)
WHERE owner_id = sqlc.arg(owner_id)
  AND (sqlc.narg(morning_day)::date IS NULL OR morning_day IS NULL OR morning_day < sqlc.narg(morning_day)::date)
  AND (sqlc.narg(evening_day)::date IS NULL OR evening_day IS NULL OR evening_day < sqlc.narg(evening_day)::date);
