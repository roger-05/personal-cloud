package server

// Integration test harness: the complete HTTP stack (routing, middleware, auth, files service, PostgreSQL store, filesystem blob store)...
import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/activity"
	adminapi "github.com/roger-05/personal-cloud/backend/internal/admin"
	"github.com/roger-05/personal-cloud/backend/internal/audit"
	"github.com/roger-05/personal-cloud/backend/internal/auth"
	"github.com/roger-05/personal-cloud/backend/internal/blobcrypt"
	"github.com/roger-05/personal-cloud/backend/internal/blobstore"
	"github.com/roger-05/personal-cloud/backend/internal/config"
	"github.com/roger-05/personal-cloud/backend/internal/database"
	"github.com/roger-05/personal-cloud/backend/internal/files"
	"github.com/roger-05/personal-cloud/backend/internal/grants"
	"github.com/roger-05/personal-cloud/backend/internal/links"
	"github.com/roger-05/personal-cloud/backend/internal/objstore"
	"github.com/roger-05/personal-cloud/backend/internal/presence"
	"github.com/roger-05/personal-cloud/backend/internal/sharing"
	"github.com/roger-05/personal-cloud/backend/internal/syncapi"
)

var schemaSeq atomic.Int64

type testEnv struct {
	t       *testing.T
	pool    *pgxpool.Pool
	srv     *httptest.Server
	files   *files.Service
	store   *files.PostgresStore
	blobs   *blobstore.Store
	uploads *files.Uploads
	audit   *audit.Store
	storage string
	linkDir string
	quota   int64
	mode    string
}

func (e *testEnv) dedups() bool { return e.mode == "dedup" || e.mode == "encdedup" }

func newEnv(t *testing.T, quota int64) *testEnv { return newEnvWith(t, quota, envOptions{}) }

type envOptions struct {
	versionLimit int
	versionAge   time.Duration
	trashKeep    time.Duration
	shareMax     time.Duration
	syncPing     time.Duration
	presenceIdle time.Duration // web heartbeat window; 0 = the production default
	idleTTL      time.Duration // web session idle expiry; 0 = off
	cfg          func(*config.Config)
}

func newEnvWith(t *testing.T, quota int64, o envOptions) *testEnv {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	schema := fmt.Sprintf("pc_test_%d_%d", os.Getpid(), schemaSeq.Add(1))
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	cfg, _ := pgxpool.ParseConfig(dsn)
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	cfg.MaxConns = 40
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := database.Migrate(ctx, pool, log); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	storage := filepath.Join(t.TempDir(), "storage")
	blobs, err := blobstore.Open(storage)
	if err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(t.TempDir(), "local")
	if err := os.MkdirAll(linkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	store := files.NewPostgresStore(pool, quota, files.WithVersionLimit(o.versionLimit))
	// PC_TEST_BLOBS runs the whole suite over the object store: "obj" (registry only), "dedup" (shared content), "enc" (encrypted),...
	var blobSvc files.BlobStore = blobs
	mode := os.Getenv("PC_TEST_BLOBS")
	if mode == "" {
		mode = "dedup"
	}
	if mode != "plain" {
		oo := objstore.Options{Dedup: mode == "dedup" || mode == "encdedup"}
		if mode == "enc" || mode == "encdedup" {
			k, _ := blobcrypt.GenerateKey()
			oo.Keys, err = blobcrypt.ParseKeyFile([]byte(k))
			if err != nil {
				t.Fatal(err)
			}
		}
		blobSvc = objstore.New(blobs, pool, oo, log)
	}
	filesSvc := files.NewService(store, blobSvc, log, files.WithTrashRetention(o.trashKeep), files.WithVersionMaxAge(o.versionAge))
	authSvc, err := auth.NewService(auth.NewPostgresStore(pool, auth.WithIdleTTL(o.idleTTL)),
		auth.NewHasher(auth.Argon2Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1}),
		auth.Config{SessionTTL: time.Hour, RegistrationOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	hasher := auth.NewHasher(auth.Argon2Params{MemoryKiB: 19 * 1024, Iterations: 2, Parallelism: 1})
	sharingSvc := sharing.NewService(sharing.NewStore(pool), filesSvc, hasher, sharing.Config{
		AppOrigin: "http://localhost:3000", DefaultExpiry: 7 * 24 * time.Hour, MaxExpiry: o.shareMax,
	}, log)
	syncStore := syncapi.NewStore(pool)
	syncHub := syncapi.NewHub(pool, log)
	hubCtx, stopHub := context.WithCancel(ctx)
	go syncHub.Run(hubCtx)
	t.Cleanup(stopHub)
	activityStore := activity.NewStore(pool)
	presenceSvc := presence.New(pool, syncHub, presence.Config{WebIdle: o.presenceIdle})
	auditStore := audit.NewStore(pool, log)
	var upKeys *blobcrypt.Keyring
	if os, ok := blobSvc.(*objstore.Store); ok {
		upKeys = os.Keys()
	}
	uploads, err := files.NewUploads(filesSvc, pool, filepath.Join(storage, "uploads"), upKeys,
		files.UploadOptions{MaxChunk: 1 << 20, TTL: time.Hour, MaxPerUser: 5}, log)
	if err != nil {
		t.Fatal(err)
	}
	cfgv := config.Config{AppOrigin: "http://localhost:3000", CookieSecure: false}
	if o.cfg != nil {
		o.cfg(&cfgv)
	}
	ext := adminapi.Ext{
		Audit: auditStore, Uploads: uploads, Sync: syncStore, StorageDir: storage, Version: "test",
		Started: time.Now(), Maintenance: adminapi.NewMaintenance(10 * time.Minute),
		Features: adminapi.Features{Deduplication: mode == "dedup" || mode == "encdedup", EncryptionAtRest: upKeys != nil},
	}
	if bs, ok := blobSvc.(*objstore.Store); ok {
		ext.Blobs = bs
		ext.Features = adminapi.Features{Deduplication: bs.Deduplicating(), EncryptionAtRest: bs.Encrypting()}
	}
	adminH := adminapi.NewHandler(authSvc, pool, presenceSvc, activityStore, quota, ext, log)
	sealer, err := grants.NewSealer([]byte("test-secret-0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	h := New(Deps{
		Grants:  grants.NewStore(pool, sealer),
		Audit:   auditStore,
		Uploads: uploads,
		Links:   links.NewHandler(pool, linkDir),
		Config:  cfgv,
		Log:     log, Auth: authSvc, Files: filesSvc, Sharing: sharingSvc, Activity: activityStore, Admin: adminH,
		Pinger: pool, Version: "test", SyncStore: syncStore, SyncHub: syncHub, SyncPingEvery: o.syncPing,
	})
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &testEnv{t: t, pool: pool, srv: srv, files: filesSvc, store: store, blobs: blobs, storage: storage, linkDir: linkDir, quota: quota, mode: mode, uploads: uploads, audit: auditStore}
}

type client struct {
	t    *testing.T
	env  *testEnv
	hc   *http.Client
	ID   string
	mail string
}

func (e *testEnv) newClient(email string) *client {
	e.t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &client{t: e.t, env: e, hc: &http.Client{Jar: jar, Timeout: 5 * time.Minute}, mail: email}
	var out struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	st, body := c.doJSON("POST", "/auth/register", map[string]string{
		"email": email, "display_name": "Test " + email, "password": "correct horse battery staple",
	})
	if st != http.StatusCreated {
		e.t.Fatalf("register %s: %d %s", email, st, body)
	}
	_ = json.Unmarshal(body, &out)
	c.ID = out.User.ID
	return c
}

func (e *testEnv) anonymous() *client {
	return &client{t: e.t, env: e, hc: &http.Client{Timeout: time.Minute}}
}

func (c *client) url(path string) string { return c.env.srv.URL + "/api/v1" + path }

func (c *client) doJSON(method, path string, body any) (int, []byte) {
	c.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, c.url(path), rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (c *client) rawJSON(method, path, body string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.url(path), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

type fileDTO struct {
	ID        string  `json:"id"`
	FolderID  *string `json:"folder_id"`
	Name      string  `json:"name"`
	MimeType  string  `json:"mime_type"`
	Size      int64   `json:"size_bytes"`
	SHA256    string  `json:"sha256"`
	StorageID string  `json:"storage_id"`
}
type folderDTO struct {
	ID       string  `json:"id"`
	ParentID *string `json:"parent_id"`
	Name     string  `json:"name"`
}
type listing struct {
	Folder      *folderDTO  `json:"folder"`
	Breadcrumbs []folderDTO `json:"breadcrumbs"`
	Folders     []folderDTO `json:"folders"`
	Files       []fileDTO   `json:"files"`
}
type usageDTO struct {
	Used, Limit, Files, Folders int64
}
type apiErr struct {
	Error struct {
		Code    string            `json:"code"`
		Message string            `json:"message"`
		Details map[string]string `json:"details"`
	} `json:"error"`
}

func errCode(b []byte) string {
	var e apiErr
	_ = json.Unmarshal(b, &e)
	return e.Error.Code
}

func (c *client) mkdir(parent, name string) (int, folderDTO, []byte) {
	c.t.Helper()
	body := map[string]any{"name": name, "parent_id": nil}
	if parent != "" {
		body["parent_id"] = parent
	}
	st, b := c.doJSON("POST", "/folders", body)
	var out struct {
		Folder folderDTO `json:"folder"`
	}
	_ = json.Unmarshal(b, &out)
	return st, out.Folder, b
}

func (c *client) mustMkdir(parent, name string) folderDTO {
	c.t.Helper()
	st, f, b := c.mkdir(parent, name)
	if st != http.StatusCreated {
		c.t.Fatalf("mkdir %q: %d %s", name, st, b)
	}
	return f
}

func (c *client) list(folder string) (int, listing) {
	c.t.Helper()
	if folder == "" {
		folder = "root"
	}
	st, b := c.doJSON("GET", "/folders/"+folder, nil)
	var l listing
	_ = json.Unmarshal(b, &l)
	return st, l
}

func (c *client) usage() usageDTO {
	c.t.Helper()
	st, b := c.doJSON("GET", "/storage/usage", nil)
	if st != 200 {
		c.t.Fatalf("usage: %d %s", st, b)
	}
	var out struct {
		Usage struct {
			Used    int64 `json:"used_bytes"`
			Limit   int64 `json:"limit_bytes"`
			Files   int64 `json:"file_count"`
			Folders int64 `json:"folder_count"`
		} `json:"usage"`
	}
	_ = json.Unmarshal(b, &out)
	return usageDTO{out.Usage.Used, out.Usage.Limit, out.Usage.Files, out.Usage.Folders}
}

// multipartBody builds head and tail around a streamed payload so uploads never need the file in memory, and returns the exact Content-Length.
func multipartBody(filename, declaredType string, size int64) (head []byte, tail []byte, contentType string) {
	var hb bytes.Buffer
	mw := multipart.NewWriter(&hb)
	h := textproto.MIMEHeader{}
	// Quote like a browser (escape only backslash and double quote) so other bytes, including control characters, reach the server untouched.
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(filename)
	h.Set("Content-Disposition", `form-data; name="file"; filename="`+esc+`"`)
	if declaredType != "" {
		h.Set("Content-Type", declaredType)
	}
	_, _ = mw.CreatePart(h)
	head = append([]byte(nil), hb.Bytes()...)
	hb.Reset()
	_ = mw.Close()
	tail = append([]byte(nil), hb.Bytes()...)
	return head, tail, mw.FormDataContentType()
}

func (c *client) uploadStream(parent, filename, declaredType, conflict string, data io.Reader, size int64) (int, fileDTO, []byte) {
	c.t.Helper()
	head, tail, ct := multipartBody(filename, declaredType, size)
	q := url.Values{}
	if parent != "" {
		q.Set("parent_id", parent)
	}
	if conflict != "" {
		q.Set("conflict", conflict)
	}
	req, _ := http.NewRequest("POST", c.url("/files?"+q.Encode()), io.MultiReader(bytes.NewReader(head), data, bytes.NewReader(tail)))
	req.ContentLength = int64(len(head)) + size + int64(len(tail))
	req.Header.Set("Content-Type", ct)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatalf("upload %q: %v", filename, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out struct {
		File fileDTO `json:"file"`
	}
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out.File, b
}

func (c *client) upload(parent, filename string, data []byte) (int, fileDTO, []byte) {
	return c.uploadStream(parent, filename, "", "", bytes.NewReader(data), int64(len(data)))
}

func (c *client) mustUpload(parent, filename string, data []byte) fileDTO {
	c.t.Helper()
	st, f, b := c.upload(parent, filename, data)
	if st != http.StatusCreated {
		c.t.Fatalf("upload %q: %d %s", filename, st, b)
	}
	return f
}

func (c *client) download(id string) (int, []byte, http.Header) {
	c.t.Helper()
	resp, err := c.hc.Get(c.url("/files/" + id + "/content"))
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

func sum(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func (e *testEnv) blobCount() (objects, tmp int) {
	count := func(dir string) int {
		n := 0
		_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	return count(filepath.Join(e.storage, "objects")), count(filepath.Join(e.storage, "tmp"))
}

type genReader struct {
	left  int64
	state uint64
	h     interface {
		io.Writer
		Sum([]byte) []byte
	}
}

func newGen(size int64, seed uint64) *genReader {
	return &genReader{left: size, state: seed | 1, h: sha256.New()}
}

func (g *genReader) Read(p []byte) (int, error) {
	if g.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > g.left {
		p = p[:g.left]
	}
	for i := 0; i+8 <= len(p); i += 8 {
		g.state ^= g.state << 13
		g.state ^= g.state >> 7
		g.state ^= g.state << 17
		binary.LittleEndian.PutUint64(p[i:], g.state)
	}
	for i := len(p) &^ 7; i < len(p); i++ {
		p[i] = byte(g.state >> (8 * (i & 7)))
	}
	g.left -= int64(len(p))
	_, _ = g.h.Write(p)
	return len(p), nil
}

func (g *genReader) hexSum() string { return hex.EncodeToString(g.h.Sum(nil)) }

func newMultipart(w io.Writer) *multipart.Writer { return multipart.NewWriter(w) }

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

type hasher struct {
	h interface {
		io.Writer
		Sum([]byte) []byte
	}
}

func newHasher() *hasher                      { return &hasher{h: sha256.New()} }
func (h *hasher) Write(p []byte) (int, error) { return h.h.Write(p) }
func (h *hasher) hex() string                 { return hex.EncodeToString(h.h.Sum(nil)) }

func newFile(owner, name, storageID string, size int64, sha []byte) files.NewFile {
	return files.NewFile{OwnerID: owner, Name: name, MimeType: "application/octet-stream", Size: size, StorageID: storageID, SHA256: sha}
}

func removeFile(p string) error { return os.Remove(p) }
