-- +goose Up
-- A template is a named starting point for new cards on one board
-- (coreban#58): a title and description to prefill and labels to apply.
-- It is never a card and keeps no link to the cards made from it. Fields
-- apply by edit time (ADR-0007): "name", "title", "description", "labels".
CREATE TABLE card_templates (
    id              UUID PRIMARY KEY,
    board_id        UUID NOT NULL REFERENCES boards (id) ON DELETE CASCADE,
    name            TEXT NOT NULL CHECK (btrim(name) <> ''),
    title           TEXT NOT NULL DEFAULT '',
    description     TEXT NOT NULL DEFAULT '',
    field_edited_at JSONB NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX card_templates_board_id_idx ON card_templates (board_id);

-- A template's labels are its board's; deleting a label takes it off them.
CREATE TABLE card_template_labels (
    template_id UUID NOT NULL REFERENCES card_templates (id) ON DELETE CASCADE,
    label_id    UUID NOT NULL REFERENCES labels (id) ON DELETE CASCADE,
    PRIMARY KEY (template_id, label_id)
);
CREATE INDEX card_template_labels_label_id_idx ON card_template_labels (label_id);

-- +goose Down
DROP TABLE card_template_labels;
DROP TABLE card_templates;
