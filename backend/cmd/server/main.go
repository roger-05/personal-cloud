// Command server runs the Personal Cloud backend API.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
	"github.com/roger-05/personal-cloud/backend/internal/admin"
	"github.com/roger-05/personal-cloud/backend/internal/audit"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/blobcrypt"
	"github.com/roger-05/personal-cloud/backend/internal/blobstore"
	"github.com/roger-05/personal-cloud/backend/internal/config"
	"github.com/roger-05/personal-cloud/backend/internal/database"
	"github.com/roger-05/personal-cloud/backend/internal/files"
	"github.com/roger-05/personal-cloud/backend/internal/grants"
	"github.com/roger-05/personal-cloud/backend/internal/links"
	"github.com/roger-05/personal-cloud/backend/internal/logging"
	"github.com/roger-05/personal-cloud/backend/internal/objstore"
	"github.com/roger-05/personal-cloud/backend/internal/presence"
	"github.com/roger-05/personal-cloud/backend/internal/server"
	"github.com/roger-05/personal-cloud/backend/internal/sharing"
	"github.com/roger-05/personal-cloud/backend/internal/syncapi"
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
	sealSecret, err := loadSharingSecret(cfg)
	if err != nil {
		return err
	}
	sealer, err := grants.NewSealer(sealSecret)
	if err != nil {
		return err
	}
	grantStore := grants.NewStore(pool, sealer)

	syncStore := syncapi.NewStore(pool)
	syncHub := syncapi.NewHub(pool, log)
	presenceSvc := presence.New(pool, syncHub, presence.Config{WebIdle: cfg.PresenceWebIdle})
	auditStore := audit.NewStore(pool, log)
	maint := admin.NewMaintenance(maintenanceEvery)
	feat := admin.Features{
		EncryptionAtRest: keys != nil, Deduplication: cfg.Dedup, RateLimiting: cfg.RateLimitPerMin > 0 || cfg.AuthRateLimitPerMin > 0,
		HSTS: cfg.HSTS, SessionIdleTTL: int64(cfg.SessionIdleTTL.Seconds()), SecureCookies: cfg.CookieSecure,
		HTTPSOrigin: strings.HasPrefix(cfg.AppOrigin, "https://"),
	}
	if keys != nil {
		feat.EncryptionKeyID = keys.ActiveKeyID()
	}
	adminH := admin.NewHandler(authSvc, pool, presenceSvc, activityStore, cfg.UserQuotaBytes, admin.Ext{
		Audit: auditStore, Uploads: uploads, Blobs: blobs, Sync: syncStore, StorageDir: cfg.StorageDir,
		Version: version, Started: time.Now(), Maintenance: maint, Features: feat,
	}, log)

	jobs := []func(context.Context){
		filesSvc.Maintain,
		uploads.Maintain,
		sharingSvc.Maintain,
		logged(log, "expired session cleanup failed", "expired sessions purged", authSvc.PurgeExpiredSessions),
		logged(log, "idle session cleanup failed", "idle sessions ended", func(ctx context.Context) (int64, error) {
			return authSvc.ExpireIdleSessions(ctx, cfg.SessionIdleTTL)
		}),
		logged(log, "audit log cleanup failed", "old audit entries removed", func(ctx context.Context) (int64, error) {
			return auditStore.Prune(ctx, cfg.AuditRetention)
		}),
		logged(log, "sync history cleanup failed", "old sync tombstones removed", func(ctx context.Context) (int64, error) {
			return syncStore.PruneTombstones(ctx, time.Now().Add(-syncapi.TombstoneRetention))
		}),
	}
	if cfg.ActivityRetention > 0 {
		jobs = append(jobs, logged(log, "activity cleanup failed", "old activity entries removed", func(ctx context.Context) (int64, error) {
			return activityStore.Purge(ctx, time.Now().Add(-cfg.ActivityRetention))
		}))
	}
	go runMaintenance(ctx, maintenanceEvery, maint, jobs)
	go syncHub.Run(ctx)

	srv := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: server.New(server.Deps{
			Config:   cfg,
			Log:      log,
			Auth:     authSvc,
			Files:    filesSvc,
			Links:    links.NewHandler(pool, os.Getenv("LINK_DIR")),
			Sharing:  sharingSvc,
			Grants:   grantStore,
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

// maintenanceEvery is how often the maintenance pass runs; the admin dashboard reports against the same interval.
const maintenanceEvery = 10 * time.Minute

// logged adapts a cleanup that returns how many things it removed into a maintenance job that logs the outcome.
func logged[N ~int | ~int64](log *slog.Logger, failMsg, doneMsg string, fn func(context.Context) (N, error)) func(context.Context) {
	return func(ctx context.Context) {
		n, err := fn(ctx)
		switch {
		case err != nil:
			log.Error(failMsg, "error", err)
		case n > 0:
			log.Info(doneMsg, "count", n)
		}
	}
}

// runMaintenance runs every job once at start-up and then every interval until ctx ends, marking each finished pass on status.
func runMaintenance(ctx context.Context, every time.Duration, status *admin.Maintenance, jobs []func(context.Context)) {
	pass := func() {
		for _, job := range jobs {
			job(ctx)
		}
		status.Done()
	}
	pass()
	tick := time.NewTicker(every)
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

// loadSharingSecret returns the secret that protects stored sharing keys. An operator can supply one; otherwise a random one is created next to the
// stored files on first start and reused afterwards.
func loadSharingSecret(cfg config.Config) ([]byte, error) {
	path := cfg.SharingKeySecretFile
	generate := false
	if path == "" {
		path = filepath.Join(cfg.StorageDir, "sharing-secret.key")
		generate = true
	}
	b, err := os.ReadFile(path)
	if err == nil {
		b = bytes.TrimSpace(b)
		if len(b) < 16 {
			return nil, fmt.Errorf("sharing key secret %s is too short (need at least 16 bytes)", path)
		}
		return b, nil
	}
	if !generate || !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read sharing key secret: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	enc := []byte(hex.EncodeToString(raw))
	if err := os.WriteFile(path, enc, 0o600); err != nil {
		return nil, fmt.Errorf("create sharing key secret: %w", err)
	}
	return enc, nil
}
