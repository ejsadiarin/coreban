package server

import (
	"cmp"
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/ejsadiarin/coreban/internal/helper"
)

// Routes builds the HTTP router. Paths match what the gateway forwards
// unchanged: everything lives under /api/coreban, except the
// unauthenticated liveness check at /health.
func (s *Server) Routes() chi.Router {
	r := chi.NewRouter()
	r.Use(requestIDMiddleware)
	r.Use(slogMiddleware)
	r.Use(middleware.Recoverer)
	// Probes and clients may send HEAD; serve it from the GET route.
	r.Use(middleware.GetHead)

	r.Get("/health", s.liveness)

	r.Route("/api/coreban", func(r chi.Router) {
		r.Use(s.authenticate)
		r.Use(s.Settings.SeeZones)
		// A deleted user's data; the gateway only (coregateway#279).
		r.Method(http.MethodDelete, "/owner", s.Erase)
		r.Get("/health", s.readiness)
		r.Route("/boards", s.Boards.Mount)
		r.Route("/settings", s.Settings.Mount)
		r.Route("/alerts", s.Alerts.Mount)
		r.Route("/push", s.Push.Mount)
		r.Route("/reminders", s.Reminders.Mount)
		r.Route("/quests", s.Quests.Mount)
		r.Route("/messages", func(r chi.Router) {
			s.Messages.Mount(r)
			r.Post("/money", s.Reminders.Money)
		})
		r.Route("/notes", s.Notes.Mount)
		r.Route("/attachments", s.Attachments.Mount)
		r.Route("/calendars", s.Calendars.Mount)
		r.Route("/vault", s.Vault.Mount)
		r.Route("/links", func(r chi.Router) {
			s.Links.Mount(r)
			s.SaveLink.Mount(r)
		})
		if s.journalForward != nil {
			r.Mount("/journal", s.journalForward)
		} else {
			r.Route("/journal", s.Journal.Mount)
		}
		s.Export.Mount(r)
	})

	return r
}

// JournalRoutes builds the journal service's router (`coreban-api
// journal`, coreban#71): the unauthenticated liveness check, and the
// journal's routes under the same paths as the API's, behind the same
// token check. coreban-api forwards them here unchanged.
func (s *Server) JournalRoutes() chi.Router {
	r := chi.NewRouter()
	r.Use(requestIDMiddleware)
	r.Use(slogMiddleware)
	r.Use(middleware.Recoverer)
	r.Use(middleware.GetHead)

	r.Get("/health", s.liveness)
	r.Route("/api/coreban/journal", func(r chi.Router) {
		r.Use(s.authenticate)
		s.Journal.Mount(r)
	})
	return r
}

// liveness answers probes without a token and without touching the
// database.
func (s *Server) liveness(w http.ResponseWriter, _ *http.Request) {
	helper.RespondJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// readiness is the verified health check the gateway runbook calls through
// the proxy: it proves the whole chain (gateway token accepted, database
// reachable) and echoes the owner the request resolves to.
func (s *Server) readiness(w http.ResponseWriter, r *http.Request) {
	owner, ok := helper.ResolveTargetUser(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.Pool.Ping(ctx); err != nil {
		slog.Error("readiness: database unreachable", "error", err)
		helper.RespondErrorJSON(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	helper.RespondJSON(w, http.StatusOK, map[string]string{"status": "ok", "owner": owner.String()})
}

func requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if id == "" {
			id = r.Header.Get("X-Correlation-ID")
		}
		if id == "" {
			id = uuid.New().String()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r)
	})
}

func slogMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", cmp.Or(ww.Status(), http.StatusOK),
			"request_id", w.Header().Get("X-Request-ID"),
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}
