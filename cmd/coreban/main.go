// Command coreban-api serves coreban's API behind the gateway. Run with the
// argument `migrate` to apply pending migrations to MIGRATION_URL and exit,
// or `vault` to run the coreban-vault-worker, which keeps an admin's pages
// as Markdown files in VAULT_DIR (coreban#60).
package main

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net/http"
	"os"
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
	"github.com/ejsadiarin/coreban/internal/reminder"
	"github.com/ejsadiarin/coreban/internal/server"
	"github.com/ejsadiarin/coreban/internal/vault"
)

func main() {
	ctx := context.Background()
	cfg := config.Load()

	run := serve
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "migrate":
			run = migrate
		case "vault":
			run = keepVault
		}
	}
	if err := run(ctx, cfg); err != nil {
		slog.Error("coreban-api: exiting", "error", err)
		os.Exit(1)
	}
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

	api := server.New(pool, verifier.Middleware)
	api.Reminders.Cap = cfg.ReminderCap
	api.UseJournal(cfg.JournalDir, cfg.JournalAssetsDir)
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
		go cleaner.Run(ctx)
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
	api.Reminders.Changed = dispatcher.Wake
	api.Settings.Changed = dispatcher.Wake
	api.Push.Changed = dispatcher.Wake
	go dispatcher.Run(ctx)
	// Calendar feeds are fetched in the background as they come due.
	go calfeed.NewSyncer(api.Calendars.Store).Run(ctx)

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           api.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       time.Minute,
	}
	slog.Info("coreban-api listening", "port", cfg.Port)
	return srv.ListenAndServe()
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
