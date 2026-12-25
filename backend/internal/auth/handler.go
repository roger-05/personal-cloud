package auth

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/audit"
	"github.com/roger-05/personal-cloud/backend/internal/httpx"
	"github.com/roger-05/personal-cloud/backend/internal/ids"
	"github.com/roger-05/personal-cloud/backend/internal/user"
)

// CookieConfig controls the session cookie.
type CookieConfig struct {
	Name   string
	Secure bool
}

type Handler struct {
	svc    *Service
	cookie CookieConfig
	log    *slog.Logger
	audit  audit.Recorder
}

func (h *Handler) WithAudit(r audit.Recorder) *Handler { h.audit = r; return h }

func (h *Handler) rec(r *http.Request, e audit.Event) {
	if h.audit == nil {
		return
	}
	e.IP = httpx.ClientIP(r)
	h.audit.Record(r.Context(), e)
}

func errCode(err error) string {
	var ae *apperror.Error
	if errors.As(err, &ae) {
		return ae.Code
	}
	return "internal_error"
}

func NewHandler(svc *Service, cookie CookieConfig, log *slog.Logger) *Handler {
	return &Handler{svc: svc, cookie: cookie, log: log}
}

type registerRequest struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name"`
	Password    string `json:"password"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type userResponse struct {
	User user.User `json:"user"`
}

type usersResponse struct {
	Users []user.User `json:"users"`
}

func (h *Handler) Register(w http.ResponseWriter, r *http.Request) error {
	var req registerRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	u, err := h.svc.Register(r.Context(), RegisterInput{Email: req.Email, DisplayName: req.DisplayName, Password: req.Password})
	if err != nil {
		h.rec(r, audit.Event{Name: audit.AuthRegister, ActorLabel: req.Email, Detail: map[string]any{"reason": errCode(err)}})
		return err
	}
	h.rec(r, audit.Event{Name: audit.AuthRegister, Success: true, ActorID: u.ID, ActorLabel: u.Email})
	res, err := h.svc.StartSession(r.Context(), u, clientMeta(r))
	if err != nil {
		return err
	}
	h.setSessionCookie(w, res)
	httpx.WriteJSON(w, http.StatusCreated, userResponse{User: res.User})
	return nil
}

func (h *Handler) Login(w http.ResponseWriter, r *http.Request) error {
	var req loginRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	res, err := h.svc.Login(r.Context(), LoginInput{Email: req.Email, Password: req.Password}, clientMeta(r))
	if err != nil {
		// The typed address is recorded so a password-guessing run against one account is visible; the password never is.
		h.rec(r, audit.Event{Name: audit.AuthLogin, ActorLabel: req.Email, Detail: map[string]any{"reason": errCode(err)}})
		return err
	}
	h.rec(r, audit.Event{Name: audit.AuthLogin, Success: true, ActorID: res.User.ID, ActorLabel: res.User.Email})
	h.setSessionCookie(w, res)
	httpx.WriteJSON(w, http.StatusOK, userResponse{User: res.User})
	return nil
}

// Logout invalidates the current session (if any) and clears the cookie.
func (h *Handler) Logout(w http.ResponseWriter, r *http.Request) error {
	if c, err := r.Cookie(h.cookie.Name); err == nil {
		if u, aerr := h.svc.Authenticate(r.Context(), c.Value); aerr == nil {
			h.rec(r, audit.Event{Name: audit.AuthLogout, Success: true, ActorID: u.ID, ActorLabel: u.Email})
		}
		if err := h.svc.Logout(r.Context(), c.Value); err != nil {
			return err
		}
	}
	h.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Me returns the authenticated user.
func (h *Handler) Me(w http.ResponseWriter, r *http.Request) error {
	u, ok := UserFromContext(r.Context())
	if !ok {
		return errUnauthenticated
	}
	httpx.WriteJSON(w, http.StatusOK, userResponse{User: u})
	return nil
}

type updateProfileRequest struct {
	DisplayName string `json:"display_name"`
}

// UpdateMe changes the signed-in user's display name.
func (h *Handler) UpdateMe(w http.ResponseWriter, r *http.Request) error {
	u, ok := UserFromContext(r.Context())
	if !ok {
		return errUnauthenticated
	}
	var req updateProfileRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	updated, err := h.svc.UpdateDisplayName(r.Context(), u.ID, req.DisplayName)
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, userResponse{User: updated})
	return nil
}

type changePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ChangePassword lets a signed-in user replace their own password.
func (h *Handler) ChangePassword(w http.ResponseWriter, r *http.Request) error {
	u, ok := UserFromContext(r.Context())
	if !ok {
		return errUnauthenticated
	}
	var req changePasswordRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	res, others, err := h.svc.ChangePassword(r.Context(), u, req.CurrentPassword, req.NewPassword, clientMeta(r))
	if err != nil {
		h.rec(r, audit.Event{Name: audit.AuthPasswordChanged, ActorID: u.ID, ActorLabel: u.Email, Detail: map[string]any{"reason": errCode(err)}})
		return err
	}
	h.rec(r, audit.Event{Name: audit.AuthPasswordChanged, Success: true, ActorID: u.ID, ActorLabel: u.Email, Detail: map[string]any{"other_sessions_ended": others}})
	h.setSessionCookie(w, res)
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"user": res.User, "other_sessions_ended": others})
	return nil
}

func (h *Handler) RequestReset(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Email string `json:"email"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	id, created, err := h.svc.RequestReset(r.Context(), req.Email)
	if err != nil {
		return err
	}
	if created {
		h.rec(r, audit.Event{Name: audit.AuthResetRequested, Success: true, TargetUserID: id, ActorLabel: normalizeEmail(req.Email)})
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

func (h *Handler) ResetPassword(w http.ResponseWriter, r *http.Request) error {
	var req struct {
		Email             string `json:"email"`
		TemporaryPassword string `json:"temporary_password"`
		NewPassword       string `json:"new_password"`
	}
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	res, err := h.svc.ResetPassword(r.Context(), req.Email, req.TemporaryPassword, req.NewPassword, clientMeta(r))
	if err != nil {
		h.rec(r, audit.Event{Name: audit.AuthPasswordReset, ActorLabel: req.Email, Detail: map[string]any{"reason": errCode(err)}})
		return err
	}
	h.rec(r, audit.Event{Name: audit.AuthPasswordReset, Success: true, ActorID: res.User.ID, ActorLabel: res.User.Email})
	h.setSessionCookie(w, res)
	httpx.WriteJSON(w, http.StatusOK, userResponse{User: res.User})
	return nil
}

func (h *Handler) AdminListResets(w http.ResponseWriter, r *http.Request) error {
	list, err := h.svc.ListResets(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"requests": list})
	return nil
}

func (h *Handler) AdminTempPassword(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !ids.Valid(id) {
		return apperror.NotFound("not_found", "User not found")
	}
	admin, _ := UserFromContext(r.Context())
	u, temp, expires, err := h.svc.IssueTempPassword(r.Context(), admin.ID, id)
	if err != nil {
		return err
	}
	h.rec(r, audit.Event{Name: audit.AdminTempPassword, Success: true, ActorID: admin.ID, ActorLabel: admin.Email, TargetUserID: u.ID, Detail: map[string]any{"email": u.Email}})
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"temporary_password": temp, "expires_at": expires})
	return nil
}

func (h *Handler) AdminDismissReset(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if !ids.Valid(id) {
		return apperror.NotFound("not_found", "User not found")
	}
	admin, _ := UserFromContext(r.Context())
	if err := h.svc.DismissReset(r.Context(), id); err != nil {
		return err
	}
	h.rec(r, audit.Event{Name: audit.AdminResetDismissed, Success: true, ActorID: admin.ID, ActorLabel: admin.Email, TargetUserID: id})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (h *Handler) SetupStatus(w http.ResponseWriter, r *http.Request) error {
	needs, err := h.svc.NeedsSetup(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]bool{"needs_setup": needs, "registration_open": h.svc.cfg.RegistrationOpen})
	return nil
}

func (h *Handler) AdminCreateUser(w http.ResponseWriter, r *http.Request) error {
	var req registerRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	admin, _ := UserFromContext(r.Context())
	u, err := h.svc.CreateByAdmin(r.Context(), RegisterInput{Email: req.Email, DisplayName: req.DisplayName, Password: req.Password})
	if err != nil {
		return err
	}
	h.rec(r, audit.Event{Name: audit.AuthRegister, Success: true, ActorID: admin.ID, ActorLabel: admin.Email, Detail: map[string]any{"created_user": u.Email}})
	httpx.WriteJSON(w, http.StatusCreated, userResponse{User: u})
	return nil
}

// AdminListUsers lists all users.
func (h *Handler) AdminListUsers(w http.ResponseWriter, r *http.Request) error {
	users, err := h.svc.ListUsers(r.Context())
	if err != nil {
		return err
	}
	httpx.WriteJSON(w, http.StatusOK, usersResponse{Users: users})
	return nil
}

func (h *Handler) setSessionCookie(w http.ResponseWriter, res SessionResult) {
	maxAge := int(res.TTL.Seconds())
	http.SetCookie(w, &http.Cookie{
		Name:     h.cookie.Name,
		Value:    res.Token,
		Path:     "/",
		Expires:  res.ExpiresAt,
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   h.cookie.Secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func (h *Handler) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     h.cookie.Name,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   h.cookie.Secure,
		SameSite: http.SameSiteLaxMode,
	})
}

func clientMeta(r *http.Request) ClientMeta {
	return ClientMeta{UserAgent: r.UserAgent(), IP: httpx.ClientIP(r)}
}

type userCtxKey struct{}

func UserFromContext(ctx context.Context) (user.User, bool) {
	u, ok := ctx.Value(userCtxKey{}).(user.User)
	return u, ok
}

// UserID returns the signed-in user's id, or the 401 error every authenticated handler reports without one.
func UserID(r *http.Request) (string, error) {
	u, ok := UserFromContext(r.Context())
	if !ok {
		return "", apperror.Unauthorized("unauthenticated", "Authentication required")
	}
	return u.ID, nil
}

func ContextWithUser(ctx context.Context, u user.User) context.Context {
	return context.WithValue(ctx, userCtxKey{}, u)
}

// RequireAuth rejects requests without a valid session cookie with 401 and otherwise stores the authenticated user in the request context.
func RequireAuth(svc *Service, cookieName string, log *slog.Logger) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := r.Cookie(cookieName)
			if err != nil {
				httpx.WriteError(w, r, log, errUnauthenticated)
				return
			}
			u, err := svc.Authenticate(r.Context(), c.Value)
			if err != nil {
				httpx.WriteError(w, r, log, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userCtxKey{}, u)))
		})
	}
}

// RequireAdmin must be applied inside RequireAuth.
func RequireAdmin(log *slog.Logger) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, ok := UserFromContext(r.Context())
			if !ok {
				httpx.WriteError(w, r, log, errUnauthenticated)
				return
			}
			if !u.IsAdmin() {
				httpx.WriteError(w, r, log, apperror.Forbidden("forbidden", "Administrator access required"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
