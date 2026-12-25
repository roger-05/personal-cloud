// Command pcctl is the operator tool for a Personal Cloud server.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/audit"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/blobcrypt"
	"github.com/roger-05/personal-cloud/backend/internal/blobstore"
	"github.com/roger-05/personal-cloud/backend/internal/config"
	"github.com/roger-05/personal-cloud/backend/internal/database"
	"github.com/roger-05/personal-cloud/backend/internal/objstore"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx := context.Background()
	var code int
	var err error
	switch os.Args[1] {
	case "keygen":
		err = cmdKeygen(os.Args[2:], os.Stdout)
	case "keyid":
		err = cmdKeyID(os.Args[2:], os.Stdout)
	case "fsck":
		code, err = cmdFsck(ctx, os.Args[2:], os.Stdout)
	case "encrypt-existing":
		err = cmdEncryptExisting(ctx, os.Args[2:], os.Stdout)
	case "post-restore":
		code, err = cmdPostRestore(ctx, os.Stdout)
	case "temp-password":
		err = cmdTempPassword(ctx, os.Args[2:], os.Stdout)
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pcctl:", err)
		os.Exit(2)
	}
	os.Exit(code)
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: pcctl <command>

  keygen -out FILE        create a new encryption key file (refuses to overwrite)
  keyid [-file FILE]      show the fingerprint of the key(s) in a key file
  fsck [-deep] [-json]    check every stored object against the database
  encrypt-existing        encrypt files stored before encryption was enabled
  post-restore            run after restoring a backup
  temp-password EMAIL     create a 15-minute temporary password for a locked-out account`)
}

func cmdKeygen(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	path := fs.String("out", "", "key file to create")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return errors.New("keygen: -out FILE is required")
	}
	key, err := blobcrypt.GenerateKey()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*path), 0o700); err != nil {
		return err
	}
	// O_EXCL: overwriting a key file would make every file encrypted with the old key permanently unreadable.
	f, err := os.OpenFile(*path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%s already exists; refusing to overwrite a key", *path)
		}
		return err
	}
	if _, err := fmt.Fprintf(f, "# Personal Cloud encryption key. LOSING THIS FILE MAKES ENCRYPTED FILES UNRECOVERABLE.\n# Keep a copy somewhere separate from the backups of your data.\n%s\n", key); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	kr, err := blobcrypt.LoadKeyFile(*path)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "created %s (key id %s)\nBack this file up separately from your data backups. Without it, encrypted files cannot be recovered.\n", *path, kr.ActiveKeyID())
	return nil
}

func cmdKeyID(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("keyid", flag.ContinueOnError)
	path := fs.String("file", os.Getenv("ENCRYPTION_KEY_FILE"), "key file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *path == "" {
		return errors.New("keyid: -file FILE (or ENCRYPTION_KEY_FILE) is required")
	}
	kr, err := blobcrypt.LoadKeyFile(*path)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "active key id: %s\n", kr.ActiveKeyID())
	return nil
}

// cmdTempPassword is the recovery path when no administrator can sign in. Server access is the authorisation.
func cmdTempPassword(ctx context.Context, args []string, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("temp-password: give exactly one email address")
	}
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	pool, err := database.Connect(ctx, cfg.DatabaseURL, 2, log)
	if err != nil {
		return err
	}
	defer pool.Close()

	store := auth.NewPostgresStore(pool)
	hasher := auth.NewHasher(auth.Argon2Params{MemoryKiB: cfg.Argon2.MemoryKiB, Iterations: cfg.Argon2.Iterations, Parallelism: cfg.Argon2.Parallelism})
	svc, err := auth.NewService(store, hasher, auth.Config{SessionTTL: cfg.SessionTTL})
	if err != nil {
		return err
	}
	u, err := store.GetUserByEmail(ctx, strings.ToLower(strings.TrimSpace(args[0])))
	if errors.Is(err, auth.ErrNotFound) {
		return fmt.Errorf("no account with the address %s", args[0])
	}
	if err != nil {
		return err
	}
	u, temp, expires, err := svc.IssueTempPassword(ctx, "", u.ID)
	if err != nil {
		return err
	}
	audit.NewStore(pool, log).Record(ctx, audit.Event{Name: audit.AdminTempPassword, Success: true, ActorLabel: "Server console", TargetUserID: u.ID, Detail: map[string]any{"email": u.Email}})
	fmt.Fprintf(out, "temporary password for %s: %s\nvalid until %s. Sign in with it to set a new password.\n", u.Email, temp, expires.Format(time.RFC1123))
	return nil
}

type env struct {
	cfg   config.Config
	pool  *pgxpool.Pool
	store *objstore.Store
	log   *slog.Logger
}

func open(ctx context.Context, needKey bool) (*env, error) {
	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return nil, err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn}))
	pool, err := database.Connect(ctx, cfg.DatabaseURL, 4, log)
	if err != nil {
		return nil, err
	}
	fsStore, err := blobstore.Open(cfg.StorageDir)
	if err != nil {
		pool.Close()
		return nil, err
	}
	var keys *blobcrypt.Keyring
	if cfg.EncryptionKeyFile != "" {
		if keys, err = blobcrypt.LoadKeyFile(cfg.EncryptionKeyFile); err != nil {
			pool.Close()
			return nil, err
		}
	} else if needKey {
		pool.Close()
		return nil, errors.New("ENCRYPTION_KEY_FILE is not set")
	}
	return &env{cfg: cfg, pool: pool, log: log,
		store: objstore.New(fsStore, pool, objstore.Options{Dedup: cfg.Dedup, Keys: keys}, log)}, nil
}

type fsckReport struct {
	Checked    int                `json:"objects_checked"`
	Deep       bool               `json:"deep"`
	Problems   []objstore.Problem `json:"problems"`
	Unregister []string           `json:"versions_without_registered_object,omitempty"`
	Orphans    struct {
		Refs  int `json:"references_without_version"`
		Files int `json:"files_without_object_row"`
	} `json:"orphans"`
	OK bool `json:"ok"`
}

func runFsck(ctx context.Context, e *env, deep bool) (fsckReport, error) {
	rep := fsckReport{Deep: deep, Problems: []objstore.Problem{}}
	n, err := e.store.Verify(ctx, deep, func(p objstore.Problem) { rep.Problems = append(rep.Problems, p) })
	if err != nil {
		return rep, err
	}
	rep.Checked = n
	rows, err := e.pool.Query(ctx, `SELECT v.storage_id FROM file_versions v LEFT JOIN blob_refs r USING (storage_id) WHERE r.storage_id IS NULL LIMIT 1000`)
	if err != nil {
		return rep, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			rep.Unregister = append(rep.Unregister, id)
		}
	}
	rows.Close()
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM blob_refs r WHERE NOT EXISTS (SELECT 1 FROM file_versions v WHERE v.storage_id = r.storage_id)`).Scan(&rep.Orphans.Refs)
	known := map[string]bool{}
	orows, err := e.pool.Query(ctx, `SELECT physical_id FROM blob_objects`)
	if err != nil {
		return rep, err
	}
	for orows.Next() {
		var id string
		if orows.Scan(&id) == nil {
			known[id] = true
		}
	}
	orows.Close()
	_ = e.store.FS().WalkIDs(func(id string, _ int64, _ time.Time) error {
		if !known[id] {
			rep.Orphans.Files++
		}
		return nil
	}, nil)
	rep.OK = len(rep.Problems) == 0 && len(rep.Unregister) == 0
	return rep, nil
}

func cmdFsck(ctx context.Context, args []string, out io.Writer) (int, error) {
	fs := flag.NewFlagSet("fsck", flag.ContinueOnError)
	deep := fs.Bool("deep", false, "re-read and re-hash every object (slow, thorough)")
	asJSON := fs.Bool("json", false, "machine-readable output")
	if err := fs.Parse(args); err != nil {
		return 2, err
	}
	e, err := open(ctx, false)
	if err != nil {
		return 2, err
	}
	defer e.pool.Close()
	rep, err := runFsck(ctx, e, *deep)
	if err != nil {
		return 2, err
	}
	printReport(out, rep, *asJSON)
	if !rep.OK {
		return 1, nil
	}
	return 0, nil
}

func printReport(out io.Writer, rep fsckReport, asJSON bool) {
	if asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(rep)
		return
	}
	mode := "quick (existence and size)"
	if rep.Deep {
		mode = "deep (content re-hashed, decrypted where needed)"
	}
	fmt.Fprintf(out, "checked %d stored objects, %s\n", rep.Checked, mode)
	for _, p := range rep.Problems {
		fmt.Fprintf(out, "  PROBLEM  %-17s %s %s\n", p.Kind, p.PhysicalID, p.Detail)
	}
	for _, id := range rep.Unregister {
		fmt.Fprintf(out, "  PROBLEM  %-17s %s\n", "unregistered", id)
	}
	if rep.Orphans.Refs > 0 || rep.Orphans.Files > 0 {
		fmt.Fprintf(out, "  note: %d references without a version and %d files without a database row (the server's maintenance loop removes these after 24h)\n", rep.Orphans.Refs, rep.Orphans.Files)
	}
	if rep.OK {
		fmt.Fprintln(out, "OK: every stored object is present and intact")
	} else {
		fmt.Fprintln(out, "FAILED: see the problems above. 'missing' objects need a restore from backup.")
	}
}

func cmdEncryptExisting(ctx context.Context, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("encrypt-existing", flag.ContinueOnError)
	batch := fs.Int("batch", 200, "objects per round")
	if err := fs.Parse(args); err != nil {
		return err
	}
	e, err := open(ctx, true)
	if err != nil {
		return err
	}
	defer e.pool.Close()
	total := 0
	for {
		n, err := e.store.EncryptLegacy(ctx, *batch)
		if err != nil {
			return err
		}
		total += n
		fmt.Fprintf(out, "encrypted %d objects so far\n", total)
		if n == 0 {
			break
		}
	}
	var left int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM blob_objects WHERE NOT encrypted AND state = 'active'`).Scan(&left)
	if left > 0 {
		fmt.Fprintf(out, "%d objects could not be encrypted (corrupt or unreadable); run `pcctl fsck -deep`\n", left)
		return fmt.Errorf("%d objects remain unencrypted", left)
	}
	fmt.Fprintln(out, "done: no plaintext objects remain")
	return nil
}

func cmdPostRestore(ctx context.Context, out io.Writer) (int, error) {
	e, err := open(ctx, false)
	if err != nil {
		return 2, err
	}
	defer e.pool.Close()
	if err := database.Migrate(ctx, e.pool, e.log); err != nil {
		return 2, fmt.Errorf("migrate: %w", err)
	}
	fmt.Fprintln(out, "database schema is current")
	// Chunk files are deliberately not part of a backup, so restored upload sessions would point at nothing.
	tag, err := e.pool.Exec(ctx, `DELETE FROM upload_sessions`)
	if err != nil {
		return 2, err
	}
	_ = os.RemoveAll(filepath.Join(e.cfg.StorageDir, "uploads"))
	fmt.Fprintf(out, "discarded %d unfinished upload sessions\n", tag.RowsAffected())

	rep, err := runFsck(ctx, e, false)
	if err != nil {
		return 2, err
	}
	printReport(out, rep, false)
	if !rep.OK {
		return 1, nil
	}
	return 0, nil
}
