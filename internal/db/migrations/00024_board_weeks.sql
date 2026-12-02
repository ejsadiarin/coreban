-- +goose Up
-- A week of a weekly board (ADR-0008), by its Monday: its optional week
-- goal and retro note. A row exists once an edit was sent for that week;
-- a week without one reads as having neither. Edits apply by edit time
-- (ADR-0007): field_edited_at holds "goal" and "retro". Deleting the
-- board takes its weeks with it.
CREATE TABLE board_weeks (
    board_id        UUID NOT NULL REFERENCES boards (id) ON DELETE CASCADE,
    week            DATE NOT NULL CHECK (extract(isodow FROM week) = 1),
    goal            TEXT CHECK (btrim(goal) <> ''),
    retro           TEXT CHECK (btrim(retro) <> ''),
    field_edited_at JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (board_id, week)
);

-- +goose Down
DROP TABLE board_weeks;
