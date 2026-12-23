-- +goose Up
-- A message about the owner's money (coregateway#242): the web tells
-- coreban of a nudge corefinance worked out. subject names its one
-- occasion, so it is kept, and pushed, once however many devices tell of it.
ALTER TABLE messages ADD COLUMN subject TEXT;
ALTER TABLE messages DROP CONSTRAINT messages_kind_check;
ALTER TABLE messages ADD CONSTRAINT messages_kind_check
    CHECK (kind IN ('quests_morning', 'quests_evening', 'quests_cleared', 'reminder', 'money'));
ALTER TABLE messages DROP CONSTRAINT messages_subject;
ALTER TABLE messages ADD CONSTRAINT messages_subject CHECK (
    (kind = 'reminder') = (reminder_id IS NOT NULL AND at IS NOT NULL)
    AND (kind IN ('quests_morning', 'quests_evening', 'quests_cleared')) = (day IS NOT NULL)
    AND (kind = 'money') = (subject IS NOT NULL));
CREATE UNIQUE INDEX messages_money_idx ON messages (owner_id, subject) WHERE subject IS NOT NULL;

-- +goose Down
DELETE FROM messages WHERE kind = 'money';
DROP INDEX messages_money_idx;
ALTER TABLE messages DROP CONSTRAINT messages_subject;
ALTER TABLE messages ADD CONSTRAINT messages_subject CHECK (
    (kind = 'reminder') = (reminder_id IS NOT NULL AND at IS NOT NULL)
    AND (kind <> 'reminder') = (day IS NOT NULL));
ALTER TABLE messages DROP CONSTRAINT messages_kind_check;
ALTER TABLE messages ADD CONSTRAINT messages_kind_check
    CHECK (kind IN ('quests_morning', 'quests_evening', 'quests_cleared', 'reminder'));
ALTER TABLE messages DROP COLUMN subject;
