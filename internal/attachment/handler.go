package attachment

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/auth"
	dbgen "github.com/ejsadiarin/coreban/internal/db/sqlc"
	"github.com/ejsadiarin/coreban/internal/helper"
	"github.com/ejsadiarin/coreban/internal/offline"
)

const maxRequestBody = 4 << 10

// Handler gives the web upload links. Posting a note names the uploads
// (note package); the Feed shows them.
type Handler struct {
	Store *Store
	// Bucket is nil when no bucket is configured: uploads wait (503).
	Bucket *Bucket
	// Quota is how many bytes one owner may store (0: no quota). Admins
	// have none.
	Quota int64
}

// Mount registers the attachment routes on r.
func (h *Handler) Mount(r chi.Router) {
	r.Post("/", h.reserve)
}

func (h *Handler) reserve(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.GetUserID(w, r)
	if !ok {
		return
	}
	if auth.HasScope(r.Context(), "guest") {
		helper.RespondErrorJSON(w, http.StatusForbidden, "demo accounts can't upload attachments")
		return
	}
	if h.Bucket == nil {
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, ErrNoBucket.Error())
		return
	}
	var req struct {
		Request
		// ID is the id the web picked (ADR-0007); optional.
		ID *string `json:"id"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBody)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, "invalid request body")
		return
	}
	id, given, err := offline.ParseID(req.ID)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusBadRequest, err.Error())
		return
	}
	if given {
		// A resend gets its reservation back, signed afresh for the file
		// it declared then.
		row, found, err := h.Store.Get(r.Context(), owner, id)
		if err != nil {
			helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to reserve the upload")
			return
		}
		if found {
			h.respond(w, r, http.StatusOK, row)
			return
		}
	}
	admin := auth.HasScope(r.Context(), "admin")
	if refused := req.Check(admin); refused != nil {
		status := http.StatusBadRequest
		if refused.TooLarge {
			status = http.StatusRequestEntityTooLarge
		}
		helper.RespondErrorJSON(w, status, refused.Reason)
		return
	}
	quota := h.Quota
	if admin {
		quota = 0
	}
	// Links are signed before the row is kept, so a failure leaves no
	// reservation the web never heard of counting toward the quota.
	res, err := h.sign(r, owner, id, req.ContentType, req.Size, req.Poster != nil, posterSize(req.Request))
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to sign the upload")
		return
	}
	row, created, err := h.Store.Reserve(r.Context(), owner, id, req.Request, quota)
	var over *QuotaError
	switch {
	case errors.As(err, &over):
		helper.RespondErrorJSON(w, http.StatusConflict, over.Error())
	case errors.Is(err, offline.ErrIDTaken):
		helper.RespondErrorJSON(w, http.StatusConflict, err.Error())
	case err != nil:
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to reserve the upload")
	case !created:
		// A resend that raced the first send: sign for the row kept.
		h.respond(w, r, http.StatusOK, row)
	default:
		helper.RespondJSON(w, http.StatusCreated, res)
	}
}

func posterSize(r Request) int64 {
	if r.Poster == nil {
		return 0
	}
	return r.Poster.Size
}

// sign makes the upload links for attachment id of owner: its file, and
// its poster when it has one.
func (h *Handler) sign(r *http.Request, owner, id uuid.UUID, contentType string, size int64, poster bool, posterBytes int64) (Reservation, error) {
	expires := time.Now().Add(UploadLinkTTL).UTC()
	res := Reservation{ID: id, ExpiresAt: &expires}
	l, err := h.Bucket.UploadLink(r.Context(), Key(owner, id), contentType, size)
	if err != nil {
		return Reservation{}, err
	}
	res.Upload = &l
	if poster {
		l, err := h.Bucket.UploadLink(r.Context(), PosterKey(owner, id), PosterContentType, posterBytes)
		if err != nil {
			return Reservation{}, err
		}
		res.PosterUpload = &l
	}
	return res, nil
}

// respond answers with the reservation row already kept, signed afresh,
// or without links once a note has taken it: a posted file never changes.
func (h *Handler) respond(w http.ResponseWriter, r *http.Request, status int, row dbgen.Attachment) {
	if row.NoteID.Valid {
		helper.RespondJSON(w, status, Reservation{ID: row.ID, Posted: true})
		return
	}
	res, err := h.sign(r, row.OwnerID, row.ID, row.ContentType, row.SizeBytes, row.PosterBytes.Valid, row.PosterBytes.Int64)
	if err != nil {
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "failed to sign the upload")
		return
	}
	helper.RespondJSON(w, status, res)
}
