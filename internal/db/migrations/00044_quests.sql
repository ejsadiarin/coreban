-- +goose Up
-- Quests (coregateway#209): things the owner means to do on set days. days
-- is a set of weekdays as bits, Monday the lowest. A goal of 1 with no unit
-- is done or not done; otherwise progress counts up to it by step.
--
-- starts_on is the first day it counts. settled_through is the last day
-- written down for good in quest_days: an edit to the days or the goal, or
-- archiving, first writes every scheduled day before it, so a past day keeps
-- the schedule and goal it had. Days after it are worked out from the quest.
CREATE TABLE quests (
    id              UUID PRIMARY KEY,
    owner_id        UUID NOT NULL,
    title           TEXT NOT NULL CHECK (btrim(title) <> '' AND char_length(title) <= 120),
    detail          TEXT NOT NULL DEFAULT '' CHECK (char_length(detail) <= 300),
    area            TEXT NOT NULL CHECK (area IN ('body', 'voice', 'mind', 'craft')),
    kind            TEXT NOT NULL CHECK (kind IN ('plain', 'speak', 'reflect')),
    days            SMALLINT NOT NULL CHECK (days BETWEEN 1 AND 127),
    goal            INTEGER NOT NULL CHECK (goal BETWEEN 1 AND 100000),
    unit            TEXT NOT NULL DEFAULT '' CHECK (char_length(unit) <= 16),
    step            INTEGER NOT NULL CHECK (step >= 1 AND step <= goal),
    position        DOUBLE PRECISION NOT NULL,
    starts_on       DATE NOT NULL,
    settled_through DATE NOT NULL,
    archived_at     TIMESTAMPTZ,
    field_edited_at JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX quests_owner_idx ON quests (owner_id, position);

-- One quest on one date in the owner's timezone, with the goal it had.
CREATE TABLE quest_days (
    quest_id  UUID NOT NULL REFERENCES quests (id) ON DELETE CASCADE,
    day       DATE NOT NULL,
    progress  INTEGER NOT NULL CHECK (progress BETWEEN 0 AND 100000),
    goal      INTEGER NOT NULL CHECK (goal BETWEEN 1 AND 100000),
    edited_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (quest_id, day)
);

-- +goose Down
DROP TABLE quest_days;
DROP TABLE quests;
