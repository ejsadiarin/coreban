// Command coreban-api serves coreban's API behind the gateway. Run with the
// argument `migrate` to apply pending migrations to MIGRATION_URL and exit,
// `vault` to run the coreban-vault-worker, which keeps an admin's pages
// as Markdown files in VAULT_DIR (coreban#60), or `journal` to serve the
// journal from JOURNAL_DIR for coreban-api to forward to (coreban#71).
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	// The runtime image ships without zoneinfo; embed it so every zone a
	// token asserts loads the same everywhere.
	_ "time/tzdata"

	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/ejsadiarin/coreban/internal/attachment"
	"github.com/ejsadiarin/coreban/internal/auth"
	"github.com/ejsadiarin/coreban/internal/calfeed"
	"github.com/ejsadiarin/coreban/internal/config"
	"github.com/ejsadiarin/coreban/internal/db"
	"github.com/ejsadiarin/coreban/internal/push"
	"github.com/ejsadiarin/coreban/internal/quest"
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/server"
	"github.com/ejsadiarin/coreban/internal/vault"
)

// shutdownGrace is how long serve waits, after SIGTERM, for requests under
// way to finish. k3s sends SIGKILL 30 s after SIGTERM by default.
const shutdownGrace = 20 * time.Second

func main() {
	// SIGTERM (a rolling update, `docker compose up` recreating the
	// container) and Ctrl-C end ctx, so every loop stops where it safely can.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	cfg := config.Load()

	run := serve
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "migrate":
			run = migrate
		case "vault":
			run = keepVault
		case "journal":
			run = serveJournal
		}
	}
	err := run(ctx, cfg)
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		err = nil // asked to stop
	}
	if err != nil {
		slog.Error("coreban-api: exiting", "error", err)
		stop()
		os.Exit(1)
	}
	slog.Info("coreban-api: stopped")
}

func serve(ctx context.Context, cfg *config.Config) error {
	if err := cfg.ValidateServe(); err != nil {
		return err
	}

	// Fail closed before touching anything else: without the gateway's
	// signing keys nothing can be served.
	verifier, err := auth.NewVerifier(auth.Config{
		Issuer:   cfg.JWTIssuer,
		Audience: cfg.JWTAudience,
		JWKSURL:  cfg.JWTJWKSURL,
	})
	if err != nil {
		return fmt.Errorf("establish JWT verification: %w", err)
	}

	pool, err := openPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	// The background loops run until ctx ends; serve waits for them, so a
	// reminder already claimed is sent and recorded before the process exits.
	var loops sync.WaitGroup
	defer loops.Wait()
	ctx, stopLoops := context.WithCancel(ctx) // also when serve fails
	defer stopLoops()

	api := server.New(pool, verifier.Middleware)
	api.Reminders.Cap = cfg.ReminderCap
	if cfg.JournalURL != "" {
		target, _ := url.Parse(cfg.JournalURL) // checked by ValidateServe
		api.ForwardJournal(target)
		slog.Info("coreban-api: the journal is served by the journal service", "url", cfg.JournalURL)
	} else {
		api.UseJournal(cfg.JournalDir, cfg.JournalAssetsDir)
	}
	if cfg.Bucket.Endpoint == "" {
		slog.Warn("coreban-api: S3_ENDPOINT is not set; attachments are off")
	} else {
		bucket, err := attachment.NewBucket(cfg.Bucket)
		if err != nil {
			return err
		}
		api.UseAttachments(bucket, cfg.AttachmentQuota)
		cleaner := attachment.NewCleaner(pool, bucket, time.Now)
		api.UseCleaner(cleaner)
		loops.Go(func() { cleaner.Run(ctx) })
	}
	// Reminders go to every target an owner has: their ntfy topic, when
	// coreban has an ntfy server, and each device subscribed to Web Push.
	targets := reminder.Targets{{Name: "web push", Notifier: &push.Sender{Store: api.Push.Store}}}
	if cfg.NtfyURL == "" {
		slog.Warn("coreban-api: NTFY_URL is not set; reminders go by Web Push only")
	} else {
		targets = append(reminder.Targets{{Name: "ntfy", Notifier: &reminder.Ntfy{URL: cfg.NtfyURL, Token: cfg.NtfyToken}}}, targets...)
	}
	dispatcher := reminder.NewDispatcher(pool, targets, time.Now)
	dispatcher.Source = &quest.Alerts{Store: api.Quests.Store}
	api.Reminders.Changed = dispatcher.Wake
	api.Quests.Changed = dispatcher.Wake
	api.Alerts.Changed = dispatcher.Wake
	api.Reminders.Notifier = targets
	api.Settings.Changed = dispatcher.Wake
	api.Push.Changed = dispatcher.Wake
	loops.Go(func() { dispatcher.Run(ctx) })
	// Calendar feeds are fetched in the background as they come due.
	syncer := calfeed.NewSyncer(api.Calendars.Store)
	loops.Go(func() { syncer.Run(ctx) })

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           api.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
	}
	slog.Info("coreban-api listening", "port", cfg.Port)
	return listen(ctx, srv)
}

// serveJournal runs the journal service (coreban#71): the only process
// that reads and writes the journal's folders, so it runs on the node that
// holds them, and coreban-api, holding none, can run anywhere. Several may
// run on that node: each write takes the journal's database lock.
func serveJournal(ctx context.Context, cfg *config.Config) error {
	if err := cfg.ValidateJournal(); err != nil {
		return err
	}
	verifier, err := auth.NewVerifier(auth.Config{
		Issuer:   cfg.JWTIssuer,
		Audience: cfg.JWTAudience,
		JWKSURL:  cfg.JWTJWKSURL,
	})
	if err != nil {
		return fmt.Errorf("establish JWT verification: %w", err)
	}
	pool, err := openPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	api := server.New(pool, verifier.Middleware)
	api.UseJournal(cfg.JournalDir, cfg.JournalAssetsDir)
	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           api.JournalRoutes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
	}
	slog.Info("coreban-journal listening", "port", cfg.Port, "dir", cfg.JournalDir)
	return listen(ctx, srv)
}

// listen serves srv until ctx ends, then lets requests under way finish
// for up to shutdownGrace.
func listen(ctx context.Context, srv *http.Server) error {
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	select {
	case err := <-served:
		return err // never listened
	case <-ctx.Done():
	}
	// Stop taking requests and let those under way finish. The caller's
	// deferred calls then wait for its loops (already told to stop by ctx)
	// and close the pool.
	slog.Info("coreban-api: shutting down")
	shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(shut); err != nil {
		return fmt.Errorf("shut down: %w", err)
	}
	return nil
}

// keepVault runs the coreban-vault-worker: one replica, on the machine
// whose disk holds VAULT_DIR, as the user who owns that folder.
func keepVault(ctx context.Context, cfg *config.Config) error {
	if cfg.DatabaseURL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	pool, err := openPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	// The worker serves nothing: its stores come from the API's wiring,
	// behind a door that lets nobody in.
	api := server.New(pool, func(http.Handler) http.Handler { return http.NotFoundHandler() })
	w := &vault.Worker{Pool: pool, Notes: api.Notes.Store, Attachments: api.Attachments.Store, Dir: cfg.VaultDir}
	if cfg.Bucket.Endpoint == "" {
		slog.Warn("coreban-vault-worker: S3_ENDPOINT is not set; attachments stay out of the vault")
	} else {
		bucket, err := attachment.NewBucket(cfg.Bucket)
		if err != nil {
			return err
		}
		api.UseAttachments(bucket, cfg.AttachmentQuota)
		w.Bucket = bucket
	}
	slog.Info("coreban-vault-worker starting", "dir", cfg.VaultDir)
	return w.Run(ctx)
}

func openPool(ctx context.Context, databaseURL string) (*pgxpool.Pool, error) {
	pcfg, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("invalid DATABASE_URL: %w", err)
	}
	pcfg.MaxConns = 20
	pcfg.MinConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, pcfg)
	if err != nil {
		return nil, fmt.Errorf("create pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping database: %w", err)
	}
	if err := db.CheckVersion(pingCtx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

func migrate(ctx context.Context, cfg *config.Config) error {
	if err := cfg.ValidateMigrate(); err != nil {
		return err
	}
	conn, err := sql.Open("pgx", cfg.MigrationURL)
	if err != nil {
		return err
	}
	defer conn.Close()
	if err := db.Migrate(ctx, conn); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	slog.Info("coreban-api: migrations applied")
	return nil
}
