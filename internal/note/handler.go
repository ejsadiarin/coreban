package note

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/auth"
	"github.com/ejsadiarin/coreban/internal/feedlink"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/moment"
	"github.com/ejsadiarin/coreban/internal/offline"
)

// maxNoteBody bounds a note request: one note's text, with room for JSON
// escaping.
const maxNoteBody = 1 << 20

// Handler serves the owner's feed. Reads resolve the owner through a
// targeted read (act_as); writes always bind to the caller.
type Handler struct {
	Store *Store
	// Zones gives the owner's timezone, which the days with notes are
	// counted in (settings.Store).
	Zones interface {
		Zone(ctx context.Context, owner uuid.UUID) (*time.Location, error)
	}
}

// Mount registers the note routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Get("/", h.feed)
	r.Get("/days", h.days)
	r.Get("/conflicts", h.conflicts)
	r.Post("/", h.post)
	r.Post("/sync", h.sync)
	r.Post("/search", h.search)
	r.Delete("/records/{kind}/{recordID}", h.removeRecord)
	r.Get("/{id}", h.get)
	r.Patch("/{id}", h.edit)
	r.Post("/{id}/attachments", h.addAttachments)
	r.Delete("/{id}", h.remove)
}

// feed answers one page of the feed: ?limit= notes (default
// DefaultPageSize, at most MaxPageSize) before the ?before= cursor, within
// ?only= (budget or notes; all when absent), only pinned notes with
// ?pinned=only, and only pages with ?page=only. Archived notes come only
// with ?archived=include (ADR-0006).
func (h *Handler) feed(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	size := DefaultPageSize
	if v := q.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			n = -1 // refused by spanQuery.parse
		}
		size = n
	}
	span, err := spanQuery{
		Before: q.Get("before"), Only: q.Get("only"), Archived: q.Get("archived"), Pinned: q.Get("pinned"),
		Page: q.Get("page"),
	}.parse(size)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	caller, _ := auth.UserIDFromContext(r.Context())
	p, err := h.Store.Feed(r.Context(), owner, span, owner == caller)
	if err != nil {
		helper.RespondServerError(w, err, "failed to load the feed")
		return
	}
	helper.RespondJSON(w, http.StatusOK, p)
}

// spanQuery is which notes a page of the feed or a search is asked for,
// as sent (see feed).
type spanQuery struct {
	Before   string `json:"before"`
	Only     string `json:"only"`
	Archived string `json:"archived"`
	Pinned   string `json:"pinned"`
	Page     string `json:"page"`
}

// parse reads the span of at most size notes, reporting what is wrong with
// it.
func (q spanQuery) parse(size int) (Span, error) {
	before, only := q.Before, q.Only
	sp := Span{
		Scope: only, WithArchived: q.Archived == "include", OnlyPinned: q.Pinned == "only", OnlyPages: q.Page == "only",
		Size: min(size, MaxPageSize),
	}
	if size < 1 {
		return Span{}, errors.New("limit must be a positive number")
	}
	if before != "" {
		c, err := ParseCursor(before)
		if err != nil {
			return Span{}, errors.New("invalid before cursor")
		}
		sp.Before = &c
	}
	if only != ScopeAll && only != ScopeBudget && only != ScopeNotes {
		return Span{}, errors.New(`only must be "budget" or "notes"`)
	}
	if q.Archived != "" && !sp.WithArchived {
		return Span{}, errors.New(`archived must be "include"`)
	}
	if q.Pinned != "" && !sp.OnlyPinned {
		return Span{}, errors.New(`pinned must be "only"`)
	}
	if q.Page != "" && !sp.OnlyPages {
		return Span{}, errors.New(`page must be "only"`)
	}
	return sp, nil
}

// days answers the dates from ?from= to ?to= (inclusive, YYYY-MM-DD, at
// most MaxDaysRange days) on which the owner has a note that isn't
// archived, counted in the owner's timezone: {"days": ["2026-11-05", …]}.
func (h *Handler) days(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	first, err1 := time.Parse(time.DateOnly, q.Get("from"))
	last, err2 := time.Parse(time.DateOnly, q.Get("to"))
	if err1 != nil || err2 != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "from and to must be dates such as 2026-11-01")
		return
	}
	if last.Before(first) || last.Sub(first) >= MaxDaysRange*24*time.Hour {
		helper.RespondErrorJSON(w, http.StatusBadRequest, fmt.Sprintf("to must be on or after from, at most %d days on", MaxDaysRange-1))
		return
	}
	loc, err := h.Zones.Zone(r.Context(), owner)
	if err != nil {
		helper.RespondServerError(w, err, "failed to read your timezone")
		return
	}
	days, err := h.Store.Days(r.Context(), owner, loc, first, last)
	if err != nil {
		helper.RespondServerError(w, err, "failed to list the days with notes")
		return
	}
	helper.RespondJSON(w, http.StatusOK, map[string][]string{"days": days})
}

// postRequest posts plain text, attachments the web has uploaded (with
// optional text as their caption), or links an expense or income the web
// just created in corefinance. Reminders and cards get their note when
// they are created ("note": "new"). A plain note may be a reply: reply_to
// names the note it answers. id is the id the web picked, and posted_at
// when the note was written (ADR-0007); both are optional.
type postRequest struct {
	ID          *string      `json:"id"`
	PostedAt    *string      `json:"posted_at"`
	Text        string       `json:"text"`
	Attachments *[]string    `json:"attachments"`
	Link        *linkRequest `json:"link"`
	ReplyTo     *string      `json:"reply_to"`
}

type linkRequest struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (h *Handler) post(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req postRequest
	if !decodeBody(w, r, &req) {
		return
	}
	n, ok := newNote(w, req)
	if !ok {
		return
	}
	if req.Link != nil {
		if req.Attachments != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "a linked note takes no attachments")
			return
		}
		if req.ReplyTo != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "only a plain note can be a reply")
			return
		}
		h.postRecord(w, r, owner, n, req)
		return
	}
	uploads, ok := uploadIDs(w, req.Attachments)
	if !ok {
		return
	}
	var replyTo *uuid.UUID
	if req.ReplyTo != nil {
		id, err := uuid.Parse(*req.ReplyTo)
		if err != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, ErrReplyTarget.Error())
			return
		}
		replyTo = &id
	}
	// Blank text is a note of attachments alone; the store refuses it
	// with none.
	text, err := CleanText(req.Text, auth.HasScope(r.Context(), "admin"))
	if err != nil && !errors.Is(err, errBlank) {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	note, created, err := h.Store.Post(r.Context(), owner, n, text, uploads, replyTo)
	if !respondStoreError(w, err, "failed to post note") {
		helper.RespondJSON(w, createdStatus(created), note)
	}
}

// newNote reads a post's id and posted_at, answering 400 for either
// malformed.
func newNote(w http.ResponseWriter, req postRequest) (NewNote, bool) {
	id, given, err := offline.ParseID(req.ID)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return NewNote{}, false
	}
	n := NewNote{ID: id, IDGiven: given}
	if req.PostedAt != nil {
		// The database caps it at its own now.
		at, err := time.Parse(time.RFC3339, *req.PostedAt)
		if err != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "posted_at must be an RFC 3339 time")
			return NewNote{}, false
		}
		n.PostedAt = &at
	}
	return n, true
}

// createdStatus is 201 for a note just created, 200 for one a resend
// found already there.
func createdStatus(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

// uploadIDs reads the attachments a note names: distinct ids, at most
// attachment.MaxPerNote. None named (nil) is a text-only note.
func uploadIDs(w http.ResponseWriter, named *[]string) ([]uuid.UUID, bool) {
	if named == nil {
		return nil, true
	}
	if len(*named) == 0 || len(*named) > attachment.MaxPerNote {
		helper.RespondErrorJSON(w, http.StatusBadRequest,
			"attachments must name 1 to "+strconv.Itoa(attachment.MaxPerNote)+" uploads")
		return nil, false
	}
	ids := make([]uuid.UUID, len(*named))
	seen := map[uuid.UUID]bool{}
	for i, s := range *named {
		id, err := uuid.Parse(s)
		if err != nil || seen[id] {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "attachments must be distinct upload ids")
			return nil, false
		}
		seen[id] = true
		ids[i] = id
	}
	return ids, true
}

func (h *Handler) postRecord(w http.ResponseWriter, r *http.Request, owner uuid.UUID, n NewNote, req postRequest) {
	if req.Text != "" {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "a note has text or a link, not both")
		return
	}
	if !feedlink.CrossService(req.Link.Kind) {
		helper.RespondErrorJSON(w, http.StatusBadRequest,
			`link kind must be "expense" or "income"; reminders and cards get their note as they are created`)
		return
	}
	id, err := uuid.Parse(req.Link.ID)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "link id must be the record's id")
		return
	}
	note, created, err := h.Store.PostRecord(r.Context(), owner, n, req.Link.Kind, id)
	if !respondStoreError(w, err, "failed to post note") {
		helper.RespondJSON(w, createdStatus(created), note)
	}
}

// maxSyncBody bounds a sync request: MaxSyncRecords records of about
// 150 bytes each.
const maxSyncBody = 256 << 10

type syncRequest struct {
	Timezone string `json:"timezone"`
	Records  []struct {
		Kind     string `json:"kind"`
		ID       string `json:"id"`
		Date     string `json:"date"`
		PostedAt string `json:"posted_at"`
		// Timed says posted_at is the record's own time (coreban#30).
		Timed bool `json:"timed"`
	} `json:"records"`
}

type syncResponse struct {
	Created int `json:"created"`
	Moved   int `json:"moved"`
}

// sync gives the caller's budget records their notes (ADR-0005): the web
// sends each expense or income it read from corefinance, with the record's
// date and where a new note for it goes, plus the owner's timezone, which
// decides whether a note is still on its record's date.
func (h *Handler) sync(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req syncRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxSyncBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	loc, err := moment.LoadZone(req.Timezone)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "timezone must be an IANA name such as Asia/Manila")
		return
	}
	if len(req.Records) > MaxSyncRecords {
		helper.RespondErrorJSON(w, http.StatusBadRequest,
			"a sync takes at most "+strconv.Itoa(MaxSyncRecords)+" records")
		return
	}
	records := make([]SyncRecord, 0, len(req.Records))
	for _, rec := range req.Records {
		id, idErr := uuid.Parse(rec.ID)
		date, dateErr := time.Parse(time.DateOnly, rec.Date)
		postedAt, atErr := time.Parse(time.RFC3339, rec.PostedAt)
		switch {
		case !feedlink.CrossService(rec.Kind):
			helper.RespondErrorJSON(w, http.StatusBadRequest, `each record's kind must be "expense" or "income"`)
			return
		case idErr != nil, dateErr != nil, atErr != nil:
			helper.RespondErrorJSON(w, http.StatusBadRequest,
				"each record needs its id, its date (YYYY-MM-DD) and posted_at (RFC 3339)")
			return
		case postedAt.In(loc).Format(time.DateOnly) != date.Format(time.DateOnly):
			helper.RespondErrorJSON(w, http.StatusBadRequest,
				"each record's posted_at must fall on its date in the timezone")
			return
		}
		records = append(records, SyncRecord{Kind: rec.Kind, ID: id, Date: date, PostedAt: postedAt, Timed: rec.Timed})
	}
	created, moved, err := h.Store.Sync(r.Context(), owner, req.Timezone, records)
	if err != nil {
		helper.RespondServerError(w, err, "failed to sync budget notes")
		return
	}
	helper.RespondJSON(w, http.StatusOK, syncResponse{Created: created, Moved: moved})
}

// maxSearchBody bounds a search request: MaxSearchRecords records of
// about 80 bytes each.
const maxSearchBody = 128 << 10

type searchRequest struct {
	Q       string `json:"q"`
	Records []struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"records"`
	spanQuery
	Limit *int `json:"limit"`
}

// search answers one page of the caller's notes matching q, in the same
// shape and order as feed. Live expenses and incomes are matched by the
// web, which names the ones that do (records): coreban can't read them. A
// POST because the names don't fit in a URL.
func (h *Handler) search(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	var req searchRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxSearchBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	words, err := CleanSearch(req.Q)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	size := DefaultPageSize
	if req.Limit != nil {
		size = *req.Limit
	}
	span, err := req.spanQuery.parse(size)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(req.Records) > MaxSearchRecords {
		helper.RespondErrorJSON(w, http.StatusBadRequest,
			"a search takes at most "+strconv.Itoa(MaxSearchRecords)+" records")
		return
	}
	records := make([]RecordRef, 0, len(req.Records))
	for _, rec := range req.Records {
		id, err := uuid.Parse(rec.ID)
		if err != nil || !feedlink.CrossService(rec.Kind) {
			helper.RespondErrorJSON(w, http.StatusBadRequest, `each record needs its kind ("expense" or "income") and id`)
			return
		}
		records = append(records, RecordRef{Kind: rec.Kind, ID: id})
	}
	p, err := h.Store.Search(r.Context(), owner, words, records, span)
	if err != nil {
		helper.RespondServerError(w, err, "failed to search the feed")
		return
	}
	helper.RespondJSON(w, http.StatusOK, p)
}

// removeRecord deletes a budget record's note after the web deleted the
// record from the Budget page: only a note the sync made goes (409 for one
// posted from the Feed).
func (h *Handler) removeRecord(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	kind := chi.URLParam(r, "kind")
	id, err := uuid.Parse(chi.URLParam(r, "recordID"))
	if !feedlink.CrossService(kind) || err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, "note not found")
		return
	}
	if !respondStoreError(w, h.Store.DeleteRecord(r.Context(), owner, kind, id), "failed to delete note") {
		w.WriteHeader(http.StatusNoContent)
	}
}

// editRequest changes a note. edited_at is when the device made the edit
// (RFC 3339, capped at now; absent is now): each field it carries applies
// only where that is no older than the field's last edit (ADR-0007). base
// is the text the device edited text from: an edit made over a newer text
// is merged into it instead (coreban#61).
type editRequest struct {
	Text     *string         `json:"text"`
	Base     *string         `json:"base"`
	Archived *bool           `json:"archived"`
	Pinned   *bool           `json:"pinned"`
	Page     *bool           `json:"page"`
	Front    *string         `json:"front"`
	Snapshot json.RawMessage `json:"snapshot"`
	EditedAt *string         `json:"edited_at"`
}

func (h *Handler) edit(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	var req editRequest
	if !decodeBody(w, r, &req) {
		return
	}
	editedAt, err := offline.Time("edited_at", req.EditedAt, time.Now())
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	e := Edit{Archived: req.Archived, Pinned: req.Pinned, Page: req.Page, EditedAt: editedAt,
		Admin: auth.HasScope(r.Context(), "admin")}
	if req.Snapshot != nil {
		if s := bytes.TrimSpace(req.Snapshot); len(s) == 0 || s[0] != '{' {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "snapshot must be the record as a JSON object")
			return
		}
		e.Snapshot = req.Snapshot
	}
	if req.Front != nil {
		front, err := CleanFront(*req.Front)
		if err != nil {
			helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		e.Front = &front
	}
	if req.Text != nil {
		// Blank clears a caption; the store refuses it on a note with
		// nothing else to show.
		text, err := CleanPageText(*req.Text)
		if err != nil && !errors.Is(err, errBlank) {
			helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
			return
		}
		e.Text = &text
		if req.Base != nil {
			// Cleaned as the text it came from was.
			base, _ := CleanPageText(*req.Base)
			e.Base = &base
		}
	}
	n, err := h.Store.Edit(r.Context(), owner, id, e)
	if !respondStoreError(w, err, "failed to edit note") {
		helper.RespondJSON(w, http.StatusOK, n)
	}
}

// conflicts lists the caller's conflict copies still in the feed
// (coreban#61).
func (h *Handler) conflicts(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	list, err := h.Store.Conflicts(r.Context(), owner)
	if err != nil {
		helper.RespondServerError(w, err, "failed to list conflict copies")
		return
	}
	helper.RespondJSON(w, http.StatusOK, list)
}

// addAttachments gives one of an admin's pages more uploads, as many as
// it needs (coreban#60). Everyone else's notes keep what they were posted
// with.
func (h *Handler) addAttachments(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	if !auth.HasScope(r.Context(), "admin") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "only an admin's page takes attachments after it is posted")
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	var req struct {
		Attachments []uuid.UUID `json:"attachments"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if len(req.Attachments) == 0 {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "attachments must name at least one upload")
		return
	}
	seen := map[uuid.UUID]bool{}
	for _, a := range req.Attachments {
		if seen[a] {
			helper.RespondErrorJSON(w, http.StatusBadRequest, "attachments must be distinct")
			return
		}
		seen[a] = true
	}
	n, err := h.Store.AddAttachments(r.Context(), owner, id, req.Attachments)
	if !respondStoreError(w, err, "failed to add attachments") {
		helper.RespondJSON(w, http.StatusOK, n)
	}
}

// get answers one note as the Feed shows it, archived or not: what the web
// reads to open a note's page.
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	n, err := h.Store.Get(r.Context(), owner, id)
	if !respondStoreError(w, err, "failed to read note") {
		helper.RespondJSON(w, http.StatusOK, n)
	}
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	id, ok := noteID(w, r)
	if !ok {
		return
	}
	if !respondStoreError(w, h.Store.Delete(r.Context(), owner, id), "failed to delete note") {
		w.WriteHeader(http.StatusNoContent)
	}
}

func decodeBody(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxNoteBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return false
	}
	return true
}

// noteID parses {id}; a malformed one answers 404 like any note the owner
// can't see.
func noteID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusNotFound, "note not found")
		return uuid.Nil, false
	}
	return id, true
}

// respondStoreError writes the response for a non-nil store error and
// reports whether it did.
func respondStoreError(w http.ResponseWriter, err error, msg string) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrNotFound):
		helper.RespondErrorJSON(w, http.StatusNotFound, "note not found")
	case errors.Is(err, offline.ErrIDTaken):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrArchived):
		helper.RespondErrorJSON(w, http.StatusConflict, "the note is archived; restore it first")
	case errors.Is(err, ErrLinked):
		helper.RespondErrorJSON(w, http.StatusConflict, "the note shows a linked record; edit the record instead")
	case errors.Is(err, ErrRecordTaken):
		helper.RespondErrorJSON(w, http.StatusConflict, "that record already has a note")
	case errors.Is(err, ErrTextRequired), errors.Is(err, ErrPageNeedsText), errors.Is(err, ErrTooLongForNote), errors.Is(err, ErrNotYourUpload), errors.Is(err, ErrReplyTarget):
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotUploaded):
		helper.RespondErrorJSON(w, http.StatusConflict, "an attachment hasn't finished uploading; try again once it has")
	case errors.Is(err, attachment.ErrNoBucket):
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, ErrNotAPage):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrPostedFromFeed):
		helper.RespondErrorJSON(w, http.StatusConflict, "the note was posted from the Feed; it keeps the record's snapshot")
	case errors.Is(err, ErrTakesNoSnapshot):
		helper.RespondErrorJSON(w, http.StatusConflict, "only an expense or income note takes a snapshot")
	default:
		helper.RespondServerError(w, err, msg)
	}
	return true
}
