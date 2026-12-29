// Package board serves an owner's boards and their columns.
package board

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrNotFound is returned when a board does not exist for the owner. Callers
// must not distinguish "missing" from "belongs to someone else".
var ErrNotFound = errors.New("board not found")

// Status is where a card stands in its lifecycle (ADR-0001): one of a fixed
// set shared by every board. Each column belongs to exactly one.
type Status string

const (
	StatusTodo       Status = "todo"
	StatusInProgress Status = "in_progress"
	StatusDone       Status = "done"
)

// statusLabels name each status as the owner reads it.
var statusLabels = map[Status]string{
	StatusTodo:       "Todo",
	StatusInProgress: "In progress",
	StatusDone:       "Done",
}

// Valid reports whether s is one of the fixed statuses.
func (s Status) Valid() bool {
	_, ok := statusLabels[s]
	return ok
}

// Column is an ordered stage on one board.
type Column struct {
	ID     uuid.UUID `json:"id"`
	Name   string    `json:"name"`
	Status Status    `json:"status"`
	// Position orders the board's columns: a decimal, equal positions
	// ordered by id (ADR-0007).
	Position float64 `json:"position"`
	// Cards are in priority order. Present on a single board's columns.
	Cards []Card `json:"cards"`
}

// Label is a named tag defined on one board and applied to its cards.
type Label struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	// Color is one of LabelColors, or null for automatic: the web hashes
	// the name onto the chart colours and suggests red for urgent-like
	// names.
	Color *string `json:"color"`
}

// LabelColors are the colours a label may take: theme tokens (chart-1..5,
// danger, neutral), which every theme recolours, and named hues, which stay
// that hue in every theme.
var LabelColors = []string{"chart-1", "chart-2", "chart-3", "chart-4", "chart-5", "danger", "neutral",
	"orange", "yellow", "green", "teal", "blue", "purple", "pink"}

// ValidLabelColor reports whether c is one of LabelColors.
func ValidLabelColor(c string) bool {
	for _, k := range LabelColors {
		if k == c {
			return true
		}
	}
	return false
}

// LabelEdit is a partial label edit: a nil Name stays as it is, and Color
// applies only when SetColor (a nil Color then makes it automatic).
type LabelEdit struct {
	Name     *string
	SetColor bool
	Color    *string
}

// Board is an owner's named, ongoing body of work with its own columns,
// private to that owner.
type Board struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Cadence Cadence   `json:"cadence"`
	// Week is the week a weekly board's columns show, by its Monday: only
	// that week's cards are in them (ADR-0008). Unset on a continuous board
	// and in list responses.
	Week      *string   `json:"week,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	// Columns are in board order. Omitted from list responses.
	Columns []Column `json:"columns,omitempty"`
	// Progress counts the board's unarchived cards by status, a weekly board's
	// in its current week. Only list responses carry it.
	Progress map[Status]int `json:"progress,omitempty"`
	// Default marks the owner's default board, the one the Feed's New card
	// picks first. An owner has at most one.
	Default bool `json:"default"`
}

// Card is a single piece of work on a board, sitting in exactly one column.
// Its Status is its column's, never stored on the card (ADR-0001).
type Card struct {
	ID          uuid.UUID `json:"id"`
	BoardID     uuid.UUID `json:"board_id"`
	ColumnID    uuid.UUID `json:"column_id"`
	Status      Status    `json:"status"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	// Labels are the board's labels applied to the card, by name.
	Labels []Label `json:"labels"`
	// Due is when the card is expected to be finished, if ever.
	Due *Due `json:"due"`
	// ArchivedAt is set while the card is archived: hidden from its board,
	// kept, and still counted by its column.
	ArchivedAt *time.Time `json:"archived_at"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	// Week is where the card stands on a weekly board: a week's Monday, or
	// null in the Backlog. Left out on a continuous board (ADR-0008).
	Week Plan `json:"week,omitzero"`
	// Weeks is every week the card has been planned into, oldest first,
	// on a weekly board.
	Weeks []string `json:"weeks,omitzero"`
	// Slipped is every week the card slipped out of by carry-over, oldest
	// first, on a weekly board: it has carried over len(Slipped) times.
	Slipped []string `json:"slipped,omitzero"`
	// ColumnGone is set on a card just created for, or moved to, a column
	// that is gone: it went to the board's first column instead (ADR-0007).
	ColumnGone bool `json:"column_gone,omitempty"`
	// ParentID is the card this one is a subtask of, on the same board
	// (coreban#72), or null. Parent names it, archived or not.
	ParentID *uuid.UUID `json:"parent_id"`
	Parent   *CardRef   `json:"parent,omitempty"`
	// Subtasks are the card's unarchived subtasks, in board order: by
	// column, then priority, each with its own (coreban#73). Left out on a
	// card with none.
	Subtasks []Subtask `json:"subtasks,omitempty"`
	// BlockedBy are the cards on the board this one waits for, and Blocks
	// those that wait for it, oldest link first (coreban#77). Always sent,
	// empty when there are none.
	BlockedBy []LinkedCard `json:"blocked_by"`
	Blocks    []LinkedCard `json:"blocks"`
	// ParentGone is set on a card just created under a parent that is
	// gone: it was created as a plain card instead (ADR-0007).
	ParentGone bool `json:"parent_gone,omitempty"`
}

// CardRef names another card: a subtask's parent.
type CardRef struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	Archived bool      `json:"archived"`
}

// Subtask is one of a card's subtasks as its parent shows it, with its
// own unarchived subtasks.
type Subtask struct {
	ID       uuid.UUID `json:"id"`
	Title    string    `json:"title"`
	Status   Status    `json:"status"`
	ColumnID uuid.UUID `json:"column_id"`
	Subtasks []Subtask `json:"subtasks,omitempty"`
}

// New is a record about to be created: its id, and when the device made
// it. IDGiven says the web picked the id (ADR-0007), so a record the owner
// already holds under it is a resend; EditedAt (capped at now) becomes the
// edit time of every field the create sets.
type New struct {
	ID       uuid.UUID
	IDGiven  bool
	EditedAt time.Time
}

// errIDTaken tells a transaction's caller that its insert found the id
// taken, so it reads the id back scoped to the owner.
var errIDTaken = errors.New("id taken")

// Edit-time fields (offline.EditTimes keys) of boards, columns, cards and
// labels.
const (
	fieldName        = "name"
	fieldColor       = "color"
	fieldStatus      = "status"
	fieldPosition    = "position"
	fieldTitle       = "title"
	fieldDescription = "description"
	fieldDue         = "due"
	fieldArchived    = "archived"
	// fieldParent is the card a card is a subtask of (coreban#72).
	fieldParent = "parent"
	// fieldBlocker, followed by a card's id, is that card blocking this one
	// (coreban#77): each link changes only itself.
	fieldBlocker = "blocker:"
	// fieldPlace is a card's column and position, which a move changes
	// together.
	fieldPlace = "place"
	// fieldLabel, followed by a label's id, is that label on a card:
	// applying or removing it changes only it.
	fieldLabel = "label:"
	// fieldLabels is when a card's labels last changed while they were one
	// field (#39), read as the time of each label without its own.
	fieldLabels = "labels"
)

// Due is a calendar date ("2026-11-14") or an instant, exactly one of
// them, so it reads back as whichever the owner set. Start, when set, is
// an earlier day the card runs from (coreban#62): the card spans Start to
// its due. It is part of the due, never without one.
type Due struct {
	Date  string     `json:"date,omitempty"`
	At    *time.Time `json:"at,omitempty"`
	Start string     `json:"start,omitempty"`
}

// dateLayout is how a date-only due is written.
const dateLayout = "2006-01-02"

// inZone renders the card's due instant in loc, the owner's timezone.
func (c Card) inZone(loc *time.Location) Card {
	if c.Due != nil && c.Due.At != nil {
		at := c.Due.At.In(loc)
		c.Due = &Due{At: &at, Start: c.Due.Start}
	}
	return c
}

// inZone renders the board's cards as Card.inZone does.
func (b Board) inZone(loc *time.Location) Board {
	cols := make([]Column, len(b.Columns))
	for i, col := range b.Columns {
		cols[i] = col.inZone(loc)
	}
	b.Columns = cols
	return b
}

func (c Column) inZone(loc *time.Location) Column {
	if c.Cards == nil {
		return c
	}
	cards := make([]Card, len(c.Cards))
	for i, k := range c.Cards {
		cards[i] = k.inZone(loc)
	}
	c.Cards = cards
	return c
}

// defaultColumns are the columns a new board starts with, one per status.
var defaultColumns = []Column{
	{Name: "Todo", Status: StatusTodo},
	{Name: "Doing", Status: StatusInProgress},
	{Name: "Done", Status: StatusDone},
}

// fieldDefault is a board's being the owner's default, as an edit time
// field. Unlike the others it is weighed against every one of the owner's
// boards' edit time for it, since setting one board clears the others.
const fieldDefault = "default"
