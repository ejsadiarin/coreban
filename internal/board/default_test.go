package board_test

import (
	"net/http"
	"slices"
	"testing"
	"time"
)

// defaults lists which of the owner's boards are their default, by name.
func (o owner) defaults() []string {
	o.t.Helper()
	var out []string
	for _, b := range decode[[]struct {
		Name    string `json:"name"`
		Default bool   `json:"default"`
	}](o.t, o.must(http.MethodGet, "/api/coreban/boards", nil, http.StatusOK)) {
		if b.Default {
			out = append(out, b.Name)
		}
	}
	return out
}

// setDefault makes b the owner's default (on) or clears it, as an edit
// made at at[0] when given (an Outbox edit), else now.
func (o owner) setDefault(b board, on bool, at ...time.Time) {
	o.t.Helper()
	body := map[string]any{"default": on}
	if len(at) > 0 {
		body["edited_at"] = stamp(at[0])
	}
	o.must(http.MethodPatch, "/api/coreban/boards/"+b.ID, body, http.StatusOK)
}

func TestAnOwnerHasAtMostOneDefaultBoard(t *testing.T) {
	o, _ := newOwner(t)
	home := o.create("Home")
	work := o.create("Work")
	if got := o.defaults(); len(got) != 0 {
		t.Fatalf("new boards: defaults = %v, want none", got)
	}

	o.setDefault(home, true)
	if got := o.defaults(); !slices.Equal(got, []string{"Home"}) {
		t.Fatalf("defaults = %v, want [Home]", got)
	}
	got := decode[struct {
		Default bool `json:"default"`
	}](t, o.must(http.MethodGet, "/api/coreban/boards/"+home.ID, nil, http.StatusOK))
	if !got.Default {
		t.Error("get Home: default = false, want true")
	}

	// Setting another moves the default there.
	o.setDefault(work, true)
	if got := o.defaults(); !slices.Equal(got, []string{"Work"}) {
		t.Fatalf("defaults = %v, want [Work]", got)
	}

	// Unsetting leaves none; another owner's default is their own.
	other, _ := newOwner(t)
	theirs := other.create("Theirs")
	other.setDefault(theirs, true)
	o.setDefault(work, false)
	if got := o.defaults(); len(got) != 0 {
		t.Fatalf("after unset: defaults = %v, want none", got)
	}
	if got := other.defaults(); !slices.Equal(got, []string{"Theirs"}) {
		t.Errorf("other owner's defaults = %v, want [Theirs]", got)
	}
}

func TestAnOlderOfflineDefaultLosesToANewerOne(t *testing.T) {
	o, _ := newOwner(t)
	home := o.create("Home")
	work := o.create("Work")
	t0 := time.Now().Add(-time.Hour)

	// Work was made default after Home's queued edit was made, so Home's
	// arriving later doesn't take it back.
	o.setDefault(work, true, t0.Add(2*time.Minute))
	o.setDefault(home, true, t0.Add(time.Minute))
	if got := o.defaults(); !slices.Equal(got, []string{"Work"}) {
		t.Fatalf("defaults = %v, want [Work]", got)
	}
}

func TestDeletingTheDefaultBoardLeavesNone(t *testing.T) {
	o, _ := newOwner(t)
	home := o.create("Home")
	o.create("Work")
	o.setDefault(home, true)
	o.must(http.MethodDelete, "/api/coreban/boards/"+home.ID, nil, http.StatusNoContent)
	if got := o.defaults(); len(got) != 0 {
		t.Fatalf("defaults = %v, want none", got)
	}
}
