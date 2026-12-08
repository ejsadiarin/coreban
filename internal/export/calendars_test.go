package export_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/testharness"
)

const secretAddress = "https://calendar.google.com/calendar/ical/me%40gmail.com/private-s3cret/basic.ics"

// addFeed stores a calendar feed for owner without fetching it.
func addFeed(t *testing.T, owner uuid.UUID, name string, color *string, shown bool) uuid.UUID {
	t.Helper()
	id := uuid.New()
	exec(t, testharness.Postgres(t), `INSERT INTO calendar_feeds (id, owner_id, name, color, address, shown)
		VALUES ($1, $2, $3, $4, $5, $6)`, id, owner, name, color, secretAddress, shown)
	return id
}

func partData(t *testing.T, file []byte) export.Data {
	t.Helper()
	var p export.Part
	if err := json.Unmarshal(file, &p); err != nil {
		t.Fatal(err)
	}
	return p.Data
}

func TestCalendarsAndTheirAddressesGoOnlyInAnExportThatAsksForSecrets(t *testing.T) {
	owner := uuid.New()
	blue := "blue"
	id := addFeed(t, owner, "Work", &blue, false)
	h := router(t, owner, nil, "coreban:read", "coreban:write")

	plain := exportOf(t, h)
	if strings.Contains(string(plain), "s3cret") || strings.Contains(string(plain), `"calendars"`) {
		t.Fatalf("a plain export carries calendars: %s", plain)
	}

	rec := call(t, h, http.MethodGet, "/api/coreban/export?secrets=true", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("secrets export: %d %s", rec.Code, rec.Body)
	}
	cals := partData(t, rec.Body.Bytes()).Calendars
	if len(cals) != 1 || cals[0].ID != id || cals[0].Name != "Work" || *cals[0].Color != "blue" || cals[0].Shown || cals[0].Address != secretAddress {
		t.Errorf("calendars = %+v", cals)
	}
	inst, _ := jsonschema.UnmarshalJSON(bytes.NewReader(rec.Body.Bytes()))
	if err := partSchema(t).Validate(inst); err != nil {
		t.Errorf("secrets export does not validate: %v", err)
	}

	// An admin reading another user never gets their addresses.
	admin := router(t, uuid.New(), nil, "admin")
	rec = call(t, admin, http.MethodGet, "/api/coreban/export?secrets=true&user_id="+owner.String(), nil)
	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "s3cret") {
		t.Errorf("a targeted export carried the address: %s", rec.Body)
	}
}

func TestCalendarsAreRestoredOrCopiedAndDueForAFetch(t *testing.T) {
	owner := uuid.New()
	id := addFeed(t, owner, "Personal", nil, true)
	h := router(t, owner, nil, "coreban:read", "coreban:write")
	rec := call(t, h, http.MethodGet, "/api/coreban/export?secrets=true", nil)
	file := rec.Body.Bytes()

	// Into the same account: already there, skipped.
	code, res := importInto(t, h, file, "")
	if code != http.StatusOK || res.Counts["calendars"].Skipped != 1 || res.Counts["calendars"].Created != 0 {
		t.Fatalf("restore over itself: %d %+v", code, res.Counts["calendars"])
	}

	// Into another account: copied under a derived id, due for a fetch.
	other := uuid.New()
	code, res = importInto(t, router(t, other, nil, "coreban:read", "coreban:write"), file, "")
	if code != http.StatusOK || res.Counts["calendars"].Created != 1 {
		t.Fatalf("copy: %d %+v %+v", code, res.Counts["calendars"], res.Errors)
	}
	var gotID uuid.UUID
	var address string
	var due bool
	err := testharness.Postgres(t).QueryRow(t.Context(),
		`SELECT id, address, next_sync_at <= now() FROM calendar_feeds WHERE owner_id = $1`, other).Scan(&gotID, &address, &due)
	if err != nil {
		t.Fatal(err)
	}
	if gotID != export.DeriveID(other, id) || address != secretAddress || !due {
		t.Errorf("copied feed = %s %q due %v", gotID, address, due)
	}

	// A bad address fails the part.
	bad := strings.Replace(string(file), "https://calendar.google.com", "http://calendar.google.com", 1)
	code, res = importInto(t, router(t, uuid.New(), nil, "coreban:read", "coreban:write"), []byte(bad), "")
	if res.Status != export.StatusFailed || len(res.Errors) == 0 || res.Errors[0].Entity != "calendar" {
		t.Errorf("bad address: %d %+v", code, res)
	}
}

func TestTheOwnerCanRevealTheirOwnAddressOnly(t *testing.T) {
	owner := uuid.New()
	id := addFeed(t, owner, "Work", nil, true)
	rec := call(t, router(t, owner, nil, "coreban:read", "coreban:write"), http.MethodGet, "/api/coreban/calendars/"+id.String()+"/address", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "private-s3cret") || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("reveal: %d %s", rec.Code, rec.Body)
	}
	rec = call(t, router(t, uuid.New(), nil, "coreban:read"), http.MethodGet, "/api/coreban/calendars/"+id.String()+"/address", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("another owner: %d %s", rec.Code, rec.Body)
	}
	rec = call(t, router(t, uuid.New(), nil, "admin"), http.MethodGet, "/api/coreban/calendars/"+id.String()+"/address?user_id="+owner.String(), nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("an admin's targeted read: %d %s", rec.Code, rec.Body)
	}
}
