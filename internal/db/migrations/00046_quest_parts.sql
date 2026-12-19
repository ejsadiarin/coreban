-- +goose Up
-- Quests with parts (coregateway#223): one quest, several counters, such
-- as a walk and three exercises. A quest with parts has a goal of its
-- number of parts, and a day's progress is how many of them reached their
-- own goal, so clearing, streaks and messages are unchanged. Each part is
-- {name, goal, unit, step}; a day keeps each part's count, in the order the
-- parts had that day. Additive, so the binary before it keeps working.
ALTER TABLE quests ADD COLUMN parts JSONB NOT NULL DEFAULT '[]';
ALTER TABLE quest_days ADD COLUMN parts JSONB NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE quest_days DROP COLUMN parts;
ALTER TABLE quests DROP COLUMN parts;
