// Package note serves an owner's feed: the notes they post to themselves,
// newest last, like a chat with themselves. A note is plain text, or a
// window onto one linked record, shown as it is now (ADR-0003): a
// reminder or card here, or an expense or income in corefinance.
package note

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/reminder"
)

var (
	// ErrNotFound is returned when a note does not exist for the owner.
	// Callers must not distinguish "missing" from "belongs to someone else".
	ErrNotFound = errors.New("note not found")
	// ErrPageNeedsText is returned when making a note with no text a page:
	// a page's first line is its title.
	ErrPageNeedsText = errors.New("a page needs text; its first line is its title")
	// ErrTooLongForNote is returned when an edit would leave a note that
	// isn't a page with more characters than its owner's notes may hold
	// (MaxNoteText). It comes wrapped, saying how many that is.
	ErrTooLongForNote = errors.New("make it a page to write more")
	// ErrArchived is returned when editing the text of an archived note.
	ErrArchived = errors.New("note is archived")
	// ErrLinked is returned when editing the text of a linked note, which
	// has none of its own: its record is edited instead.
	ErrLinked = errors.New("note shows a linked record")
	// ErrRecordTaken is returned when linking a record that already has a
	// note: a record has at most one.
	ErrRecordTaken = errors.New("record already has a note")
	// ErrTextRequired is returned for a note with no text and nothing else
	// to show: only a note with attachments may have none.
	ErrTextRequired = errBlank
	// ErrNotYourUpload is returned when a note names an attachment that
	// isn't one of the owner's uploads waiting to be posted.
	ErrNotYourUpload = errors.New("each attachment must be an upload of yours not yet posted")
	// ErrNotUploaded is returned when a note names an upload whose file
	// (or poster) isn't in the bucket at the size it declared yet.
	ErrNotUploaded = errors.New("an attachment hasn't finished uploading")
	// ErrTakesNoSnapshot is returned when the web offers a snapshot for a
	// note whose snapshot coreban keeps itself (a reminder or card), or a
	// plain note, which has none.
	ErrTakesNoSnapshot = errors.New("note takes no snapshot from the web")
	// ErrPostedFromFeed is returned when deleting a budget record's note
	// that was posted from the Feed: it stays, showing the record's
	// snapshot once the web finds the record gone (ADR-0003).
	ErrPostedFromFeed = errors.New("note was posted from the feed")
	// ErrReplyTarget is returned when a reply names a note that isn't one
	// of the owner's notes in the Feed: missing, someone else's, or
	// archived. Like ErrNotFound, it doesn't say which.
	ErrReplyTarget = errors.New("reply_to must be one of your notes in the Feed")
)

// errBlank is CleanText's answer for blank text, which a note with
// attachments may have.
var errBlank = errors.New("text is required")

// MaxTextLength is the most characters a note's text may hold, and
// MaxAdminTextLength the most an admin's may (coregateway#284).
const (
	MaxTextLength      = 4000
	MaxAdminTextLength = 12_000
)

// MaxNoteText is the most characters a plain note of an admin's, or of
// anyone else's, may hold.
func MaxNoteText(admin bool) int {
	if admin {
		return MaxAdminTextLength
	}
	return MaxTextLength
}

// MaxPageLength is the most characters a page's text may hold: a page is
// read on its own, so it may run longer than a note (coreban#53).
const MaxPageLength = 100_000

// Feed paging: how many notes a page holds unless asked for fewer, and
// the most it ever holds.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// Note is an item in the owner's feed.
type Note struct {
	ID uuid.UUID `json:"id"`
	// Text is a plain note's text; empty on a linked note.
	Text string `json:"text"`
	// Link is the record a linked note shows; nil on a plain note.
	Link *Link `json:"link"`
	// Attachments are a plain note's images and videos, in album order.
	Attachments []attachment.View `json:"attachments,omitempty"`
	// ArchivedAt is set while the note is archived: collapsed in the feed,
	// kept, and still in its place.
	ArchivedAt *time.Time `json:"archived_at"`
	// PinnedAt is when the note was pinned, nil when it isn't. A pinned
	// note keeps its place in the feed (coreban#50).
	PinnedAt *time.Time `json:"pinned_at"`
	// PageMadeAt is when the note was made a page, nil when it isn't. The
	// web opens a page on its own screen; it keeps its place in the feed
	// (coreban#51).
	PageMadeAt *time.Time `json:"page_made_at"`
	// Front is a page's front matter: the owner's properties for it, as
	// text (coreban#78).
	Front string `json:"front"`
	// PostedAt is where the note sits in the feed: when it was posted, or
	// for a budget record's note the record's date (ADR-0005).
	PostedAt time.Time `json:"posted_at"`
	// Origin is "feed" for a note posted from the Feed, "budget" for one
	// the web's sync made for a budget record.
	Origin string `json:"origin"`
	// ReplyTo is the note a reply answers; nil on a note that isn't a
	// reply, and on the note inside a quote.
	ReplyTo   *Quote    `json:"reply_to"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Link is the one record a note shows: live while it exists, and its last
// state (a snapshot) once it was deleted.
type Link struct {
	// Kind is "reminder", "card", "expense", or "income".
	Kind    string `json:"kind"`
	Deleted bool   `json:"deleted"`
	// RecordID names an expense or income in corefinance, which the web
	// reads live itself; coreban only knows it is gone once the web saved
	// a snapshot (Deleted).
	RecordID *uuid.UUID `json:"record_id,omitempty"`
	// At most one of these is set, for Kind: a reminder or card live or
	// from its snapshot, an expense or income only from its snapshot.
	// None if a deleted record left no snapshot.
	Reminder *reminder.Reminder `json:"reminder,omitempty"`
	Card     *Card              `json:"card,omitempty"`
	Expense  json.RawMessage    `json:"expense,omitempty"`
	Income   json.RawMessage    `json:"income,omitempty"`
}

// Quote is the note a reply answers, as it is now (CONTEXT "Reply"): still
// quoted once archived (its ArchivedAt set), and gone once permanently
// deleted, when only Deleted says the reply answered something.
type Quote struct {
	Deleted bool  `json:"deleted"`
	Note    *Note `json:"note"`
}

// Card is a linked card as its note shows it: its title, the board and
// column it is in, and its status.
type Card struct {
	ID         uuid.UUID  `json:"id"`
	BoardID    uuid.UUID  `json:"board_id"`
	BoardName  string     `json:"board_name"`
	ColumnName string     `json:"column_name"`
	Status     string     `json:"status"`
	Title      string     `json:"title"`
	ArchivedAt *time.Time `json:"archived_at"`
	// The live card's labels, due and description; a deleted card's note
	// shows none of them.
	Labels      []CardLabel `json:"labels,omitempty"`
	Due         *CardDue    `json:"due,omitempty"`
	Description string      `json:"description,omitempty"`
}

// CardLabel is a label on a note's card.
type CardLabel struct {
	ID    uuid.UUID `json:"id"`
	Name  string    `json:"name"`
	Color *string   `json:"color"`
}

// CardDue is a note's card's due: a day, or an instant (UTC; the web shows
// it in the owner's zone).
type CardDue struct {
	Date string     `json:"date,omitempty"`
	At   *time.Time `json:"at,omitempty"`
	// Start is an earlier day the card runs from (coreban#62).
	Start string `json:"start,omitempty"`
}

// Page is one screen of the feed, oldest first. Older is the cursor for
// the page before it, absent when this page reaches the first note.
type Page struct {
	Notes []Note  `json:"notes"`
	Older *string `json:"older"`
}

// Cursor is a position in the feed, the place of the oldest note on a
// page; a page asked for "before" it holds only notes placed earlier.
type Cursor struct {
	PostedAt time.Time
	Seq      int64
}

func (c Cursor) String() string {
	return strconv.FormatInt(c.PostedAt.UnixMicro(), 10) + "." + strconv.FormatInt(c.Seq, 10)
}

// ParseCursor reads a cursor from a page's Older value.
func ParseCursor(s string) (Cursor, error) {
	at, seq, ok := strings.Cut(s, ".")
	micros, err1 := strconv.ParseInt(at, 10, 64)
	n, err2 := strconv.ParseInt(seq, 10, 64)
	if !ok || err1 != nil || err2 != nil || n <= 0 {
		return Cursor{}, errors.New("invalid cursor")
	}
	return Cursor{PostedAt: time.UnixMicro(micros), Seq: n}, nil
}

// Scope narrows the feed: ScopeAll shows every note, ScopeBudget only
// expense and income notes, ScopeNotes everything else.
const (
	ScopeAll    = ""
	ScopeBudget = "budget"
	ScopeNotes  = "notes"
)

// RecordRef names one budget record.
type RecordRef struct {
	Kind string
	ID   uuid.UUID
}

// MaxSearchRecords is the most records one search may name, and
// MaxSearchLength the most characters it may look for.
const (
	MaxSearchRecords = 1000
	MaxSearchLength  = 200
)

// CleanSearch splits a search into its words, reporting why it can't run,
// if it can't: it is blank, longer than MaxSearchLength characters, or not
// text.
func CleanSearch(q string) ([]string, error) {
	words := strings.Fields(q)
	switch {
	case len(words) == 0:
		return nil, errors.New("q is required")
	case utf8.RuneCountInString(q) > MaxSearchLength:
		return nil, errors.New("q is longer than " + strconv.Itoa(MaxSearchLength) + " characters")
	case strings.ContainsRune(q, 0):
		return nil, errors.New("q must be text")
	}
	return words, nil
}

// searchAmount is a word as it would look in an amount ("₱1,250" is
// "1250"), or empty for one that isn't a number.
func searchAmount(word string) string {
	digits := strings.NewReplacer(",", "", "₱", "").Replace(word)
	if strings.Trim(digits, "0123456789.") != "" || strings.Trim(digits, ".") == "" {
		return ""
	}
	return digits
}

// Origins of a note.
const (
	OriginFeed   = "feed"
	OriginBudget = "budget"
)

// SyncRecord is one budget record the web asks to have a note: Date is
// the record's date, PostedAt where a new note for it goes, on that date.
type SyncRecord struct {
	Kind     string
	ID       uuid.UUID
	Date     time.Time
	PostedAt time.Time
	// Timed says PostedAt is the record's own time, so its note goes
	// exactly there rather than only onto the right date (coreban#30).
	Timed bool
}

// MaxSyncRecords is the most records one sync request may name.
const MaxSyncRecords = 1000

// CleanText trims a note's text and reports why it can't be posted, if
// it can't: it is blank, or longer than the owner's notes may be
// (MaxNoteText).
func CleanText(s string, admin bool) (string, error) { return cleanText(s, MaxNoteText(admin)) }

// CleanPageText is CleanText for an edit, which may leave the note a page:
// up to MaxPageLength characters. The store holds a plain note to
// MaxNoteText (ErrTooLongForNote).
func CleanPageText(s string) (string, error) { return cleanText(s, MaxPageLength) }

func cleanText(s string, limit int) (string, error) {
	s = strings.TrimSpace(s)
	switch {
	case s == "":
		return "", errBlank
	case utf8.RuneCountInString(s) > limit:
		return "", errors.New("text is longer than " + strconv.Itoa(limit) + " characters")
	}
	return s, nil
}
