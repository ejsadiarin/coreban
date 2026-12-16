-- +goose Up
-- What Core told an owner (coregateway#212), kept for 90 days: the day's
-- quests arriving, quests still open in the evening, a day's quests all
-- cleared, or a reminder that fired. The bell, the pop-up and the Status page
-- show these, and read_at is shared by the owner's devices.
--
-- day is a quest message's date in the owner's timezone: one of each kind a
-- day. A reminder's message is one per occurrence (reminder_id, at). Neither
-- reminder_id nor card_id is a foreign key: the message outlives both.
CREATE TABLE messages (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id    UUID NOT NULL,
    kind        TEXT NOT NULL CHECK (kind IN ('quests_morning', 'quests_evening', 'quests_cleared', 'reminder')),
    title       TEXT NOT NULL,
    body        TEXT NOT NULL,
    day         DATE,
    reminder_id UUID,
    at          TIMESTAMPTZ,
    card_id     UUID,
    created_at  TIMESTAMPTZ NOT NULL,
    read_at     TIMESTAMPTZ,
    CONSTRAINT messages_subject CHECK (
        (kind = 'reminder') = (reminder_id IS NOT NULL AND at IS NOT NULL)
        AND (kind <> 'reminder') = (day IS NOT NULL))
);
CREATE INDEX messages_owner_idx ON messages (owner_id, created_at DESC);
CREATE UNIQUE INDEX messages_day_idx ON messages (owner_id, kind, day) WHERE day IS NOT NULL;
CREATE UNIQUE INDEX messages_occurrence_idx ON messages (reminder_id, at) WHERE reminder_id IS NOT NULL;

-- When an owner's two quest messages come and how hard they get attention
-- (minutes after midnight in their timezone), with the last date each was
-- decided: a date is claimed here before anything is sent, so a message goes
-- out at most once (ADR-0002). times_set_at is when the owner last changed
-- the times; one already past by then waits for the next day. No row means
-- the defaults (internal/alert).
CREATE TABLE quest_alerts (
    owner_id     UUID PRIMARY KEY,
    level        TEXT NOT NULL DEFAULT 'emergency' CHECK (level IN ('silent', 'normal', 'high', 'emergency')),
    morning      SMALLINT NOT NULL DEFAULT 420 CHECK (morning BETWEEN 0 AND 1439),
    evening      SMALLINT NOT NULL DEFAULT 1200 CHECK (evening BETWEEN 0 AND 1439),
    times_set_at TIMESTAMPTZ,
    morning_day  DATE,
    evening_day  DATE,
    CONSTRAINT quest_alerts_order CHECK (morning < evening)
);

-- Silent: kept in the message list, never pushed.
ALTER TABLE alert_settings DROP CONSTRAINT alert_settings_reminders_level_check;
ALTER TABLE alert_settings ADD CONSTRAINT alert_settings_reminders_level_check
    CHECK (reminders_level IN ('silent', 'normal', 'high', 'emergency'));

-- +goose Down
UPDATE alert_settings SET reminders_level = 'normal' WHERE reminders_level = 'silent';
ALTER TABLE alert_settings DROP CONSTRAINT alert_settings_reminders_level_check;
ALTER TABLE alert_settings ADD CONSTRAINT alert_settings_reminders_level_check
    CHECK (reminders_level IN ('normal', 'high', 'emergency'));
DROP TABLE quest_alerts;
DROP TABLE messages;
