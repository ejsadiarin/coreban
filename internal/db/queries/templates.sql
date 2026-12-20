-- Template statements take a board_id the caller has already resolved
-- through an owner-scoped query (GetBoard), and are scoped by it.

-- name: ListTemplates :many
SELECT id, name, title, description, column_id, reminders FROM card_templates
WHERE board_id = $1 ORDER BY lower(name), created_at, id;

-- name: ListBoardTemplateLabels :many
-- Every template's labels on the board, each template's by name.
SELECT tl.template_id, l.id, l.name, l.color
FROM card_template_labels tl
JOIN labels l ON l.id = tl.label_id
WHERE l.board_id = $1
ORDER BY tl.template_id, lower(l.name), l.id;

-- name: CreateTemplate :execrows
-- An id already taken inserts nothing (0 rows).
INSERT INTO card_templates (id, board_id, name, title, description, column_id, reminders, field_edited_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
ON CONFLICT (id) DO NOTHING;

-- name: GetOwnedTemplate :one
-- One of the owner's templates, whichever board it is on.
SELECT t.id, t.board_id
FROM card_templates t
JOIN boards b ON b.id = t.board_id
WHERE t.id = $1 AND b.owner_id = $2;

-- name: GetTemplate :one
SELECT id, name, title, description, column_id, reminders FROM card_templates WHERE id = $1 AND board_id = $2;

-- name: LockTemplate :one
-- The template as an edit merges into it, held for the transaction.
SELECT name, title, description, column_id, reminders, field_edited_at FROM card_templates
WHERE id = $1 AND board_id = $2 FOR UPDATE;

-- name: UpdateTemplate :exec
-- The caller has merged the edit by field_edited_at under LockTemplate.
UPDATE card_templates SET name = $3, title = $4, description = $5, column_id = $6, reminders = $7,
    field_edited_at = $8, updated_at = now()
WHERE id = $1 AND board_id = $2;

-- name: DeleteTemplate :execrows
DELETE FROM card_templates WHERE id = $1 AND board_id = $2;

-- name: TemplateLabels :many
SELECT l.id, l.name, l.color
FROM card_template_labels tl
JOIN labels l ON l.id = tl.label_id
WHERE tl.template_id = $1
ORDER BY lower(l.name), l.id;

-- name: ClearTemplateLabels :exec
DELETE FROM card_template_labels WHERE template_id = $1;

-- name: AddTemplateLabels :exec
-- Only the board's own labels; any other id is left out.
INSERT INTO card_template_labels (template_id, label_id)
SELECT sqlc.arg(template_id)::uuid, l.id FROM labels l
WHERE l.board_id = sqlc.arg(board_id)::uuid AND l.id = ANY(sqlc.arg(label_ids)::uuid[])
ON CONFLICT DO NOTHING;

-- name: CountBoardLabels :one
-- How many of these ids are the board's labels.
SELECT count(*)::int FROM labels WHERE board_id = sqlc.arg(board_id)::uuid AND id = ANY(sqlc.arg(label_ids)::uuid[]);
