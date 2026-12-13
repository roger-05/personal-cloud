package sharing

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/activity"
	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
	"github.com/personal-cloud/personal-cloud/backend/internal/auth"
	"github.com/personal-cloud/personal-cloud/backend/internal/files"
)

// Config holds the policy knobs.
type Config struct {
	AppOrigin     string
	DefaultExpiry time.Duration // applied when a request omits expires_at; 0 = never
	MaxExpiry     time.Duration // 0 = no cap
	CookieSecure  bool
}

type Service struct {
	store  *Store
	files  *files.Service
	hasher *auth.Hasher
	cfg    Config
	log    *slog.Logger
	now    func() time.Time
}

func NewService(store *Store, filesSvc *files.Service, hasher *auth.Hasher, cfg Config, log *slog.Logger) *Service {
	return &Service{store: store, files: filesSvc, hasher: hasher, cfg: cfg, log: log, now: time.Now}
}

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)

// newToken returns 256 bits from the OS CSPRNG, URL-safe, 43 characters.
func newToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("share token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func hashToken(t string) []byte { h := sha256.Sum256([]byte(t)); return h[:] }

func mapError(err error) error {
	var ae *apperror.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &ae):
		return err
	case errors.Is(err, ErrNotFound):
		return apperror.NotFound("not_found", "Not found")
	case errors.Is(err, ErrRevoked):
		return apperror.Conflict("share_revoked", "This link has been revoked and can no longer be changed")
	}
	return apperror.Internal(err)
}

func status(x record, now time.Time) string {
	switch {
	case x.RevokedAt != nil:
		return StatusRevoked
	case !x.FileLive:
		return StatusFileTrash
	case x.ExpiresAt != nil && !x.ExpiresAt.After(now):
		return StatusExpired
	}
	return StatusActive
}

func (s *Service) view(x record) Share {
	v := x.Share
	v.URL = s.cfg.AppOrigin + "/s/" + x.Token
	v.Status = status(x, s.now())
	return v
}

type CreateInput struct {
	Password      *string
	AllowDownload *bool
	ExpiresAt     Optional[time.Time]
}

func (s *Service) checkPassword(p string) error {
	if len(p) < MinPasswordLen || len(p) > MaxPasswordLen {
		return apperror.Validation(map[string]string{"password": fmt.Sprintf("must be %d to %d characters", MinPasswordLen, MaxPasswordLen)})
	}
	return nil
}

func (s *Service) resolveExpiry(o Optional[time.Time]) (*time.Time, error) {
	now := s.now()
	if !o.Set {
		if s.cfg.DefaultExpiry == 0 {
			return nil, nil
		}
		t := now.Add(s.cfg.DefaultExpiry)
		return &t, nil
	}
	if o.Null {
		if s.cfg.MaxExpiry > 0 {
			return nil, apperror.Validation(map[string]string{"expires_at": "this server requires links to expire"})
		}
		return nil, nil
	}
	t := o.Value.UTC()
	if t.Before(now.Add(minLifetime)) {
		return nil, apperror.Validation(map[string]string{"expires_at": "must be at least a minute in the future"})
	}
	if s.cfg.MaxExpiry > 0 && t.After(now.Add(s.cfg.MaxExpiry+minLifetime)) {
		return nil, apperror.Validation(map[string]string{"expires_at": "is further away than this server allows (" + s.cfg.MaxExpiry.String() + ")"})
	}
	return &t, nil
}

func (s *Service) Create(ctx context.Context, owner, fileID string, in CreateInput) (Share, error) {
	if !files.IsID(fileID) {
		return Share{}, mapError(ErrNotFound)
	}
	exp, err := s.resolveExpiry(in.ExpiresAt)
	if err != nil {
		return Share{}, err
	}
	var hash *string
	if in.Password != nil && *in.Password != "" {
		if err := s.checkPassword(*in.Password); err != nil {
			return Share{}, err
		}
		h, err := s.hasher.Hash(*in.Password)
		if err != nil {
			return Share{}, apperror.Internal(err)
		}
		hash = &h
	}
	token, err := newToken()
	if err != nil {
		return Share{}, apperror.Internal(err)
	}
	allow := true
	if in.AllowDownload != nil {
		allow = *in.AllowDownload
	}
	x, err := s.store.create(ctx, newShare{OwnerID: owner, FileID: fileID, Token: token, PasswordHash: hash, AllowDownload: allow, ExpiresAt: exp})
	if err != nil {
		return Share{}, mapError(err)
	}
	return s.view(x), nil
}

func (s *Service) List(ctx context.Context, owner, fileID string) ([]Share, error) {
	if fileID != "" && !files.IsID(fileID) {
		return nil, mapError(ErrNotFound)
	}
	rs, err := s.store.list(ctx, owner, fileID)
	if err != nil {
		return nil, mapError(err)
	}
	out := make([]Share, 0, len(rs))
	for _, x := range rs {
		out = append(out, s.view(x))
	}
	return out, nil
}

func (s *Service) Get(ctx context.Context, owner, id string) (Share, error) {
	if !files.IsID(id) {
		return Share{}, mapError(ErrNotFound)
	}
	x, err := s.store.get(ctx, owner, id)
	if err != nil {
		return Share{}, mapError(err)
	}
	return s.view(x), nil
}

type UpdateInput struct {
	Password      Optional[string]
	AllowDownload *bool
	ExpiresAt     Optional[time.Time]
}

func (s *Service) Update(ctx context.Context, owner, id string, in UpdateInput) (Share, error) {
	if !files.IsID(id) {
		return Share{}, mapError(ErrNotFound)
	}
	if !in.Password.Set && in.AllowDownload == nil && !in.ExpiresAt.Set {
		return Share{}, apperror.BadRequest("empty_update", "Provide password, allow_download and/or expires_at")
	}
	u := shareUpdate{AllowDownload: in.AllowDownload}
	if in.Password.Set {
		u.Password.Set = true
		if in.Password.Null || in.Password.Value == "" {
			u.Password.Null = true
		} else {
			if err := s.checkPassword(in.Password.Value); err != nil {
				return Share{}, err
			}
			h, err := s.hasher.Hash(in.Password.Value)
			if err != nil {
				return Share{}, apperror.Internal(err)
			}
			u.Password.Value = &h
		}
	}
	if in.ExpiresAt.Set {
		if in.ExpiresAt.Null {
			if s.cfg.MaxExpiry > 0 {
				return Share{}, apperror.Validation(map[string]string{"expires_at": "this server requires links to expire"})
			}
			u.ExpiresAt = in.ExpiresAt
		} else {
			t, err := s.resolveExpiry(in.ExpiresAt)
			if err != nil {
				return Share{}, err
			}
			u.ExpiresAt = Optional[time.Time]{Set: true, Value: *t}
		}
	}
	x, err := s.store.update(ctx, owner, id, u)
	if err != nil {
		return Share{}, mapError(err)
	}
	return s.view(x), nil
}

func (s *Service) Revoke(ctx context.Context, owner, id string) error {
	if !files.IsID(id) {
		return mapError(ErrNotFound)
	}
	return mapError(s.store.revoke(ctx, owner, id))
}

// Access is a validated, usable link.
type Access struct {
	rec      record
	Unlocked bool
}

func (a *Access) RequiresPassword() bool { return a.rec.PasswordHash != nil }
func (a *Access) AllowDownload() bool    { return a.rec.AllowDownload }
func (a *Access) ExpiresAt() *time.Time  { return a.rec.ExpiresAt }

// Resolve validates the token and its state.
func (s *Service) Resolve(ctx context.Context, token, unlockCookie string) (*Access, error) {
	if !tokenRe.MatchString(token) {
		return nil, mapError(ErrNotFound)
	}
	x, err := s.store.byToken(ctx, token)
	if err != nil {
		return nil, mapError(err)
	}
	// Constant-time confirmation that the row really is the presented token.
	if subtle.ConstantTimeCompare([]byte(x.Token), []byte(token)) != 1 {
		return nil, mapError(ErrNotFound)
	}
	switch status(x, s.now()) {
	case StatusRevoked:
		return nil, apperror.New(http.StatusGone, "share_revoked", "This link has been revoked")
	case StatusExpired:
		return nil, apperror.New(http.StatusGone, "share_expired", "This link has expired")
	case StatusFileTrash:
		return nil, mapError(ErrNotFound)
	}
	a := &Access{rec: x, Unlocked: x.PasswordHash == nil}
	if !a.Unlocked && unlockCookie != "" {
		ok, err := s.store.sessionValid(ctx, x.ID, hashToken(unlockCookie), s.now())
		if err != nil {
			return nil, apperror.Internal(err)
		}
		a.Unlocked = ok
	}
	return a, nil
}

// Unlock checks a password and, if right, returns an unlock session value for the cookie.
func (s *Service) Unlock(ctx context.Context, a *Access, password string) (string, error) {
	if !a.RequiresPassword() {
		return "", nil
	}
	now := s.now()
	if lu := a.rec.LockedUntil; lu != nil && lu.After(now) {
		return "", tooManyAttempts(lu.Sub(now))
	}
	ok, err := s.hasher.Verify(password, *a.rec.PasswordHash)
	if err != nil {
		return "", apperror.Internal(err)
	}
	if !ok {
		locked, err := s.store.failPassword(ctx, a.rec, PasswordLockout, MaxPasswordAttempts)
		if err != nil {
			return "", apperror.Internal(err)
		}
		if locked {
			return "", tooManyAttempts(PasswordLockout)
		}
		return "", apperror.Forbidden("wrong_password", "That password is not correct")
	}
	_ = s.store.resetFailures(ctx, a.rec.ID)
	tok, err := newToken()
	if err != nil {
		return "", apperror.Internal(err)
	}
	if err := s.store.createSession(ctx, a.rec.ID, hashToken(tok), now.Add(UnlockSessionTTL)); err != nil {
		return "", apperror.Internal(err)
	}
	return tok, nil
}

func tooManyAttempts(d time.Duration) error {
	e := apperror.TooManyRequests("too_many_attempts", "Too many wrong passwords. Try again later.")
	e.Details = map[string]string{"retry_after": strconv.Itoa(int(d.Seconds()) + 1)}
	return e
}

// Opened records that someone viewed the link; Downloaded that they fetched it.
func (s *Service) Opened(ctx context.Context, a *Access) {
	if err := s.store.recordAccess(ctx, a.rec, activity.ShareOpened); err != nil {
		s.log.Warn("could not record share access", "share_id", a.rec.ID, "error", err)
	}
}

func (s *Service) Downloaded(ctx context.Context, a *Access) {
	if err := s.store.recordAccess(ctx, a.rec, activity.ShareDownloaded); err != nil {
		s.log.Warn("could not record share download", "share_id", a.rec.ID, "error", err)
	}
}

func (s *Service) File(ctx context.Context, a *Access) (files.File, error) {
	return s.files.GetLive(ctx, a.rec.FileID)
}

func (s *Service) Maintain(ctx context.Context) {
	if n, err := s.store.PurgeExpiredSessions(ctx, s.now()); err != nil {
		s.log.Error("share session cleanup failed", "error", err)
	} else if n > 0 {
		s.log.Debug("expired share sessions removed", "count", n)
	}
}
