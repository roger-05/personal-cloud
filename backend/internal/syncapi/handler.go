package syncapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/auth"
	"github.com/personal-cloud/personal-cloud/backend/internal/files"
	"github.com/personal-cloud/personal-cloud/backend/internal/httpx"
)

const (
	defaultPage = 500
	maxPage     = 2000
)

// Handler serves the sync API.
type Handler struct {
	files     *files.Service
	store     *Store
	hub       *Hub
	log       *slog.Logger
	pingEvery time.Duration
}

func NewHandler(fs *files.Service, st *Store, hub *Hub, log *slog.Logger, pingEvery time.Duration) *Handler {
	if pingEvery <= 0 {
		pingEvery = defaultPingEvery
	}
	return &Handler{files: fs, store: st, hub: hub, log: log, pingEvery: pingEvery}
}

func ownerID(r *http.Request) (string, error) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return "", apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	return u.ID, nil
}

func mapStoreErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errNotFound):
		return apperror.NotFound("not_found", "Not found")
	case errors.Is(err, ErrCursorExpired), errors.Is(err, ErrCursorAhead):
		return apperror.New(http.StatusGone, "cursor_expired", "The cursor is outside the retained history; re-read the whole tree")
	}
	return apperror.Internal(err)
}

type deviceRequest struct {
	Name          string `json:"name"`
	Platform      string `json:"platform"`
	ClientVersion string `json:"client_version"`
}

func (h *Handler) RegisterDevice(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	var req deviceRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 100 || len(req.Platform) > 50 || len(req.ClientVersion) > 50 {
		return apperror.Validation(map[string]string{"name": "required, at most 100 characters"})
	}
	d, token, err := h.store.CreateDevice(r.Context(), o, req.Name, req.Platform, req.ClientVersion)
	if err != nil {
		return apperror.Internal(err)
	}

	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"device": d, "token": token})
	return nil
}

func (h *Handler) ListDevices(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	ds, err := h.store.ListDevices(r.Context(), o)
	if err != nil {
		return apperror.Internal(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"devices": ds})
	return nil
}

func (h *Handler) RevokeDevice(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	ok, err := h.store.RevokeDevice(r.Context(), o, r.PathValue("id"))
	if err != nil {
		return mapStoreErr(err)
	}
	if !ok {
		return apperror.NotFound("not_found", "Device not found")
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) RevokeSelf(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	d, _ := DeviceFromContext(r.Context())
	if _, err := h.store.RevokeDevice(r.Context(), o, d.ID); err != nil {
		return mapStoreErr(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) Info(w http.ResponseWriter, r *http.Request) error {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	d, _ := DeviceFromContext(r.Context())
	head, err := h.store.Head(r.Context(), u.ID)
	if err != nil {
		return apperror.Internal(err)
	}
	usage, err := h.files.Usage(r.Context(), u.ID)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{
		"protocol": ProtocolVersion, "user": u, "device": d, "cursor": head,
		"usage": usage, "server_time": time.Now().UTC(),
	})
	return nil
}

func pageSize(r *http.Request) int {
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n < 1 {
		return defaultPage
	}
	return min(n, maxPage)
}

func (h *Handler) Changes(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	cursor, err := strconv.ParseInt(r.URL.Query().Get("cursor"), 10, 64)
	if err != nil || cursor < 0 {
		return apperror.BadRequest("invalid_cursor", "cursor must be a non-negative integer (0 for everything)")
	}
	page, err := h.store.Changes(r.Context(), o, cursor, pageSize(r))
	if err != nil {
		return mapStoreErr(err)
	}
	httpx.WriteJSON(w, http.StatusOK, page)
	return nil
}

func (h *Handler) Tree(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	after := r.URL.Query().Get("after")
	if after != "" && !files.IsID(after) {
		return apperror.BadRequest("invalid_after", "after must be an id from a previous page")
	}
	page, err := h.store.Tree(r.Context(), o, after, pageSize(r))
	if err != nil {
		return mapStoreErr(err)
	}
	httpx.WriteJSON(w, http.StatusOK, page)
	return nil
}

func (h *Handler) GetEntry(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	e, err := h.store.Entry(r.Context(), o, r.PathValue("id"))
	if err != nil {
		return mapStoreErr(err)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entry": e})
	return nil
}

type entryEnvelope struct {
	Entry     Entry `json:"entry"`
	Unchanged bool  `json:"unchanged,omitempty"`
}

func (h *Handler) reply(w http.ResponseWriter, r *http.Request, owner, id string, status int, unchanged bool) error {
	e, err := h.store.Entry(r.Context(), owner, id)
	if err != nil {
		return mapStoreErr(err)
	}
	httpx.WriteJSON(w, status, entryEnvelope{Entry: e, Unchanged: unchanged})
	return nil
}

func optionalID(v string) *string {
	if v == "" || v == "root" {
		return nil
	}
	return &v
}

func (h *Handler) CreateFolder(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	var req struct {
		Name     string  `json:"name"`
		ParentID *string `json:"parent_id"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	f, err := h.files.CreateFolder(r.Context(), o, req.ParentID, req.Name)
	if err != nil {
		return err
	}
	return h.reply(w, r, o, f.ID, http.StatusCreated, false)
}

var errChecksum = apperror.New(http.StatusUnprocessableEntity, "checksum_mismatch",
	"The uploaded bytes do not match the declared X-Content-SHA256 (the file probably changed while it was being sent)")

// verifyReader fails the read at EOF when the bytes that flowed through do not hash to the declared value.
type verifyReader struct {
	r    io.Reader
	h    hash.Hash
	want string
}

func newVerifyReader(r io.Reader, want string) *verifyReader {
	return &verifyReader{r: r, h: sha256.New(), want: want}
}

func (v *verifyReader) Read(p []byte) (int, error) {
	n, err := v.r.Read(p)
	v.h.Write(p[:n])
	if err == io.EOF && hex.EncodeToString(v.h.Sum(nil)) != v.want {
		return n, errChecksum
	}
	return n, err
}

func declaredSHA(r *http.Request) (string, error) {
	s := strings.ToLower(r.Header.Get("X-Content-SHA256"))
	if len(s) != 64 {
		return "", apperror.BadRequest("missing_checksum", "X-Content-SHA256 (64 hex characters) is required")
	}
	if _, err := hex.DecodeString(s); err != nil {
		return "", apperror.BadRequest("missing_checksum", "X-Content-SHA256 must be hexadecimal")
	}
	return s, nil
}

// CreateFile uploads a new file: POST ?parent_id=&name= with the raw bytes as the body.
func (h *Handler) CreateFile(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	want, err := declaredSHA(r)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	body := httpx.RollingReadBody(w, r.Body, httpx.StreamIdleTimeout)
	f, err := h.files.Upload(r.Context(), files.UploadInput{
		OwnerID: o, FolderID: optionalID(q.Get("parent_id")), Name: q.Get("name"),
		Body: newVerifyReader(body, want), ContentLength: r.ContentLength, Conflict: files.ConflictReject,
	})
	if err != nil {
		return err
	}
	httpx.ExtendWriteDeadline(w, 30*time.Second)
	return h.reply(w, r, o, f.ID, http.StatusCreated, false)
}

func requiredInt(r *http.Request, key string) (int64, error) {
	n, err := strconv.ParseInt(r.URL.Query().Get(key), 10, 64)
	if err != nil || n < 0 {
		return 0, apperror.BadRequest("missing_"+key, key+" is required and must be a non-negative integer")
	}
	return n, nil
}

func versionConflict(cur Entry) error {
	e := apperror.Conflict("version_conflict", "The file was changed by someone else since the version you based your change on")
	e.Details = map[string]string{"current_version": strconv.Itoa(cur.Version)}
	return e
}

// PutContent uploads a new version of a file, but only if the file is still at base_version.
func (h *Handler) PutContent(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	want, err := declaredSHA(r)
	if err != nil {
		return err
	}
	base, err := requiredInt(r, "base_version")
	if err != nil {
		return err
	}
	cur, err := h.store.Entry(r.Context(), o, id)
	if err != nil {
		return mapStoreErr(err)
	}
	if cur.Deleted || cur.Kind != "file" {
		return apperror.NotFound("not_found", "File not found")
	}
	if cur.SHA256 == want {
		httpx.WriteJSON(w, http.StatusOK, entryEnvelope{Entry: cur, Unchanged: true})
		return nil
	}
	if int64(cur.Version) != base {
		return versionConflict(cur)
	}
	ctx := files.WithGuard(r.Context(), files.RequireFileVersion(id, int(base)))
	body := httpx.RollingReadBody(w, r.Body, httpx.StreamIdleTimeout)
	if _, _, err := h.files.UploadVersion(ctx, o, id, newVerifyReader(body, want), r.ContentLength); err != nil {
		return err
	}
	httpx.ExtendWriteDeadline(w, 30*time.Second)
	return h.reply(w, r, o, id, http.StatusOK, false)
}

type optionalParent struct {
	Set bool
	ID  *string
}

func (o *optionalParent) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	o.ID = &s
	return nil
}

// Move renames and/or moves a file or folder, but only if it is still at base_revision.
func (h *Handler) Move(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	var req struct {
		Name         *string        `json:"name"`
		ParentID     optionalParent `json:"parent_id"`
		BaseRevision *int64         `json:"base_revision"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.BaseRevision == nil {
		return apperror.BadRequest("missing_base_revision", "base_revision is required")
	}
	id := r.PathValue("id")
	cur, err := h.store.Entry(r.Context(), o, id)
	if err != nil {
		return mapStoreErr(err)
	}
	if cur.Deleted {
		return apperror.NotFound("not_found", "Item not found")
	}
	ctx := files.WithGuard(r.Context(), files.RequireRevision(cur.Kind, id, *req.BaseRevision))
	parent := files.ParentRef{Set: req.ParentID.Set, ID: req.ParentID.ID}
	if cur.Kind == "folder" {
		_, err = h.files.UpdateFolder(ctx, o, id, req.Name, parent)
	} else {
		_, err = h.files.UpdateFile(ctx, o, id, req.Name, parent)
	}
	if err != nil {
		return err
	}
	return h.reply(w, r, o, id, http.StatusOK, false)
}

// DeleteFile moves a file to the trash, but only if it is still at base_version: a device that deleted its copy of version 3 must not remove...
func (h *Handler) DeleteFile(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	base, err := requiredInt(r, "base_version")
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	ctx := files.WithGuard(r.Context(), files.RequireFileVersion(id, int(base)))
	if err := h.files.DeleteFile(ctx, o, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) DeleteFolder(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	ctx := files.WithGuard(r.Context(), files.RequireFolderEmpty(id))
	if err := h.files.DeleteFolder(ctx, o, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Content streams a file's bytes.
func (h *Handler) Content(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	f, fh, err := h.files.OpenFile(r.Context(), o, r.PathValue("id"))
	if err != nil {
		return err
	}
	defer fh.Close()
	e, err := h.store.Entry(r.Context(), o, f.ID)
	if err != nil {
		return mapStoreErr(err)
	}
	hd := w.Header()
	hd.Set("Content-Type", "application/octet-stream")
	hd.Set("ETag", `"`+f.SHA256+`"`)
	hd.Set("X-Content-SHA256", f.SHA256)
	hd.Set("X-File-Version", strconv.Itoa(e.Version))
	http.ServeContent(httpx.RollingResponseWriter(w, httpx.StreamIdleTimeout), r, "", f.UpdatedAt, fh)
	return nil
}

var upgrader = websocket.Upgrader{
	ReadBufferSize: 1024, WriteBufferSize: 1024,
	// Desktop clients send no Origin header.
	CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" },
}

const (
	readWindow       = 70 * time.Second
	defaultPingEvery = 25 * time.Second
)

func (h *Handler) WS(w http.ResponseWriter, r *http.Request) error {
	o, err := ownerID(r)
	if err != nil {
		return err
	}
	d, _ := DeviceFromContext(r.Context())
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return nil
	}
	defer conn.Close()

	sub := h.hub.SubscribeDevice(o, d.ID)
	defer sub.Close()

	send := func(kind string) error {
		head, err := h.store.Head(context.Background(), o)
		if err != nil {
			return err
		}
		_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		return conn.WriteJSON(map[string]any{"type": kind, "cursor": head})
	}
	if err := send("hello"); err != nil {
		return nil
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		conn.SetReadLimit(1 << 10)
		_ = conn.SetReadDeadline(time.Now().Add(readWindow))
		conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(readWindow)) })
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()

	tick := time.NewTicker(h.pingEvery)
	defer tick.Stop()
	for {
		select {
		case <-done:
			return nil
		case <-r.Context().Done():
			return nil
		case <-sub.C:
			if err := send("changed"); err != nil {
				return nil
			}
		case <-tick.C:
			if !h.store.DeviceActive(context.Background(), d.ID) {
				_ = conn.WriteControl(websocket.CloseMessage,
					websocket.FormatCloseMessage(websocket.ClosePolicyViolation, "device revoked"), time.Now().Add(time.Second))
				return nil
			}
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(10*time.Second)); err != nil {
				return nil
			}
		}
	}
}
