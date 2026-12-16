package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/blobcrypt"
	"github.com/roger-05/personal-cloud/backend/internal/ids"
)

// ErrChecksumMismatch means received bytes do not hash to the declared SHA-256.
var ErrChecksumMismatch = errors.New("files: content does not match the declared SHA-256")

// UploadStatus is where an upload session is in its life: active -> completing -> completed, with failed and aborted as dead ends.
type UploadStatus string

const (
	UploadActive     UploadStatus = "active"
	UploadCompleting UploadStatus = "completing"
	UploadCompleted  UploadStatus = "completed"
	UploadFailed     UploadStatus = "failed"
	UploadAborted    UploadStatus = "aborted"
)

// permanentFailureCodes are the completion errors retrying cannot fix: the data is damaged or does not match its checksum.
var permanentFailureCodes = map[string]bool{"checksum_mismatch": true, "content_corrupt": true}

// UploadSession is one chunked upload in progress or recently finished.
type UploadSession struct {
	ID           string         `json:"id"`
	Kind         string         `json:"kind"`
	Status       UploadStatus   `json:"status"`
	Name         string         `json:"name,omitempty"`
	Size         int64          `json:"size"`
	Offset       int64          `json:"offset"`
	SHA256       string         `json:"sha256,omitempty"`
	OwnerID      string         `json:"owner_id"`
	FolderID     *string        `json:"folder_id"`
	FileID       *string        `json:"file_id,omitempty"` // target file for kind=version
	ResultFileID *string        `json:"result_file_id,omitempty"`
	Error        string         `json:"error,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	ExpiresAt    time.Time      `json:"expires_at"`
	MaxChunk     int64          `json:"max_chunk_bytes"`
	ActorID      string         `json:"-"`
	Conflict     ConflictPolicy `json:"-"`
}

// UploadOptions tunes the upload manager.
type UploadOptions struct {
	MaxChunk   int64
	TTL        time.Duration
	MaxPerUser int
}

// Uploads manages chunked upload sessions.
type Uploads struct {
	svc  *Service
	pool *pgxpool.Pool
	dir  string
	keys *blobcrypt.Keyring
	opt  UploadOptions
	log  *slog.Logger

	mu      sync.Mutex
	running map[string]bool
}

func NewUploads(svc *Service, pool *pgxpool.Pool, dir string, keys *blobcrypt.Keyring, opt UploadOptions, log *slog.Logger) (*Uploads, error) {
	if opt.MaxChunk <= 0 {
		opt.MaxChunk = 8 << 20
	}
	if opt.TTL <= 0 {
		opt.TTL = 24 * time.Hour
	}
	if opt.MaxPerUser <= 0 {
		opt.MaxPerUser = 20
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("uploads: create %s: %w", dir, err)
	}
	return &Uploads{svc: svc, pool: pool, dir: dir, keys: keys, opt: opt, log: log, running: map[string]bool{}}, nil
}

func (u *Uploads) MaxChunk() int64 { return u.opt.MaxChunk }

func (u *Uploads) sessionDir(id string) string { return filepath.Join(u.dir, id) }

const sessionCols = `id::text, actor_id::text, owner_id::text, kind, folder_id::text, file_id::text, name, conflict,
	size_bytes, sha256, received_bytes, status, result_file_id::text, last_error, created_at, updated_at, expires_at`

func (u *Uploads) scan(r pgx.Row) (UploadSession, error) {
	var s UploadSession
	var sum []byte
	var conflict string
	if err := r.Scan(&s.ID, &s.ActorID, &s.OwnerID, &s.Kind, &s.FolderID, &s.FileID, &s.Name, &conflict,
		&s.Size, &sum, &s.Offset, &s.Status, &s.ResultFileID, &s.Error, &s.CreatedAt, &s.UpdatedAt, &s.ExpiresAt); err != nil {
		return UploadSession{}, err
	}
	if sum != nil {
		s.SHA256 = hex.EncodeToString(sum)
	}
	s.Conflict = ConflictPolicy(conflict)
	s.MaxChunk = u.opt.MaxChunk
	return s, nil
}

var errUploadNotFound = apperror.NotFound("upload_not_found", "Upload session not found")

// load returns a session the actor may use.
func (u *Uploads) load(ctx context.Context, actor Actor, id string, adminMayTouch bool) (UploadSession, error) {
	if !ids.Valid(id) {
		return UploadSession{}, errUploadNotFound
	}
	s, err := u.scan(u.pool.QueryRow(ctx, `SELECT `+sessionCols+` FROM upload_sessions WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return UploadSession{}, errUploadNotFound
	}
	if err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	if s.ActorID != actor.ID && !(adminMayTouch && actor.Admin) {
		return UploadSession{}, errUploadNotFound // do not reveal other users' sessions
	}
	return s, nil
}

// CreateRequest is the validated input of Create.
type CreateRequest struct {
	Actor    Actor
	OwnerID  string
	FolderID *string
	FileID   *string
	Name     string
	Size     int64
	SHA256   string
	Conflict ConflictPolicy
}

func (u *Uploads) Create(ctx context.Context, req CreateRequest) (UploadSession, error) {
	if req.Size < 0 {
		return UploadSession{}, apperror.Validation(map[string]string{"size": "must not be negative"})
	}
	var sum []byte
	if req.SHA256 != "" {
		b, err := hex.DecodeString(strings.ToLower(req.SHA256))
		if err != nil || len(b) != 32 {
			return UploadSession{}, apperror.Validation(map[string]string{"sha256": "must be 64 hexadecimal characters"})
		}
		sum = b
	}
	kind := "file"
	if req.FileID != nil {
		kind = "version"
		if !ids.Valid(*req.FileID) {
			return UploadSession{}, apperror.Validation(map[string]string{"file_id": "must be a file id"})
		}
	} else {
		if err := ValidateName(req.Name); err != nil {
			return UploadSession{}, nameError("name", err)
		}
		if err := validParent(req.FolderID); err != nil {
			return UploadSession{}, err
		}
	}
	if req.Conflict == "" {
		req.Conflict = ConflictReject
	}
	// Reject early, before any bytes move, when it cannot possibly fit.
	usage, err := u.svc.store.Usage(ctx, req.OwnerID)
	if err != nil {
		return UploadSession{}, mapError(err)
	}
	if req.Size > usage.LimitBytes-usage.UsedBytes {
		return UploadSession{}, mapError(ErrQuotaExceeded)
	}

	tx, err := u.pool.Begin(ctx)
	if err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 11))`, req.Actor.ID); err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	var open int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM upload_sessions WHERE actor_id = $1 AND status IN ('active','completing')`, req.Actor.ID).Scan(&open); err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	if open >= u.opt.MaxPerUser {
		return UploadSession{}, apperror.TooManyRequests("too_many_uploads", fmt.Sprintf("You already have %d unfinished uploads; finish or cancel some first", open))
	}
	s, err := u.scan(tx.QueryRow(ctx, `INSERT INTO upload_sessions
		(actor_id, owner_id, kind, folder_id, file_id, name, conflict, size_bytes, sha256, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9, now() + make_interval(secs => $10))
		RETURNING `+sessionCols,
		req.Actor.ID, req.OwnerID, kind, req.FolderID, req.FileID, req.Name, string(req.Conflict), req.Size, sum, u.opt.TTL.Seconds()))
	if err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	if err := os.MkdirAll(u.sessionDir(s.ID), 0o700); err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		_ = os.RemoveAll(u.sessionDir(s.ID))
		return UploadSession{}, apperror.Internal(err)
	}
	return s, nil
}

func (u *Uploads) Get(ctx context.Context, actor Actor, id string) (UploadSession, error) {
	return u.load(ctx, actor, id, true)
}

func (u *Uploads) List(ctx context.Context, actor Actor) ([]UploadSession, error) {
	rows, err := u.pool.Query(ctx, `SELECT `+sessionCols+` FROM upload_sessions WHERE actor_id = $1 ORDER BY created_at DESC LIMIT 200`, actor.ID)
	if err != nil {
		return nil, apperror.Internal(err)
	}
	defer rows.Close()
	out := []UploadSession{}
	for rows.Next() {
		s, err := u.scan(rows)
		if err != nil {
			return nil, apperror.Internal(err)
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func chunkName(offset int64, encrypted bool) string {
	ext := ".chunk"
	if encrypted {
		ext = ".echunk"
	}
	return fmt.Sprintf("%020d%s", offset, ext)
}

func offsetConflict(current int64) *apperror.Error {
	e := apperror.Conflict("offset_mismatch", "The upload is at a different offset; resume from the offset given")
	e.Details = map[string]string{"offset": strconv.FormatInt(current, 10)}
	return e
}

func (u *Uploads) Append(ctx context.Context, actor Actor, id string, offset int64, body io.Reader, chunkSHA256 string) (UploadSession, error) {
	s, err := u.load(ctx, actor, id, false)
	if err != nil {
		return UploadSession{}, err
	}
	if s.Status != UploadActive {
		return UploadSession{}, apperror.Conflict("upload_not_active", "This upload is "+string(s.Status)+" and cannot accept data")
	}
	if time.Now().After(s.ExpiresAt) {
		return UploadSession{}, apperror.New(410, "upload_expired", "This upload session has expired; start a new one")
	}
	if offset != s.Offset {
		return UploadSession{}, offsetConflict(s.Offset)
	}
	var wantChunkSum []byte
	if chunkSHA256 != "" {
		b, err := hex.DecodeString(strings.ToLower(chunkSHA256))
		if err != nil || len(b) != 32 {
			return UploadSession{}, apperror.Validation(map[string]string{"chunk_sha256": "must be 64 hexadecimal characters"})
		}
		wantChunkSum = b
	}

	dir := u.sessionDir(s.ID)
	tmp, err := os.CreateTemp(dir, "chunk-*.tmp")
	if err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	tmpName := tmp.Name()
	keep := false
	defer func() {
		if !keep {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()

	var dst io.Writer = tmp
	var ew *blobcrypt.Writer
	if u.keys != nil {
		if ew, err = u.keys.NewWriter(tmp); err != nil {
			return UploadSession{}, apperror.Internal(err)
		}
		dst = ew
	}
	h := sha256.New()
	remaining := s.Size - s.Offset
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(&ctxReader{ctx: ctx, r: body}, u.opt.MaxChunk+1))
	if err != nil {
		return UploadSession{}, mapError(err)
	}
	switch {
	case n == 0:
		return UploadSession{}, apperror.BadRequest("empty_chunk", "The chunk contains no data")
	case n > u.opt.MaxChunk:
		return UploadSession{}, apperror.New(413, "chunk_too_large", fmt.Sprintf("Chunks may be at most %d bytes", u.opt.MaxChunk))
	case n > remaining:
		return UploadSession{}, apperror.New(413, "exceeds_declared_size", "The chunk goes past the size declared for this upload")
	}
	if wantChunkSum != nil && !equalBytes(h.Sum(nil), wantChunkSum) {
		return UploadSession{}, apperror.BadRequest("chunk_checksum_mismatch", "The chunk was damaged in transit; send it again")
	}
	if ew != nil {
		if err := ew.Close(); err != nil {
			return UploadSession{}, apperror.Internal(err)
		}
	}
	if err := tmp.Sync(); err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	if err := tmp.Close(); err != nil {
		return UploadSession{}, apperror.Internal(err)
	}

	tx, err := u.pool.Begin(ctx)
	if err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// Serialise appends to one session: the offset check, the rename and the counter update must be one atomic step.
	var cur int64
	var status UploadStatus
	err = tx.QueryRow(ctx, `SELECT received_bytes, status FROM upload_sessions WHERE id = $1 FOR UPDATE`, s.ID).Scan(&cur, &status)
	if err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	if status != UploadActive {
		return UploadSession{}, apperror.Conflict("upload_not_active", "This upload is "+string(status)+" and cannot accept data")
	}
	if cur != offset {
		return UploadSession{}, offsetConflict(cur)
	}
	final := filepath.Join(dir, chunkName(offset, u.keys != nil))
	// A stale chunk of the other kind at this offset (crash leftover) must not survive next to the new one.
	_ = os.Remove(filepath.Join(dir, chunkName(offset, u.keys == nil)))
	if err := os.Rename(tmpName, final); err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	keep = true
	_ = syncDirPath(dir)
	out, err := u.scan(tx.QueryRow(ctx, `UPDATE upload_sessions SET received_bytes = received_bytes + $2, updated_at = now(),
		expires_at = now() + make_interval(secs => $3) WHERE id = $1 RETURNING `+sessionCols, s.ID, n, u.opt.TTL.Seconds()))
	if err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return UploadSession{}, apperror.Internal(err)
	}
	return out, nil
}

type chunkRef struct {
	path      string
	offset    int64
	plain     int64
	encrypted bool
}

func (u *Uploads) chunks(s UploadSession) ([]chunkRef, error) {
	entries, err := os.ReadDir(u.sessionDir(s.ID))
	if err != nil {
		return nil, err
	}
	var refs []chunkRef
	for _, e := range entries {
		name := e.Name()
		var enc bool
		switch {
		case strings.HasSuffix(name, ".echunk"):
			enc = true
		case strings.HasSuffix(name, ".chunk"):
		default:
			continue
		}
		off, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimSuffix(name, ".echunk"), ".chunk"), 10, 64)
		if err != nil {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			return nil, err
		}
		plain := fi.Size()
		if enc {
			if plain, err = blobcrypt.PlaintextSize(fi.Size()); err != nil {
				return nil, err
			}
		}
		refs = append(refs, chunkRef{path: filepath.Join(u.sessionDir(s.ID), name), offset: off, plain: plain, encrypted: enc})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].offset < refs[j].offset })
	// Only chunks below the committed offset count; anything beyond is a leftover of a request that died before being counted.
	var kept []chunkRef
	var next int64
	for _, r := range refs {
		if r.offset != next || next >= s.Offset {
			break
		}
		kept = append(kept, r)
		next += r.plain
	}
	if next != s.Offset {
		return nil, fmt.Errorf("upload chunks cover %d bytes but %d were recorded", next, s.Offset)
	}
	return kept, nil
}

type chunkReader struct {
	u      *Uploads
	refs   []chunkRef
	cur    io.ReadCloser
	h      hash.Hash
	want   []byte
	size   int64
	n      int64
	failed error
}

func (c *chunkReader) open() error {
	if len(c.refs) == 0 {
		return io.EOF
	}
	r := c.refs[0]
	c.refs = c.refs[1:]
	f, err := os.Open(r.path)
	if err != nil {
		return err
	}
	if !r.encrypted {
		c.cur = f
		return nil
	}
	if c.u.keys == nil {
		f.Close()
		return errors.New("upload chunk is encrypted but no encryption key is configured")
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	rd, err := c.u.keys.Open(f, fi.Size(), f)
	if err != nil {
		f.Close()
		return err
	}
	c.cur = rd
	return nil
}

func (c *chunkReader) Read(p []byte) (int, error) {
	if c.failed != nil {
		return 0, c.failed
	}
	for {
		if c.cur == nil {
			if err := c.open(); err == io.EOF {
				return 0, c.finish()
			} else if err != nil {
				c.failed = err
				return 0, err
			}
		}
		n, err := c.cur.Read(p)
		if n > 0 {
			c.h.Write(p[:n])
			c.n += int64(n)
		}
		if err == io.EOF {
			c.cur.Close()
			c.cur = nil
			if n > 0 {
				return n, nil
			}
			continue
		}
		if err != nil {
			c.failed = err
		}
		return n, err
	}
}

func (c *chunkReader) finish() error {
	if c.n != c.size {
		c.failed = fmt.Errorf("upload has %d bytes, declared %d", c.n, c.size)
		return c.failed
	}
	if c.want != nil && !equalBytes(c.h.Sum(nil), c.want) {
		c.failed = ErrChecksumMismatch
		return c.failed
	}
	return io.EOF
}

func (c *chunkReader) Close() error {
	if c.cur != nil {
		return c.cur.Close()
	}
	return nil
}

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var d byte
	for i := range a {
		d |= a[i] ^ b[i]
	}
	return d == 0
}

// CompleteResult is what Complete reports.
type CompleteResult struct {
	Session UploadSession
	File    *File
}

func (u *Uploads) Complete(ctx context.Context, actor Actor, id, sha256Hex string, conflict ConflictPolicy) (CompleteResult, error) {
	s, err := u.load(ctx, actor, id, false)
	if err != nil {
		return CompleteResult{}, err
	}
	switch s.Status {
	case UploadCompleted:
		return u.completed(ctx, s)
	case UploadCompleting:
		return CompleteResult{Session: s}, nil
	case UploadActive:
	default:
		return CompleteResult{}, apperror.Conflict("upload_not_active", "This upload is "+string(s.Status))
	}
	if time.Now().After(s.ExpiresAt) {
		return CompleteResult{}, apperror.New(410, "upload_expired", "This upload session has expired; start a new one")
	}
	if s.Offset != s.Size {
		e := apperror.Conflict("upload_incomplete", "Not all bytes have been received yet")
		e.Details = map[string]string{"offset": strconv.FormatInt(s.Offset, 10), "size": strconv.FormatInt(s.Size, 10)}
		return CompleteResult{}, e
	}
	if !actor.CanModify(s.OwnerID) {
		return CompleteResult{}, errForbidden
	}
	var want []byte
	if sha256Hex != "" {
		b, err := hex.DecodeString(strings.ToLower(sha256Hex))
		if err != nil || len(b) != 32 {
			return CompleteResult{}, apperror.Validation(map[string]string{"sha256": "must be 64 hexadecimal characters"})
		}
		if s.SHA256 != "" && !strings.EqualFold(s.SHA256, sha256Hex) {
			return CompleteResult{}, apperror.Validation(map[string]string{"sha256": "differs from the checksum declared when the upload was created"})
		}
		want = b
	} else if s.SHA256 != "" {
		want, _ = hex.DecodeString(s.SHA256)
	}
	if conflict == "" {
		conflict = s.Conflict
	}

	// Claim the session: only one completion may run.
	var claimed bool
	if err := u.pool.QueryRow(ctx, `WITH c AS (UPDATE upload_sessions SET status = 'completing', updated_at = now(), last_error = ''
		WHERE id = $1 AND status = 'active' AND received_bytes = size_bytes RETURNING 1) SELECT EXISTS (SELECT 1 FROM c)`, s.ID).Scan(&claimed); err != nil {
		return CompleteResult{}, apperror.Internal(err)
	}
	if !claimed {
		cur, err := u.load(ctx, actor, id, false)
		if err != nil {
			return CompleteResult{}, err
		}
		return CompleteResult{Session: cur}, nil
	}
	wasInterrupted := s.Error == "interrupted"
	u.mu.Lock()
	u.running[s.ID] = true
	u.mu.Unlock()

	detached := context.WithoutCancel(withActor(ctx, actor))
	done := make(chan finishResult, 1)
	go func() { done <- u.finish(detached, actor, s, want, conflict, wasInterrupted) }()
	select {
	case r := <-done:
		return u.result(ctx, actor, s.ID, r)
	case <-time.After(20 * time.Second):
		cur, err := u.load(ctx, actor, id, false)
		return CompleteResult{Session: cur}, err
	case <-ctx.Done():
		return CompleteResult{}, ctx.Err()
	}
}

type finishResult struct {
	file *File
	err  error
}

func (u *Uploads) result(ctx context.Context, actor Actor, id string, r finishResult) (CompleteResult, error) {
	cur, err := u.load(ctx, actor, id, false)
	if err != nil {
		return CompleteResult{}, err
	}
	if r.err != nil {
		return CompleteResult{Session: cur}, r.err
	}
	return CompleteResult{Session: cur, File: r.file}, nil
}

func (u *Uploads) completed(ctx context.Context, s UploadSession) (CompleteResult, error) {
	if s.ResultFileID == nil {
		return CompleteResult{Session: s}, nil
	}
	f, err := u.svc.store.GetFile(ctx, s.OwnerID, *s.ResultFileID)
	if err != nil {
		return CompleteResult{Session: s}, nil // the file was since deleted; the session still records success
	}
	return CompleteResult{Session: s, File: &f}, nil
}

func (u *Uploads) finish(ctx context.Context, actor Actor, s UploadSession, want []byte, conflict ConflictPolicy, wasInterrupted bool) (res finishResult) {
	defer func() {
		u.mu.Lock()
		delete(u.running, s.ID)
		u.mu.Unlock()
	}()
	fail := func(err error) finishResult {
		code := "internal_error"
		var ae *apperror.Error
		if e := mapError(err); errors.As(e, &ae) {
			code = ae.Code
		}
		permanent := permanentFailureCodes[code]
		status := UploadActive
		if permanent {
			status = UploadFailed
		}
		if _, uerr := u.pool.Exec(context.WithoutCancel(ctx), `UPDATE upload_sessions SET status = $2, last_error = $3, updated_at = now() WHERE id = $1`, s.ID, status, code); uerr != nil {
			u.log.Error("could not record upload failure", "upload_id", s.ID, "error", uerr)
		}
		if permanent {
			_ = os.RemoveAll(u.sessionDir(s.ID))
		}
		u.log.Warn("upload completion failed", "upload_id", s.ID, "code", code, "permanent", permanent, "error", err)
		return finishResult{err: mapError(err)}
	}

	refs, err := u.chunks(s)
	if err != nil {
		return fail(err)
	}
	newReader := func(w []byte) *chunkReader {
		return &chunkReader{u: u, refs: refs, h: sha256.New(), want: w, size: s.Size}
	}

	// After an interruption the file may already have been created before the crash.
	if wasInterrupted && s.Kind == "file" {
		cr := newReader(want)
		if _, err := io.Copy(io.Discard, cr); err != nil {
			cr.Close()
			return fail(err)
		}
		cr.Close()
		if f := u.findCreated(ctx, s, cr.h.Sum(nil)); f != nil {
			return u.succeed(ctx, s, *f)
		}
	}

	cr := newReader(want)
	defer cr.Close()
	var f File
	switch s.Kind {
	case "version":
		var nf File
		nf, _, err = u.svc.UploadVersion(ctx, s.OwnerID, *s.FileID, cr, s.Size)
		f = nf
	default:
		f, err = u.svc.Upload(ctx, UploadInput{
			OwnerID: s.OwnerID, FolderID: s.FolderID, Name: s.Name, Body: cr, ContentLength: s.Size, Conflict: conflict,
		})
	}
	if err != nil {
		return fail(err)
	}
	return u.succeed(ctx, s, f)
}

func (u *Uploads) succeed(ctx context.Context, s UploadSession, f File) finishResult {
	if _, err := u.pool.Exec(ctx, `UPDATE upload_sessions SET status = 'completed', result_file_id = $2, last_error = '', updated_at = now() WHERE id = $1`, s.ID, f.ID); err != nil {
		u.log.Error("upload finished but the session could not be marked complete", "upload_id", s.ID, "error", err)
	}
	_ = os.RemoveAll(u.sessionDir(s.ID))
	u.log.Info("chunked upload completed", "upload_id", s.ID, "owner_id", s.OwnerID, "file_id", f.ID, "bytes", s.Size)
	return finishResult{file: &f}
}

func (u *Uploads) findCreated(ctx context.Context, s UploadSession, sum []byte) *File {
	row := u.pool.QueryRow(ctx, `SELECT `+fileCols+` FROM files WHERE owner_id = $1 AND folder_id IS NOT DISTINCT FROM $2::uuid
		AND lower(name) = lower($3) AND deleted_at IS NULL AND size_bytes = $4 AND checksum_sha256 = $5 AND created_at >= $6`,
		s.OwnerID, s.FolderID, s.Name, s.Size, sum, s.CreatedAt)
	f, err := scanFile(row)
	if err != nil {
		return nil
	}
	return &f
}

func (u *Uploads) Abort(ctx context.Context, actor Actor, id string) error {
	s, err := u.load(ctx, actor, id, true)
	if err != nil {
		return err
	}
	if s.Status == UploadCompleting {
		return apperror.Conflict("upload_completing", "The upload is being finalised and can no longer be cancelled")
	}
	if _, err := u.pool.Exec(ctx, `UPDATE upload_sessions SET status = 'aborted', updated_at = now() WHERE id = $1 AND status IN ('active','failed')`, s.ID); err != nil {
		return apperror.Internal(err)
	}
	_ = os.RemoveAll(u.sessionDir(s.ID))
	return nil
}

func (u *Uploads) Maintain(ctx context.Context) {
	u.mu.Lock()
	skip := make([]string, 0, len(u.running))
	for id := range u.running {
		skip = append(skip, id)
	}
	u.mu.Unlock()
	if tag, err := u.pool.Exec(ctx, `UPDATE upload_sessions SET status = 'active', last_error = 'interrupted', updated_at = now()
		WHERE status = 'completing' AND updated_at < now() - interval '2 minutes' AND NOT (id::text = ANY($1))`, skip); err != nil {
		u.log.Error("upload recovery failed", "error", err)
	} else if tag.RowsAffected() > 0 {
		u.log.Warn("resumed uploads whose completion was interrupted", "count", tag.RowsAffected())
	}

	rows, err := u.pool.Query(ctx, `DELETE FROM upload_sessions WHERE
		(status IN ('active','failed','aborted') AND expires_at < now())
		OR (status IN ('completed','aborted','failed') AND updated_at < now() - interval '1 hour')
		RETURNING id::text, status`)
	if err != nil {
		u.log.Error("upload cleanup failed", "error", err)
		return
	}
	var removed, expired int
	for rows.Next() {
		var id string
		var status UploadStatus
		if rows.Scan(&id, &status) == nil {
			_ = os.RemoveAll(u.sessionDir(id))
			removed++
			if status == UploadActive {
				expired++
			}
		}
	}
	rows.Close()
	if removed > 0 {
		u.log.Info("upload sessions cleaned up", "removed", removed, "abandoned", expired)
	}
	// 3.
	entries, err := os.ReadDir(u.dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !ids.Valid(e.Name()) {
			continue
		}
		fi, err := e.Info()
		if err != nil || time.Since(fi.ModTime()) < time.Hour {
			continue
		}
		var exists bool
		if u.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM upload_sessions WHERE id = $1)`, e.Name()).Scan(&exists) == nil && !exists {
			_ = os.RemoveAll(filepath.Join(u.dir, e.Name()))
			u.log.Info("removed orphaned upload directory", "upload_id", e.Name())
		}
	}
}

// UploadStats feeds the administration dashboard.
type UploadStats struct {
	Active        int        `json:"active"`
	Completing    int        `json:"completing"`
	ReceivedBytes int64      `json:"received_bytes"`
	DeclaredBytes int64      `json:"declared_bytes"`
	Oldest        *time.Time `json:"oldest,omitempty"`
}

func (u *Uploads) Stats(ctx context.Context) (UploadStats, error) {
	var st UploadStats
	err := u.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status = 'active'), count(*) FILTER (WHERE status = 'completing'),
		COALESCE(sum(received_bytes), 0), COALESCE(sum(size_bytes), 0), min(created_at)
		FROM upload_sessions WHERE status IN ('active','completing')`).Scan(&st.Active, &st.Completing, &st.ReceivedBytes, &st.DeclaredBytes, &st.Oldest)
	return st, err
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func syncDirPath(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
