// Package export is coreban's kanban part of the official export
// (coregateway ADR-0008): boards with their columns, labels and cards,
// reminders, and notes with their attachments' metadata. Its data is export
// types of its own, never database rows.
package export

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/board"
	"github.com/ejsadiarin/coreban/internal/reminder"
)

const (
	PartName    = "kanban"
	PartFormat  = "coregateway.kanban"
	PartVersion = 1
	PartSchema  = "https://raw.githubusercontent.com/ejsadiarin/coreban/main/schemas/kanban.v1.json"
)

// ErrUnreadable is a file that is not a kanban part this service can read.
var ErrUnreadable = errors.New("not a readable kanban part")

type Part struct {
	Schema     string     `json:"$schema"`
	Format     string     `json:"format"`
	Version    int        `json:"version"`
	ExportedAt time.Time  `json:"exported_at"`
	Source     PartSource `json:"source"`
	Data       Data       `json:"data"`
}

type PartSource struct {
	Service string `json:"service"`
}

type Data struct {
	Boards    []Board    `json:"boards"`
	Reminders []Reminder `json:"reminders"`
	Notes     []Note     `json:"notes"`
	// Quests are left out when there are none, as files made before them do.
	Quests []Quest `json:"quests,omitempty"`
	// Calendars are the owner's calendar feeds with their secret
	// addresses (coreban#59). Only an export the gateway encrypts asks for
	// them; any other leaves them out.
	Calendars []Calendar `json:"calendars,omitempty"`
}

// Calendar is a calendar feed with its secret iCal address. An imported
// one is fetched as soon as the syncer comes to it.
type Calendar struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	Color     *string    `json:"color"`
	Shown     bool       `json:"shown"`
	Address   string     `json:"address"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

// Board is a board with its cadence (coreban ADR-0008): continuous when a
// file made before weekly boards leaves it out.
type Board struct {
	ID      uuid.UUID `json:"id"`
	Name    string    `json:"name"`
	Cadence string    `json:"cadence"`
	Columns []Column  `json:"columns"`
	Labels  []Label   `json:"labels"`
	Cards   []Card    `json:"cards"`
	// Templates are the board's card templates (coreban#58).
	Templates []Template `json:"templates,omitempty"`
	// Weeks are the board's weeks with a goal or retro note.
	Weeks     []Week     `json:"weeks"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// Column is a board's stage; its status decides its cards' (coreban ADR-0001).
type Column struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	Status    string     `json:"status"`
	Position  int32      `json:"position"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

type Label struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	Color     *string    `json:"color,omitempty"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
}

// Template is a named starting point for a board's new cards: a title and
// description to prefill, and the board's labels to apply (coreban#58); the
// board's column a card starts in, and its reminders before its date
// (coregateway#230).
type Template struct {
	ID          uuid.UUID                `json:"id"`
	Name        string                   `json:"name"`
	Title       string                   `json:"title"`
	Description string                   `json:"description"`
	Labels      []uuid.UUID              `json:"labels"`
	ColumnID    *uuid.UUID               `json:"column_id,omitempty"`
	Reminders   []board.TemplateReminder `json:"reminders,omitempty"`
	CreatedAt   *time.Time               `json:"created_at,omitempty"`
	UpdatedAt   *time.Time               `json:"updated_at,omitempty"`
}

// Week is one week of a board, by its Monday, with its goal and retro note.
type Week struct {
	Week  string  `json:"week"`
	Goal  *string `json:"goal"`
	Retro *string `json:"retro"`
}

// Plan is a card's week (its Monday), or null for the Backlog; left out
// for a card never planned, which switching its board to weekly plans.
type Plan struct {
	Set  bool
	Week *string
}

// IsZero is a card never planned, whose week the part leaves out.
func (p Plan) IsZero() bool { return !p.Set }

// MarshalJSON writes the week, or null for the Backlog.
func (p Plan) MarshalJSON() ([]byte, error) { return json.Marshal(p.Week) }

// UnmarshalJSON reads a week that is there, null meaning the Backlog.
func (p *Plan) UnmarshalJSON(raw []byte) error {
	p.Set = true
	return json.Unmarshal(raw, &p.Week)
}

// Card is a card with where it stands in its board's weeks: Week its
// plan, Weeks every week it was planned into and Slipped those it slipped
// out of (coreban ADR-0008).
type Card struct {
	ID          uuid.UUID  `json:"id"`
	ColumnID    uuid.UUID  `json:"column_id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Position    float64    `json:"position"`
	DueDate     *string    `json:"due_date"`
	DueAt       *time.Time `json:"due_at"`
	// DueStart is the day the card runs from to its due (coreban#62);
	// left out when it has none.
	DueStart *string `json:"due_start,omitempty"`
	// ParentID is the card on the same board this one is a subtask of
	// (coreban#72); left out for a plain card.
	ParentID *uuid.UUID `json:"parent_id,omitempty"`
	// BlockedBy are the cards on the same board this one waits for
	// (coreban#77); left out when there are none.
	BlockedBy  []uuid.UUID `json:"blocked_by,omitempty"`
	ArchivedAt *time.Time  `json:"archived_at"`
	Labels     []uuid.UUID `json:"labels"`
	Week       Plan        `json:"week,omitzero"`
	Weeks      []string    `json:"weeks"`
	Slipped    []string    `json:"slipped"`
	CreatedAt  *time.Time  `json:"created_at,omitempty"`
	UpdatedAt  *time.Time  `json:"updated_at,omitempty"`
}

// Reminder carries its schedule and how far it has got: NextAt and
// LastSentAt. An imported reminder never sends an occurrence in the past.
type Reminder struct {
	ID           uuid.UUID         `json:"id"`
	Message      string            `json:"message"`
	CardID       *uuid.UUID        `json:"card_id"`
	Schedule     reminder.Schedule `json:"schedule"`
	Zone         *string           `json:"zone"`
	NextAt       *time.Time        `json:"next_at"`
	LastSentAt   *time.Time        `json:"last_sent_at"`
	LastSentLate bool              `json:"last_sent_late"`
	CreatedAt    *time.Time        `json:"created_at,omitempty"`
}

// Note is a Feed note: text, a link to a reminder, card or budget record,
// or attachments. Snapshot is what a link showed when its target was
// deleted.
type Note struct {
	ID           uuid.UUID       `json:"id"`
	Body         *string         `json:"body"`
	Link         *Link           `json:"link"`
	Snapshot     json.RawMessage `json:"snapshot,omitempty"`
	ArchivedCard bool            `json:"archived_card"`
	ArchivedAt   *time.Time      `json:"archived_at"`
	PinnedAt     *time.Time      `json:"pinned_at,omitempty"`
	PageMadeAt   *time.Time      `json:"page_made_at,omitempty"`
	Front        string          `json:"front,omitempty"`
	PostedAt     time.Time       `json:"posted_at"`
	Origin       string          `json:"origin"`
	IsReply      bool            `json:"is_reply"`
	ReplyTo      *uuid.UUID      `json:"reply_to"`
	Attachments  []Attachment    `json:"attachments"`
	CreatedAt    *time.Time      `json:"created_at,omitempty"`
	UpdatedAt    *time.Time      `json:"updated_at,omitempty"`
}

// Link is what a linked note points at. A budget record is corefinance's,
// linked by its id.
type Link struct {
	Kind       string     `json:"kind"`
	ReminderID *uuid.UUID `json:"reminder_id,omitempty"`
	CardID     *uuid.UUID `json:"card_id,omitempty"`
	RecordID   *uuid.UUID `json:"record_id,omitempty"`
}

// Attachment is a photo, video or file's metadata; the file itself is not
// in an export. Name is what a file was picked as.
type Attachment struct {
	ID          uuid.UUID  `json:"id"`
	Position    int16      `json:"position"`
	Kind        string     `json:"kind"`
	ContentType string     `json:"content_type"`
	SizeBytes   int64      `json:"size_bytes"`
	Width       *int32     `json:"width"`
	Height      *int32     `json:"height"`
	PosterBytes *int64     `json:"poster_bytes"`
	Name        *string    `json:"name,omitempty"`
	CreatedAt   *time.Time `json:"created_at,omitempty"`
}

// ReadPart reads a kanban part and returns its data with its version.
func ReadPart(raw []byte) (*Data, int, error) {
	var top struct {
		Format  string          `json:"format"`
		Version int             `json:"version"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	if top.Format != PartFormat {
		return nil, 0, fmt.Errorf("%w: format %q is not %s", ErrUnreadable, top.Format, PartFormat)
	}
	if top.Version < 1 || top.Version > PartVersion {
		return nil, 0, fmt.Errorf("%w: version %d is not supported (this service reads up to %d)", ErrUnreadable, top.Version, PartVersion)
	}
	var data Data
	if err := json.Unmarshal(top.Data, &data); err != nil {
		return nil, 0, fmt.Errorf("%w: data: %v", ErrUnreadable, err)
	}
	return &data, top.Version, nil
}
