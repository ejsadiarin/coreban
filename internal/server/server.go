package server

import (
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ejsadiarin/coreban/internal/alert"
	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/board"
	"github.com/ejsadiarin/coreban/internal/calfeed"
	"github.com/ejsadiarin/coreban/internal/erase"
	"github.com/ejsadiarin/coreban/internal/export"
	"github.com/ejsadiarin/coreban/internal/journal"
	"github.com/ejsadiarin/coreban/internal/linkpreview"
	"github.com/ejsadiarin/coreban/internal/message"
	"github.com/ejsadiarin/coreban/internal/note"
	"github.com/ejsadiarin/coreban/internal/push"
	"github.com/ejsadiarin/coreban/internal/quest"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/savelink"
	"github.com/ejsadiarin/coreban/internal/settings"
	"github.com/ejsadiarin/coreban/internal/vault"
	"github.com/ejsadiarin/coreban/internal/weeks"
)

// Server holds the dependencies for the coreban API.
type Server struct {
	Pool *pgxpool.Pool
	// authenticate establishes the verified identity for everything under
	// /api/coreban. In production it is the gateway token verifier's
	// middleware; tests may inject an identity directly.
	authenticate func(http.Handler) http.Handler
	Boards       *board.Handler
	Settings     *settings.Handler
	// Alerts is how hard the owner's reminders get their attention.
	Alerts    *alert.Handler
	Push      *push.Handler
	Reminders *reminder.Handler
	Quests    *quest.Handler
	// Messages is what Core told the owner (coregateway#212).
	Messages    *message.Handler
	Notes       *note.Handler
	Attachments *attachment.Handler
	Export      *export.Handler
	// Calendars reads the owner's external calendars (coreban#59).
	Calendars *calfeed.Handler
	// Vault is an admin's setting for the page vault (coreban#60).
	Vault *vault.Handler
	// Journal is an admin's Obsidian journal, read from its folder
	// (coregateway#177). Its folders are set by UseJournal.
	Journal *journal.Handler
	// journalForward, when set (ForwardJournal), serves the journal's
	// routes from the journal service instead of Journal.
	journalForward http.Handler
	// Erase deletes everything of a deleted user (coregateway#279).
	Erase *erase.Handler
	// Links reads what a link in a note is about: a Reddit post's title.
	Links *linkpreview.Handler
	// SaveLink makes a page out of a post or article (coregateway#287).
	SaveLink *savelink.Handler
	// Weeks is the clock weekly boards plan and carry over by (ADR-0008),
	// shared by every part that touches cards. Tests may move it.
	Weeks *weeks.Clock
}

// New wires a Server. It panics on a nil authenticate: serving the API
// without identity verification is never an option.
func New(pool *pgxpool.Pool, authenticate func(http.Handler) http.Handler) *Server {
	if authenticate == nil {
		panic("server: authenticate middleware is required")
	}
	settingsStore := &settings.Store{Pool: pool}
	clock := &weeks.Clock{Now: time.Now, Zones: settingsStore}
	reminders := &reminder.Handler{
		Store:    &reminder.Store{Pool: pool},
		Settings: settingsStore,
		Cap:      reminder.DefaultCap,
		Now:      time.Now,
	}
	// Linked reminders render as the Reminders page shows them, with the
	// same clock and cap the server is given.
	notes := &note.Store{Pool: pool, Reminders: reminders.Render, Weeks: clock}
	attachments := &attachment.Store{Pool: pool}
	return &Server{
		Pool:         pool,
		authenticate: authenticate,
		Weeks:        clock,
		Boards:       &board.Handler{Store: &board.Store{Pool: pool, Weeks: clock}, Settings: settingsStore},
		Settings:     &settings.Handler{Store: settingsStore},
		Alerts:       &alert.Handler{Store: &alert.Store{Pool: pool}},
		Push:         &push.Handler{Store: &push.Store{Pool: pool}, Settings: settingsStore},
		Reminders:    reminders,
		Quests:       &quest.Handler{Store: &quest.Store{Pool: pool}, Zones: settingsStore, Now: time.Now},
		Messages:     &message.Handler{Store: &message.Store{Pool: pool}, Zones: settingsStore, Now: time.Now},
		Notes:        &note.Handler{Store: notes, Zones: settingsStore},
		Attachments:  &attachment.Handler{Store: attachments, Quota: attachment.DefaultQuota},
		// The kanban part of the official export (coregateway ADR-0008),
		// held to the same reminder cap.
		Calendars: &calfeed.Handler{Store: &calfeed.Store{Pool: pool, Fetcher: &calfeed.Fetcher{}, Now: time.Now}, Zones: settingsStore},
		Vault:     &vault.Handler{Pool: pool, Now: time.Now},
		Links:     &linkpreview.Handler{},
		SaveLink:  savelink.NewHandler(notes, attachments),
		Erase:     &erase.Handler{Pool: pool},
		Journal:   &journal.Handler{Pool: pool, Folder: &journal.Folder{Now: time.Now, Pool: pool}},
		Export:    &export.Handler{Store: &export.Store{Pool: pool, Now: time.Now, Cap: func() int { return reminders.Cap }, Weeks: clock}},
	}
}

// UseJournal reads the journal's entries from dir and its attachments
// from assets.
func (s *Server) UseJournal(dir, assets string) {
	s.Journal.Folder.Dir, s.Journal.Folder.Assets = dir, assets
}

// ForwardJournal serves the journal's routes from the journal service at
// target instead of a folder of this process's own (coreban#71).
func (s *Server) ForwardJournal(target *url.URL) {
	s.journalForward = journal.Forward(target)
}

// UseAttachments keeps attachments in b, holding each owner (admins
// aside) to quota bytes (0: none). Without it, uploads answer 503.
func (s *Server) UseAttachments(b *attachment.Bucket, quota int64) {
	s.Attachments.Bucket, s.Attachments.Quota = b, quota
	s.Notes.Store.Bucket = b
	s.SaveLink.Bucket, s.SaveLink.Quota = b, quota
	s.Export.Store.Bucket, s.Export.Quota = b, quota
}

// UseCleaner wakes c whenever a deleted note queues files for deletion.
func (s *Server) UseCleaner(c *attachment.Cleaner) {
	s.Notes.Store.FilesQueued = c.Wake
	s.Erase.FilesQueued = c.Wake
}
