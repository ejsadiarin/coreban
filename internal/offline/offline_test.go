package offline

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func ptr(s string) *string { return &s }

func TestParseID(t *testing.T) {
	if id, given, err := ParseID(nil); err != nil || given || id == uuid.Nil {
		t.Errorf("absent = %v %v %v, want a fresh id, not given", id, given, err)
	}
	want := uuid.New()
	if id, given, err := ParseID(ptr(want.String())); err != nil || !given || id != want {
		t.Errorf("given = %v %v %v, want %v", id, given, err, want)
	}
	for _, bad := range []string{"", "nope", uuid.Nil.String()} {
		if _, _, err := ParseID(ptr(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

func TestTimeIsCappedAtNow(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	if got, _ := Time("edited_at", nil, now); !got.Equal(now) {
		t.Errorf("absent = %s, want now", got)
	}
	if got, _ := Time("edited_at", ptr("2026-11-29T13:00:00Z"), now); !got.Equal(now) {
		t.Errorf("future = %s, want now", got)
	}
	if got, _ := Time("edited_at", ptr("2026-11-29T19:00:00+08:00"), now); !got.Equal(now.Add(-time.Hour)) {
		t.Errorf("past = %s, want an hour ago", got)
	}
	if _, err := Time("edited_at", ptr("yesterday"), now); err == nil {
		t.Error("malformed: no error")
	}
}

func TestEditTimesApplyOnlyNoOlderWrites(t *testing.T) {
	t0 := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	e, err := ParseEditTimes([]byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if !e.Apply("title", t0) {
		t.Error("first write to a field didn't apply")
	}
	if e.Apply("title", t0.Add(-time.Second)) {
		t.Error("an older write applied")
	}
	if !e.Apply("title", t0) {
		t.Error("an equal write didn't apply")
	}
	back, err := ParseEditTimes(e.JSON())
	if err != nil || !back["title"].Equal(t0) {
		t.Errorf("round trip = %v %v", back, err)
	}
}
