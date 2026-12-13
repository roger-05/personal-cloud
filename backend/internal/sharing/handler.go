package sharing

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"mime"
	"net/http"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/auth"
	"github.com/personal-cloud/personal-cloud/backend/internal/files"
	"github.com/personal-cloud/personal-cloud/backend/internal/httpx"
)

const UnlockCookie = "pc_share"

type Handler struct {
	svc          *Service
	files        *files.Service
	cookieSecure bool
	log          *slog.Logger
}

func NewHandler(svc *Service, filesSvc *files.Service, cookieSecure bool, log *slog.Logger) *Handler {
	return &Handler{svc: svc, files: filesSvc, cookieSecure: cookieSecure, log: log}
}

func owner(r *http.Request) (string, error) {
	u, ok := auth.UserFromContext(r.Context())
	if !ok {
		return "", apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	return u.ID, nil
}

func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		o.Null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) error {
	o, err := owner(r)
	if err != nil {
		return err
	}
	var req struct {
		Password      *string             `json:"password"`
		AllowDownload *bool               `json:"allow_download"`
		ExpiresAt     Optional[time.Time] `json:"expires_at"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	sh, err := h.svc.Create(r.Context(), o, r.PathValue("id"), CreateInput{Password: req.Password, AllowDownload: req.AllowDownload, ExpiresAt: req.ExpiresAt})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"share": sh})
	return nil
}

func (h *Handler) ListForFile(w http.ResponseWriter, r *http.Request) error {
	o, err := owner(r)
	if err != nil {
		return err
	}
	list, err := h.svc.List(r.Context(), o, r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"shares": list})
	return nil
}

func (h *Handler) ListAll(w http.ResponseWriter, r *http.Request) error {
	o, err := owner(r)
	if err != nil {
		return err
	}
	list, err := h.svc.List(r.Context(), o, "")
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"shares": list})
	return nil
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) error {
	o, err := owner(r)
	if err != nil {
		return err
	}
	sh, err := h.svc.Get(r.Context(), o, r.PathValue("id"))
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"share": sh})
	return nil
}

func (h *Handler) Update(w http.ResponseWriter, r *http.Request) error {
	o, err := owner(r)
	if err != nil {
		return err
	}
	var req struct {
		Password      Optional[string]    `json:"password"`
		AllowDownload *bool               `json:"allow_download"`
		ExpiresAt     Optional[time.Time] `json:"expires_at"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	sh, err := h.svc.Update(r.Context(), o, r.PathValue("id"), UpdateInput{Password: req.Password, AllowDownload: req.AllowDownload, ExpiresAt: req.ExpiresAt})
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"share": sh})
	return nil
}

func (h *Handler) Revoke(w http.ResponseWriter, r *http.Request) error {
	o, err := owner(r)
	if err != nil {
		return err
	}
	if err := h.svc.Revoke(r.Context(), o, r.PathValue("id")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) access(r *http.Request) (*Access, error) {
	cookie := ""
	if c, err := r.Cookie(UnlockCookie); err == nil {
		cookie = c.Value
	}
	return h.svc.Resolve(r.Context(), r.PathValue("token"), cookie)
}

// requireUnlocked turns a not-yet-unlocked password link into 401.
func requireUnlocked(a *Access) error {
	if !a.Unlocked {
		return apperror.Unauthorized("password_required", "This link is protected by a password")
	}
	return nil
}

type publicFile struct {
	Name     string `json:"name"`
	Size     int64  `json:"size_bytes"`
	MimeType string `json:"mime_type"`
	Category string `json:"category"`
}

// Meta describes the link.
func (h *Handler) Meta(w http.ResponseWriter, r *http.Request) error {
	a, err := h.access(r)
	if err != nil {
		return err
	}
	out := map[string]any{"requires_password": a.RequiresPassword(), "unlocked": a.Unlocked}
	if a.Unlocked {
		f, err := h.svc.File(r.Context(), a)
		if err != nil {
			return err
		}
		out["file"] = publicFile{Name: f.Name, Size: f.Size, MimeType: f.MimeType, Category: files.Classify(f.MimeType, f.Name)}
		out["allow_download"] = a.AllowDownload()
		out["expires_at"] = a.ExpiresAt()
		h.svc.Opened(r.Context(), a)
	}
	httpx.WriteJSON(w, http.StatusOK, out)
	return nil
}

func (h *Handler) Unlock(w http.ResponseWriter, r *http.Request) error {
	a, err := h.access(r)
	if err != nil {
		return err
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	tok, err := h.svc.Unlock(r.Context(), a, req.Password)
	if err != nil {
		if ae := apperror.From(err); ae.Status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", ae.Details["retry_after"])
		}
		return err
	}
	if tok != "" {
		http.SetCookie(w, &http.Cookie{
			Name: UnlockCookie, Value: tok,
			// Scoped to this one link: the browser never sends it elsewhere.
			Path:   "/api/v1/public/shares/" + r.PathValue("token"),
			MaxAge: int(UnlockSessionTTL.Seconds()), HttpOnly: true, Secure: h.cookieSecure, SameSite: http.SameSiteLaxMode,
		})
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) openShared(r *http.Request) (*Access, files.File, error) {
	a, err := h.access(r)
	if err != nil {
		return nil, files.File{}, err
	}
	if err := requireUnlocked(a); err != nil {
		return nil, files.File{}, err
	}
	f, err := h.svc.File(r.Context(), a)
	return a, f, err
}

func (h *Handler) Preview(w http.ResponseWriter, r *http.Request) error {
	_, f, err := h.openShared(r)
	if err != nil {
		return err
	}
	p, err := h.files.PreviewOf(f)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"preview": p})
	return nil
}

func (h *Handler) Inline(w http.ResponseWriter, r *http.Request) error {
	_, f, err := h.openShared(r)
	if err != nil {
		return err
	}
	return files.ServeInline(w, r, h.files, f)
}

func (h *Handler) Download(w http.ResponseWriter, r *http.Request) error {
	a, f, err := h.openShared(r)
	if err != nil {
		return err
	}
	if !a.AllowDownload() {
		return apperror.Forbidden("download_disabled", "The owner of this link has disabled downloads")
	}
	fh, err := h.files.OpenBlob(f)
	if err != nil {
		return err
	}
	defer fh.Close()
	if rg := r.Header.Get("Range"); rg == "" || rg == "bytes=0-" {
		h.svc.Downloaded(r.Context(), a)
	}
	hd := w.Header()
	hd.Set("Content-Type", f.MimeType)
	hd.Set("Cache-Control", "private, no-store, no-transform")
	hd.Set("ETag", `"`+f.SHA256+`"`)
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}); cd != "" {
		hd.Set("Content-Disposition", cd)
	} else {
		hd.Set("Content-Disposition", "attachment")
	}
	http.ServeContent(httpx.RollingResponseWriter(w, httpx.StreamIdleTimeout), r, "", f.UpdatedAt, fh)
	return nil
}
