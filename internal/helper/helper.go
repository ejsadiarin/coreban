package helper

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/ejsadiarin/coreban/internal/auth"
)

func RespondJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if data != nil {
		if err := json.NewEncoder(w).Encode(data); err != nil {
			slog.Info("failed to encode response", "error", err.Error())
		}
	}
}

func RespondErrorJSON(w http.ResponseWriter, status int, message string) {
	RespondJSON(w, status, map[string]string{"error": message})
}

// GetUserID resolves the verified caller identity. It writes 401 when no
// identity was established and the handler must stop.
func GetUserID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, ok := auth.UserIDFromContext(r.Context())
	if !ok {
		RespondErrorJSON(w, http.StatusUnauthorized, "valid internal credentials are required")
		return uuid.Nil, false
	}
	return id, true
}

// ResolveTargetUser is for GET/HEAD handlers only: writes are always bound
// to the caller and must use GetUserID instead.
//
// ResolveTargetUser resolves act_as delegation: an admin-scoped caller with
// a signed act_as claim reads as the target, everyone else reads as
// themselves. The raw query param is never trusted.
func ResolveTargetUser(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	if target, ok := auth.ActAsFromContext(r.Context()); ok && auth.HasScope(r.Context(), "admin") {
		return target, true
	}
	return GetUserID(w, r)
}

// RespondServerError answers 500 with msg and logs why, with the request's id,
// so the gateway's log line for it leads to the cause (coregateway#283, F9).
// Journal handlers don't use it: their errors can name files.
//
// A row the database's own rules refuse (SQLSTATE class 23) answers 422: it
// would be refused every time, and the web sends a 5xx again for good,
// holding the board's later writes behind it (coregateway#283, D6).
func RespondServerError(w http.ResponseWriter, err error, msg string) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && strings.HasPrefix(pg.Code, "23") {
		slog.Error("the database refused a row", "request_id", w.Header().Get("X-Request-ID"), "answer", msg, "error", err)
		RespondErrorJSON(w, http.StatusUnprocessableEntity, msg+": the database doesn't accept it")
		return
	}
	slog.Error("request failed", "request_id", w.Header().Get("X-Request-ID"), "answer", msg, "error", err)
	RespondErrorJSON(w, http.StatusInternalServerError, msg)
}
