// Package offline holds the rules every write follows so the web's Outbox
// queue can resend it safely (ADR-0007, coregateway ADR-0009): creates
// take the web's id, and edits apply field by field by edit time.
package offline

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// ErrIDTaken is returned when a create names an id another owner holds.
// It says nothing about that record.
var ErrIDTaken = errors.New("that id is already in use")

// ParseID reads a create's optional id. Absent, it picks one (given is
// false); not a UUID, or the nil UUID, is an error.
func ParseID(raw *string) (id uuid.UUID, given bool, err error) {
	if raw == nil {
		return uuid.New(), false, nil
	}
	id, err = uuid.Parse(*raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, false, errors.New("id must be a UUID other than the nil UUID")
	}
	return id, true, nil
}

// Time reads an optional RFC 3339 time sent as field, such as a write's
// edited_at, capped at now; absent, it is now.
func Time(field string, raw *string, now time.Time) (time.Time, error) {
	if raw == nil {
		return now, nil
	}
	t, err := time.Parse(time.RFC3339, *raw)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC 3339 time", field)
	}
	if t.After(now) {
		t = now
	}
	return t, nil
}

// EditTimes is when each field of a record was last changed, by field
// name: a record's field_edited_at column. A field missing from it has
// never been edited since edit times were kept, so any write to it applies.
type EditTimes map[string]time.Time

// ArchivedSince is the EditTimes key for when a record last became
// archived, by the edit that archived it. Unlike its "archived" edit time,
// a repeated archive doesn't move it, so it tells an edit made before the
// record was archived (which still applies) from one made after.
const ArchivedSince = "archived_since"

// MadeWhileArchived reports whether a write made at at to a record that is
// archived now came after it was archived.
func (e EditTimes) MadeWhileArchived(archived bool, at time.Time) bool {
	return archived && !at.Before(e[ArchivedSince])
}

// ParseEditTimes reads a field_edited_at column.
func ParseEditTimes(raw []byte) (EditTimes, error) {
	e := EditTimes{}
	if len(raw) == 0 {
		return e, nil
	}
	if err := json.Unmarshal(raw, &e); err != nil {
		return nil, fmt.Errorf("field_edited_at: %w", err)
	}
	return e, nil
}

// Wins reports whether a write made at at changes field: when at is no
// older than the field's last edit (an equal time goes to the write).
func (e EditTimes) Wins(field string, at time.Time) bool {
	return !at.Before(e[field])
}

// Apply is Wins, recording at as the field's edit time when it does.
func (e EditTimes) Apply(field string, at time.Time) bool {
	if !e.Wins(field, at) {
		return false
	}
	e[field] = at
	return true
}

// Set records at as the edit time of every field, as a create does.
func (e EditTimes) Set(at time.Time, fields ...string) {
	for _, f := range fields {
		e[f] = at
	}
}

// JSON is e as its column stores it.
func (e EditTimes) JSON() []byte {
	b, _ := json.Marshal(e) // a map of times always marshals
	return b
}
