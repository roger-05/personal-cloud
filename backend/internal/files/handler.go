package files

import (
	"encoding/json"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/auth"
	"github.com/personal-cloud/personal-cloud/backend/internal/httpx"
)

// Handler exposes the module over REST.
type Handler struct {
	svc *Service
	log *slog.Logger
}

func NewHandler(svc *Service, log *slog.Logger) *Handler { return &Handler{svc: svc, log: log} }

func owner(r *http.Request) (string, error) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return "", apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	return u.ID, nil
}

type optionalParent struct {
	Set bool
	ID  *string
}

func (o *optionalParent) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.ID = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	o.ID = &s
	return nil
}

func (o optionalParent) ref() ParentRef { return ParentRef{Set: o.Set, ID: o.ID} }

type folderEnvelope struct {
	Folder Folder `json:"folder"`
}
type fileEnvelope struct {
	File File `json:"file"`
}
type usageEnvelope struct {
	Usage Usage `json:"usage"`
}

// GetFolder lists a folder's contents.
func (h *Handler) GetFolder(w http.ResponseWriter, r *http.Request) error {
	var (
		acc Access
		err error
		id  = r.PathValue("id")
	)
	if id == "root" {
		id = ""
		acc, err = h.forSpace(r, r.URL.Query().Get("owner_id"), false)
	} else {
		acc, err = h.forFolder(r, id, false)
	}
	if err != nil {
		return err
	}
	c, err := h.svc.Contents(acc.Ctx, acc.Owner, id)
	if err != nil {
		return err
	}
	if c.Owner, err = h.svc.Owner(acc.Ctx, acc.Owner); err != nil {
		return err
	}
	c.Owner.IsYou = acc.Owner == acc.Actor.ID
	c.Permissions = acc.Actor.Permissions(acc.Owner)
	httpx.WriteJSON(w, http.StatusOK, c)
	return nil
}

// Library lists everyone whose files can be browsed (id and display name only; email addresses are visible to administrators alone).
func (h *Handler) Library(w http.ResponseWriter, r *http.Request) error {
	a, err := actorOf(r)
	if err != nil {
		return err
	}
	owners, err := h.svc.Owners(r.Context())
	if err != nil {
		return err
	}
	for i := range owners {
		owners[i].IsYou = owners[i].ID == a.ID
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"owners": owners})
	return nil
}

func (h *Handler) CreateFolder(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name     string  `json:"name"`
		ParentID *string `json:"parent_id"`
		// OwnerID names whose top level the folder goes in (administrators only; ignored for anyone else's own space).
		OwnerID string `json:"owner_id"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	acc, err := h.forParent(r, req.ParentID, req.OwnerID, true)
	if err != nil {
		return err
	}
	f, err := h.svc.CreateFolder(acc.Ctx, acc.Owner, req.ParentID, req.Name)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, folderEnvelope{Folder: f})
	return nil
}

type updateRequest struct {
	Name     *string        `json:"name"`
	ParentID optionalParent `json:"parent_id"`
}

func (h *Handler) UpdateFolder(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFolder(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	var req updateRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := h.checkMoveTarget(r, acc, req.ParentID); err != nil {
		return err
	}
	f, err := h.svc.UpdateFolder(acc.Ctx, acc.Owner, r.PathValue("id"), req.Name, req.ParentID.ref())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, folderEnvelope{Folder: f})
	return nil
}

func (h *Handler) DeleteFolder(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFolder(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	if err := h.svc.DeleteFolder(acc.Ctx, acc.Owner, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func parseConflict(v string, def ConflictPolicy) (ConflictPolicy, error) {
	switch v {
	case "":
		return def, nil
	case string(ConflictReject), string(ConflictRename):
		return ConflictPolicy(v), nil
	}
	return "", apperror.BadRequest("invalid_conflict", "conflict must be \"reject\" or \"rename\"")
}

func (h *Handler) Upload(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()
	var parent *string
	if v := q.Get("parent_id"); v != "" && v != "root" {
		parent = &v
	}
	// Authorise before accepting a single byte.
	acc, err := h.forParent(r, parent, q.Get("owner_id"), true)
	if err != nil {
		return err
	}
	policy, err := parseConflict(q.Get("conflict"), ConflictReject)
	if err != nil {
		return err
	}
	if mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type")); perr != nil || mt != "multipart/form-data" {
		return apperror.New(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be multipart/form-data")
	}

	r.Body = httpx.RollingReadBody(w, r.Body, httpx.StreamIdleTimeout)
	mr, err := r.MultipartReader()
	if err != nil {
		return apperror.BadRequest("invalid_multipart", "Request body is not valid multipart/form-data")
	}
	part, err := mr.NextPart()
	if err != nil {
		return apperror.BadRequest("invalid_multipart", "Request contains no file")
	}
	if part.FormName() != "file" || part.FileName() == "" {
		return apperror.BadRequest("missing_file", `The first form part must be a file in a field named "file"`)
	}

	f, err := h.svc.Upload(acc.Ctx, UploadInput{
		OwnerID:       acc.Owner,
		FolderID:      parent,
		Name:          SanitizeUploadName(part.FileName()),
		Body:          part,
		ContentLength: r.ContentLength,
		Conflict:      policy,
	})
	if err != nil {
		return err
	}
	// Persisting a large file can take a while (fsync); make sure the reply can still be written.
	httpx.ExtendWriteDeadline(w, 30*time.Second)

	// One file per request.
	if _, nerr := mr.NextPart(); nerr == nil {
		_ = h.svc.DiscardUpload(acc.Ctx, acc.Owner, f.ID)
		return apperror.BadRequest("multiple_files", "Upload one file per request")
	}
	httpx.WriteJSON(w, http.StatusCreated, fileEnvelope{File: f})
	return nil
}

func (h *Handler) GetFile(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), false)
	if err != nil {
		return err
	}
	f, err := h.svc.GetFile(acc.Ctx, acc.Owner, r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, fileEnvelope{File: f})
	return nil
}

// Download streams the file.
func (h *Handler) Download(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), false)
	if err != nil {
		return err
	}
	f, fh, err := h.svc.OpenFile(acc.Ctx, acc.Owner, r.PathValue("id"))
	if err != nil {
		return err
	}
	defer fh.Close()

	// Resumed or ranged requests are not new downloads; log the first one.
	if rg := r.Header.Get("Range"); rg == "" || rg == "bytes=0-" {
		h.svc.RecordDownload(acc.Ctx, acc.Owner, f, 0)
	}
	hd := w.Header()
	hd.Set("Content-Type", f.MimeType)
	// "no-transform" stops intermediaries (including the Next.js proxy) from compressing, which would defeat Content-Length and Range.
	hd.Set("Cache-Control", "private, no-cache, no-transform")
	hd.Set("ETag", `"`+f.SHA256+`"`)
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}); cd != "" {
		hd.Set("Content-Disposition", cd)
	} else {
		hd.Set("Content-Disposition", "attachment")
	}
	http.ServeContent(httpx.RollingResponseWriter(w, httpx.StreamIdleTimeout), r, "", f.UpdatedAt, fh)
	return nil
}

func (h *Handler) UpdateFile(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	var req updateRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := h.checkMoveTarget(r, acc, req.ParentID); err != nil {
		return err
	}
	f, err := h.svc.UpdateFile(acc.Ctx, acc.Owner, r.PathValue("id"), req.Name, req.ParentID.ref())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, fileEnvelope{File: f})
	return nil
}

// Anyone may copy any file they can see; the copy always lands somewhere the caller may write: their own space (the default for someone...
func (h *Handler) CopyFile(w http.ResponseWriter, r *http.Request) error {
	src, err := h.forFile(r, r.PathValue("id"), false)
	if err != nil {
		return err
	}
	var req struct {
		Name     *string        `json:"name"`
		ParentID optionalParent `json:"parent_id"`
		Conflict string         `json:"conflict"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	policy, err := parseConflict(req.Conflict, ConflictRename)
	if err != nil {
		return err
	}
	dest := req.ParentID.ref()
	dstOwner := src.Owner
	switch {
	case dest.Set && dest.ID != nil:
		d, err := h.forFolder(r, *dest.ID, true)
		if err != nil {
			return err
		}
		dstOwner = d.Owner
	case dest.Set:
		d, err := h.forSpace(r, "", true)
		if err != nil {
			return err
		}
		dstOwner = d.Owner
	case !src.Actor.CanModify(src.Owner): // no destination, not theirs to write beside
		dstOwner, dest = src.Actor.ID, ParentRef{Set: true}
	}

	httpx.ExtendWriteDeadline(w, 10*time.Minute)
	f, err := h.svc.CopyFileAs(src.Ctx, src.Owner, dstOwner, r.PathValue("id"), dest, req.Name, policy)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, fileEnvelope{File: f})
	return nil
}

func (h *Handler) DeleteFile(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	if err := h.svc.DeleteFile(acc.Ctx, acc.Owner, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) Usage(w http.ResponseWriter, r *http.Request) error {
	o, err := owner(r)
	if err != nil {
		return err
	}
	u, err := h.svc.Usage(r.Context(), o)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, usageEnvelope{Usage: u})
	return nil
}

func versionParam(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("version"))
	if err != nil || n < 1 || n > 1<<30 {
		return 0, mapError(ErrNotFound)
	}
	return n, nil
}

// singleFilePart validates a multipart upload request and returns its one file part.
func singleFilePart(w http.ResponseWriter, r *http.Request) (*multipart.Reader, *multipart.Part, error) {
	if mt, _, perr := mime.ParseMediaType(r.Header.Get("Content-Type")); perr != nil || mt != "multipart/form-data" {
		return nil, nil, apperror.New(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be multipart/form-data")
	}
	r.Body = httpx.RollingReadBody(w, r.Body, httpx.StreamIdleTimeout)
	mr, err := r.MultipartReader()
	if err != nil {
		return nil, nil, apperror.BadRequest("invalid_multipart", "Request body is not valid multipart/form-data")
	}
	part, err := mr.NextPart()
	if err != nil {
		return nil, nil, apperror.BadRequest("invalid_multipart", "Request contains no file")
	}
	if part.FormName() != "file" || part.FileName() == "" {
		return nil, nil, apperror.BadRequest("missing_file", `The first form part must be a file in a field named "file"`)
	}
	return mr, part, nil
}

func attachment(w http.ResponseWriter, name string) {
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	} else {
		w.Header().Set("Content-Disposition", "attachment")
	}
}

type versionEnvelope struct {
	File    File    `json:"file"`
	Version Version `json:"version"`
}

func (h *Handler) ListVersions(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), false)
	if err != nil {
		return err
	}
	vs, err := h.svc.Versions(acc.Ctx, acc.Owner, r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"versions": vs})
	return nil
}

func (h *Handler) UploadVersion(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	// Refuse before reading a byte if the file is not the caller's to change.
	if _, err := h.svc.GetFile(acc.Ctx, acc.Owner, id); err != nil {
		return err
	}
	mr, part, err := singleFilePart(w, r)
	if err != nil {
		return err
	}
	f, v, err := h.svc.UploadVersion(acc.Ctx, acc.Owner, id, part, r.ContentLength)
	if err != nil {
		return err
	}
	httpx.ExtendWriteDeadline(w, 30*time.Second)
	if _, nerr := mr.NextPart(); nerr == nil {
		_ = h.svc.UndoVersion(acc.Ctx, acc.Owner, id, v.Number)
		return apperror.BadRequest("multiple_files", "Upload one file per request")
	}
	httpx.WriteJSON(w, http.StatusCreated, versionEnvelope{File: f, Version: v})
	return nil
}

func (h *Handler) DownloadVersion(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), false)
	if err != nil {
		return err
	}
	n, err := versionParam(r)
	if err != nil {
		return err
	}
	f, v, fh, err := h.svc.OpenVersion(acc.Ctx, acc.Owner, r.PathValue("id"), n)
	if err != nil {
		return err
	}
	defer fh.Close()
	if rg := r.Header.Get("Range"); rg == "" || rg == "bytes=0-" {
		h.svc.RecordDownload(acc.Ctx, acc.Owner, f, n)
	}
	hd := w.Header()
	hd.Set("Content-Type", v.MimeType)
	hd.Set("Cache-Control", "private, no-cache, no-transform")
	hd.Set("ETag", `"`+v.SHA256+`"`)
	attachment(w, f.Name)
	http.ServeContent(httpx.RollingResponseWriter(w, httpx.StreamIdleTimeout), r, "", v.CreatedAt, fh)
	return nil
}

func (h *Handler) RestoreVersion(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	n, err := versionParam(r)
	if err != nil {
		return err
	}
	httpx.ExtendWriteDeadline(w, 10*time.Minute)
	f, v, err := h.svc.RestoreVersion(acc.Ctx, acc.Owner, r.PathValue("id"), n)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, versionEnvelope{File: f, Version: v})
	return nil
}

func (h *Handler) DeleteVersion(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), true)
	if err != nil {
		return err
	}
	n, err := versionParam(r)
	if err != nil {
		return err
	}
	if err := h.svc.DeleteVersion(acc.Ctx, acc.Owner, r.PathValue("id"), n); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) Preview(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), false)
	if err != nil {
		return err
	}
	f, err := h.svc.GetFile(acc.Ctx, acc.Owner, r.PathValue("id"))
	if err != nil {
		return err
	}
	p, err := h.svc.PreviewOf(f)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"file": f, "preview": p})
	return nil
}

func ServeInline(w http.ResponseWriter, r *http.Request, svc *Service, f File) error {
	fh, mt, err := svc.OpenInline(f)
	if err != nil {
		return err
	}
	defer fh.Close()
	hd := w.Header()
	hd.Set("Content-Type", mt)
	hd.Set("Cache-Control", "private, no-cache, no-transform")
	hd.Set("ETag", `"`+f.SHA256+`"`)
	hd.Set("X-Frame-Options", "SAMEORIGIN")
	if mt == "application/pdf" {
		hd.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'self'")
	} else {
		hd.Set("Content-Security-Policy", "default-src 'none'; sandbox; frame-ancestors 'self'")
	}
	if cd := mime.FormatMediaType("inline", map[string]string{"filename": f.Name}); cd != "" {
		hd.Set("Content-Disposition", cd)
	} else {
		hd.Set("Content-Disposition", "inline")
	}
	http.ServeContent(httpx.RollingResponseWriter(w, httpx.StreamIdleTimeout), r, "", f.UpdatedAt, fh)
	return nil
}

func (h *Handler) Inline(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forFile(r, r.PathValue("id"), false)
	if err != nil {
		return err
	}
	f, err := h.svc.GetFile(acc.Ctx, acc.Owner, r.PathValue("id"))
	if err != nil {
		return err
	}
	return ServeInline(w, r, h.svc, f)
}

func ParseTime(v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return &t, nil
		}
	}
	return nil, apperror.BadRequest("invalid_date", "Dates must be RFC 3339 timestamps or YYYY-MM-DD")
}

func intParam(q map[string][]string, key string, def int) (int, error) {
	v := ""
	if vs := q[key]; len(vs) > 0 {
		v = vs[0]
	}
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 1_000_000 {
		return 0, apperror.Validation(map[string]string{key: "must be a non-negative integer"})
	}
	return n, nil
}

func (h *Handler) Search(w http.ResponseWriter, r *http.Request) error {
	q := r.URL.Query()

	var acc Access
	var err error
	if fid := q.Get("folder_id"); IsID(fid) && q.Get("owner_id") == "" {
		acc, err = h.forFolder(r, fid, false)
	} else {
		acc, err = h.forSpace(r, q.Get("owner_id"), false)
	}
	if err != nil {
		return err
	}
	p := SearchParams{
		Text: q.Get("q"), Category: strings.ToLower(q.Get("type")), Ext: q.Get("ext"),
		FolderID: q.Get("folder_id"), Sort: q.Get("sort"),
	}
	switch q.Get("order") {
	case "", "asc":
	case "desc":
		p.Desc = true
	default:
		return apperror.Validation(map[string]string{"order": "must be asc or desc"})
	}
	if v := q.Get("recursive"); v != "" {
		b, perr := strconv.ParseBool(v)
		if perr != nil {
			return apperror.Validation(map[string]string{"recursive": "must be true or false"})
		}
		p.Recursive = &b
	}
	if p.After, err = ParseTime(q.Get("modified_after")); err != nil {
		return err
	}
	if p.Before, err = ParseTime(q.Get("modified_before")); err != nil {
		return err
	}
	if p.Limit, err = intParam(q, "limit", 0); err != nil {
		return err
	}
	if p.Offset, err = intParam(q, "offset", 0); err != nil {
		return err
	}
	res, err := h.svc.Search(acc.Ctx, acc.Owner, p)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, res)
	return nil
}

func (h *Handler) Recent(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forSpace(r, r.URL.Query().Get("owner_id"), false)
	if err != nil {
		return err
	}
	limit, err := intParam(r.URL.Query(), "limit", 0)
	if err != nil {
		return err
	}
	items, err := h.svc.Recent(acc.Ctx, acc.Owner, limit)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (h *Handler) ListTrash(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forSpace(r, r.URL.Query().Get("owner_id"), true)
	if err != nil {
		return err
	}
	entries, err := h.svc.Trash(acc.Ctx, acc.Owner)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"entries": entries})
	return nil
}

func (h *Handler) RestoreTrash(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forSpace(r, r.URL.Query().Get("owner_id"), true)
	if err != nil {
		return err
	}
	res, err := h.svc.RestoreTrash(acc.Ctx, acc.Owner, r.PathValue("kind"), r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"restored": res})
	return nil
}

func (h *Handler) PurgeTrash(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forSpace(r, r.URL.Query().Get("owner_id"), true)
	if err != nil {
		return err
	}
	if err := h.svc.PurgeTrash(acc.Ctx, acc.Owner, r.PathValue("kind"), r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) EmptyTrash(w http.ResponseWriter, r *http.Request) error {
	acc, err := h.forSpace(r, r.URL.Query().Get("owner_id"), true)
	if err != nil {
		return err
	}
	httpx.ExtendWriteDeadline(w, 5*time.Minute)
	n, err := h.svc.EmptyTrash(acc.Ctx, acc.Owner)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"deleted": n})
	return nil
}

var _ = json.Marshal

// UploadHandler serves the resumable upload API.
type UploadHandler struct {
	*Handler
	up *Uploads
}

func NewUploadHandler(h *Handler, up *Uploads) *UploadHandler {
	return &UploadHandler{Handler: h, up: up}
}

type uploadEnvelope struct {
	Upload UploadSession `json:"upload"`
}

func (h *UploadHandler) actor(r *http.Request) (Actor, error) { return actorOf(r) }

// Create opens a session.
func (h *UploadHandler) Create(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Name     string  `json:"name"`
		Size     *int64  `json:"size"`
		SHA256   string  `json:"sha256"`
		ParentID *string `json:"parent_id"`
		OwnerID  string  `json:"owner_id"`
		FileID   *string `json:"file_id"`
		Conflict string  `json:"conflict"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if req.Size == nil {
		return apperror.Validation(map[string]string{"size": "is required"})
	}
	policy, err := parseConflict(req.Conflict, ConflictReject)
	if err != nil {
		return err
	}
	var acc Access
	if req.FileID != nil {
		if !IsID(*req.FileID) {
			return apperror.Validation(map[string]string{"file_id": "must be a file id"})
		}
		if acc, err = h.forFile(r, *req.FileID, true); err != nil {
			return err
		}
	} else {
		parent := req.ParentID
		if parent != nil && (*parent == "" || *parent == "root") {
			parent = nil
		}
		if acc, err = h.forParent(r, parent, req.OwnerID, true); err != nil {
			return err
		}
		req.ParentID = parent
	}
	s, err := h.up.Create(acc.Ctx, CreateRequest{
		Actor: acc.Actor, OwnerID: acc.Owner, FolderID: req.ParentID, FileID: req.FileID,
		Name: SanitizeUploadName(req.Name), Size: *req.Size, SHA256: req.SHA256, Conflict: policy,
	})
	if err != nil {
		return err
	}
	w.Header().Set("Location", "/api/v1/uploads/"+s.ID)
	httpx.WriteJSON(w, http.StatusCreated, uploadEnvelope{Upload: s})
	return nil
}

func (h *UploadHandler) List(w http.ResponseWriter, r *http.Request) error {
	a, err := h.actor(r)
	if err != nil {
		return err
	}
	list, err := h.up.List(r.Context(), a)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"uploads": list, "max_chunk_bytes": h.up.MaxChunk()})
	return nil
}

func (h *UploadHandler) Get(w http.ResponseWriter, r *http.Request) error {
	a, err := h.actor(r)
	if err != nil {
		return err
	}
	s, err := h.up.Get(r.Context(), a, r.PathValue("id"))
	if err != nil {
		return err
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(s.Offset, 10))
	httpx.WriteJSON(w, http.StatusOK, uploadEnvelope{Upload: s})
	return nil
}

// Append receives one chunk: PATCH /uploads/{id}?offset=N with the raw bytes.
func (h *UploadHandler) Append(w http.ResponseWriter, r *http.Request) error {
	a, err := h.actor(r)
	if err != nil {
		return err
	}
	off, err := strconv.ParseInt(r.URL.Query().Get("offset"), 10, 64)
	if err != nil || off < 0 {
		return apperror.Validation(map[string]string{"offset": "is required and must be a non-negative integer"})
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/octet-stream" {
		return apperror.New(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/octet-stream")
	}
	if r.ContentLength > h.up.MaxChunk() {
		return apperror.New(http.StatusRequestEntityTooLarge, "chunk_too_large", "The chunk is larger than the server accepts")
	}
	r.Body = httpx.RollingReadBody(w, r.Body, httpx.StreamIdleTimeout)
	s, err := h.up.Append(withActor(r.Context(), a), a, r.PathValue("id"), off, r.Body, r.Header.Get("X-Chunk-SHA256"))
	if err != nil {
		return err
	}
	w.Header().Set("Upload-Offset", strconv.FormatInt(s.Offset, 10))
	httpx.WriteJSON(w, http.StatusOK, uploadEnvelope{Upload: s})
	return nil
}

func (h *UploadHandler) Complete(w http.ResponseWriter, r *http.Request) error {
	a, err := h.actor(r)
	if err != nil {
		return err
	}
	var req struct {
		SHA256   string `json:"sha256"`
		Conflict string `json:"conflict"`
	}
	if r.ContentLength != 0 {
		if err := httpx.DecodeJSON(w, r, &req); err != nil {
			return err
		}
	}
	policy, err := parseConflict(req.Conflict, "")
	if err != nil {
		return err
	}
	httpx.ExtendWriteDeadline(w, 60*time.Second)
	res, err := h.up.Complete(withActor(r.Context(), a), a, r.PathValue("id"), req.SHA256, policy)
	if err != nil {
		return err
	}
	if res.File == nil {
		if res.Session.Status == "completed" || res.Session.Status == "completing" {
			httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"upload": res.Session})
			return nil
		}
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"upload": res.Session, "file": res.File})
	return nil
}

func (h *UploadHandler) Abort(w http.ResponseWriter, r *http.Request) error {
	a, err := h.actor(r)
	if err != nil {
		return err
	}
	if err := h.up.Abort(withActor(r.Context(), a), a, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
