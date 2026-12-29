// Package erase deletes everything a deleted user owned here (coregateway#279).
package erase

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/auth"
	"github.com/ejsadiarin/coreban/internal/helper"
)

// Scope is what a token needs to erase its own user's data. Only the gateway
// mints it, for a user whose deletion is due; no session or API key can hold
// it.
const Scope = "gateway:erase"

// tables hold rows by owner_id, in the order they go: notes before the boards
// and reminders they link, so nothing is snapshotted into a note about to go.
// Deleting an attachment's row queues its files for the cleaner, so
// attachment_deletions is left alone (see kept).
var tables = []string{
	"messages", "push_subscriptions", "vault_pages", "vault_attachments", "note_conflicts",
	"attachments", "notes", "reminders", "quests", "quest_alerts", "calendar_feeds",
	"alert_settings", "boards", "owner_settings",
}

// singletons are one row for everyone, naming who holds it.
var singletons = []string{"vault", "journal"}

// kept still names the owner afterwards, until its files are deleted.
var kept = []string{"attachment_deletions"}

// Handler serves DELETE /api/coreban/owner.
type Handler struct {
	Pool *pgxpool.Pool
	// FilesQueued wakes the attachment cleaner. nil: it finds the files at its
	// next round.
	FilesQueued func()
}

// ServeHTTP erases the token's own user, and nobody else: it takes no id, and
// refuses a token that acts for another. Safe to repeat.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	owner, ok := auth.UserIDFromContext(r.Context())
	if !ok || owner == uuid.Nil || !auth.HasScope(r.Context(), Scope) {
		helper.RespondErrorJSON(w, http.StatusForbidden, "only the gateway erases a user")
		return
	}
	if _, acting := auth.ActAsFromContext(r.Context()); acting {
		helper.RespondErrorJSON(w, http.StatusForbidden, "erasing never acts for another user")
		return
	}
	n, err := Owner(r.Context(), h.Pool, owner)
	if err != nil {
		slog.Error("erase: failed", "error", err, "owner", owner)
		helper.RespondErrorJSON(w, http.StatusInternalServerError, "couldn't erase this user's data")
		return
	}
	slog.Info("erase: done", "owner", owner, "rows", n)
	if h.FilesQueued != nil {
		h.FilesQueued()
	}
	w.WriteHeader(http.StatusNoContent)
}

// Owner deletes every row of owner's, all or nothing, and returns how many.
// Rows without an owner column of their own go with the row they belong to.
func Owner(ctx context.Context, pool *pgxpool.Pool, owner uuid.UUID) (int64, error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var rows int64
	for _, table := range tables {
		if table == "boards" {
			// A column can't go while a card is in it.
			if _, err := tx.Exec(ctx, "DELETE FROM cards WHERE board_id IN (SELECT id FROM boards WHERE owner_id = $1)", owner); err != nil {
				return 0, fmt.Errorf("cards: %w", err)
			}
		}
		tag, err := tx.Exec(ctx, "DELETE FROM "+table+" WHERE owner_id = $1", owner)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", table, err)
		}
		rows += tag.RowsAffected()
	}
	// One row each, shared by everyone. The files on disk stay.
	for _, table := range singletons {
		if _, err := tx.Exec(ctx, "UPDATE "+table+" SET owner_id = NULL, bound_at = NULL WHERE owner_id = $1", owner); err != nil {
			return 0, fmt.Errorf("%s: %w", table, err)
		}
	}
	return rows, tx.Commit(ctx)
}
