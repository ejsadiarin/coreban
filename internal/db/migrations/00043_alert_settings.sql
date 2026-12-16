-- +goose Up
-- How hard an owner's reminders get their attention (coregateway#208): the
-- level they are sent at, and quiet hours, which lower High and Emergency to
-- Normal between two times of day in the owner's timezone (minutes after
-- midnight; the window may pass it). core_url is the web app's own address,
-- which a tap on an ntfy notification opens. No row means the defaults
-- (internal/alert).
CREATE TABLE alert_settings (
    owner_id        UUID PRIMARY KEY,
    reminders_level TEXT NOT NULL CHECK (reminders_level IN ('normal', 'high', 'emergency')),
    quiet           BOOLEAN NOT NULL,
    quiet_start     SMALLINT NOT NULL CHECK (quiet_start BETWEEN 0 AND 1439),
    quiet_end       SMALLINT NOT NULL CHECK (quiet_end BETWEEN 0 AND 1439),
    core_url        TEXT CHECK (core_url ~ '^https?://' AND char_length(core_url) <= 255),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT alert_settings_quiet_window CHECK (quiet_start <> quiet_end)
);

-- +goose Down
DROP TABLE alert_settings;
