// Command server runs the Personal Cloud backend API.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/activity"
	"github.com/personal-cloud/personal-cloud/backend/internal/admin"
	"github.com/personal-cloud/personal-cloud/backend/internal/audit"
	"github.com/personal-cloud/personal-cloud/backend/internal/auth"
	"github.com/personal-cloud/personal-cloud/backend/internal/blobcrypt"
	"github.com/personal-cloud/personal-cloud/backend/internal/blobstore"
	"github.com/personal-cloud/personal-cloud/backend/internal/config"
	"github.com/personal-cloud/personal-cloud/backend/internal/database"
	"github.com/personal-cloud/personal-cloud/backend/internal/files"
	"github.com/personal-cloud/personal-cloud/backend/internal/logging"
	"github.com/personal-cloud/personal-cloud/backend/internal/objstore"
	"github.com/personal-cloud/personal-cloud/backend/internal/presence"
	"github.com/personal-cloud/personal-cloud/backend/internal/server"
	"github.com/personal-cloud/personal-cloud/backend/internal/sharing"
	"github.com/personal-cloud/personal-cloud/backend/internal/syncapi"
)

// version is overridden at build time: -ldflags "-X main.version=1.2.3"
var version = "dev"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "fatal:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	log, err := logging.New(os.Stdout, cfg.LogLevel, cfg.LogFormat)
	if err != nil {
		return err
	}
	log = log.With("service", "personal-cloud-backend", "version", version)

	if !cfg.CookieSecure {
		log.Warn("COOKIE_SECURE is false: session cookies will be sent over plain HTTP. Use only for local development or behind a trusted TLS-terminating proxy.")
	}
	if !cfg.AllowRegistration {
		log.Info("public registration is disabled; only the first account (administrator) can be created")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := database.Connect(ctx, cfg.DatabaseURL, cfg.DBMaxConns, log)
	if err != nil {
		return err
	}
	defer pool.Close()

	if cfg.MigrateOnStart {
		if err := database.Migrate(ctx, pool, log); err != nil {
			return err
		}
	}

	hasher := auth.NewHasher(auth.Argon2Params{
		MemoryKiB:   cfg.Argon2.MemoryKiB,
		Iterations:  cfg.Argon2.Iterations,
		Parallelism: cfg.Argon2.Parallelism,
	})
	authSvc, err := auth.NewService(auth.NewPostgresStore(pool, auth.WithIdleTTL(cfg.SessionIdleTTL)), hasher, auth.Config{
		SessionTTL:       cfg.SessionTTL,
		RegistrationOpen: cfg.AllowRegistration,
	})
	if err != nil {
		return err
	}

	blobFS, err := blobstore.Open(cfg.StorageDir)
	if err != nil {
		return err
	}
	var keys *blobcrypt.Keyring
	if cfg.EncryptionKeyFile != "" {
		if keys, err = blobcrypt.LoadKeyFile(cfg.EncryptionKeyFile); err != nil {
			return err
		}
		log.Info("encryption at rest enabled for new files (server-side; this is not end-to-end encryption)", "key_id", keys.ActiveKeyID())
	}
	if keys == nil {
		// Never start in a state where stored data cannot be read.
		encrypted, err := objstore.HasEncryptedObjects(ctx, pool)
		if err != nil {
			return err
		}
		if encrypted {
			return errors.New("the database lists encrypted files but ENCRYPTION_KEY_FILE is not set; refusing to start. Restore the key file (see docs/admin.md)")
		}
	}
	blobs := objstore.New(blobFS, pool, objstore.Options{Dedup: cfg.Dedup, Keys: keys}, log)
	log.Info("object store ready", "deduplication", cfg.Dedup, "encryption_at_rest", keys != nil)
	filesSvc := files.NewService(
		files.NewPostgresStore(pool, cfg.UserQuotaBytes, files.WithVersionLimit(cfg.VersionRetentionCount)),
		blobs, log,
		files.WithTrashRetention(cfg.TrashRetention), files.WithVersionMaxAge(cfg.VersionRetentionAge),
	)
	log.Info("file storage ready", "dir", cfg.StorageDir, "default_user_quota_bytes", cfg.UserQuotaBytes,
		"version_limit", cfg.VersionRetentionCount, "version_max_age", cfg.VersionRetentionAge, "trash_retention", cfg.TrashRetention)
	uploads, err := files.NewUploads(filesSvc, pool, filepath.Join(cfg.StorageDir, "uploads"), keys, files.UploadOptions{
		MaxChunk: cfg.UploadMaxChunk, TTL: cfg.UploadSessionTTL, MaxPerUser: cfg.UploadMaxSessionsUser,
	}, log)
	if err != nil {
		return err
	}
	sharingSvc := sharing.NewService(sharing.NewStore(pool), filesSvc, hasher, sharing.Config{
		AppOrigin: cfg.AppOrigin, DefaultExpiry: cfg.ShareDefaultExpiry, MaxExpiry: cfg.ShareMaxExpiry, CookieSecure: cfg.CookieSecure,
	}, log)
	activityStore := activity.NewStore(pool)

	syncStore := syncapi.NewStore(pool)
	syncHub := syncapi.NewHub(pool, log)
	presenceSvc := presence.New(pool, syncHub, presence.Config{WebIdle: cfg.PresenceWebIdle})
	auditStore := audit.NewStore(pool, log)
	maint := admin.NewMaintenance(10 * time.Minute)
	feat := admin.Features{
		EncryptionAtRest: keys != nil, Deduplication: cfg.Dedup, RateLimiting: cfg.RateLimitPerMin > 0 || cfg.AuthRateLimitPerMin > 0,
		HSTS: cfg.HSTS, SessionIdleTTL: int64(cfg.SessionIdleTTL.Seconds()), SecureCookies: cfg.CookieSecure,
		HTTPSOrigin: strings.HasPrefix(cfg.AppOrigin, "https://"),
	}
	if keys != nil {
		feat.EncryptionKeyID = keys.ActiveKeyID()
	}
	adminH := admin.NewHandler(authSvc, pool, presenceSvc, activityStore, cfg.UserQuotaBytes, log).Extend(admin.Ext{
		Audit: auditStore, Uploads: uploads, Blobs: blobs, Sync: syncStore, StorageDir: cfg.StorageDir,
		Version: version, Started: time.Now(), Maintenance: maint, Features: feat,
	})

	go purgeExpiredSessions(ctx, authSvc, log)
	go runMaintenance(ctx, filesSvc, sharingSvc, activityStore, cfg.ActivityRetention, syncStore, uploads, auditStore, cfg.AuditRetention, authSvc, cfg.SessionIdleTTL, maint, log)
	go syncHub.Run(ctx)

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: server.New(server.Deps{
			Config:   cfg,
			Log:      log,
			Auth:     authSvc,
			Files:    filesSvc,
			Sharing:  sharingSvc,
			Activity: activityStore,
			Pinger:   pool,
			Version:  version,

			Uploads:   uploads,
			Audit:     auditStore,
			Admin:     adminH,
			SyncStore: syncStore,
			SyncHub:   syncHub,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", cfg.HTTPAddr, "env", cfg.Env, "app_origin", cfg.AppOrigin)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return fmt.Errorf("http server: %w", err)
	case <-ctx.Done():
		log.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	log.Info("server stopped")
	return nil
}

func purgeExpiredSessions(ctx context.Context, svc *auth.Service, log *slog.Logger) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			n, err := svc.PurgeExpiredSessions(ctx)
			if err != nil {
				log.Error("purge expired sessions failed", "error", err)
				continue
			}
			if n > 0 {
				log.Info("purged expired sessions", "count", n)
			}
		}
	}
}

func runMaintenance(ctx context.Context, svc *files.Service, shares *sharing.Service, act *activity.Store, activityKeep time.Duration, syncs *syncapi.Store, uploads *files.Uploads, auditLog *audit.Store, auditKeep time.Duration, authSvc *auth.Service, idle time.Duration, status *admin.Maintenance, log *slog.Logger) {
	pass := func() {
		svc.Maintain(ctx)
		uploads.Maintain(ctx)
		shares.Maintain(ctx)
		if n, err := authSvc.ExpireIdleSessions(ctx, idle); err != nil {
			log.Error("idle session cleanup failed", "error", err)
		} else if n > 0 {
			log.Info("idle sessions ended", "count", n)
		}
		if n, err := auditLog.Prune(ctx, auditKeep); err != nil {
			log.Error("audit log cleanup failed", "error", err)
		} else if n > 0 {
			log.Info("old audit entries removed", "count", n)
		}
		status.Done()
		if n, err := syncs.PruneTombstones(ctx, time.Now().Add(-syncapi.TombstoneRetention)); err != nil {
			log.Error("sync history cleanup failed", "error", err)
		} else if n > 0 {
			log.Info("old sync tombstones removed", "count", n)
		}
		if activityKeep > 0 {
			if n, err := act.Purge(ctx, time.Now().Add(-activityKeep)); err != nil {
				log.Error("activity cleanup failed", "error", err)
			} else if n > 0 {
				log.Info("old activity entries removed", "count", n)
			}
		}
	}
	pass()
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			pass()
		}
	}
}
