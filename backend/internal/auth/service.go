package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/user"
)

const (
	minPasswordRunes = 10
	maxPasswordRunes = 128
	maxPasswordBytes = 1024 // hard cap so hashing cost cannot be abused
	maxEmailLen      = 254
	maxNameRunes     = 100
	maxUserAgentLen  = 255

	// sessionTouchEvery bounds heartbeat writes: a busy session costs at most one UPDATE per interval.
	sessionTouchEvery = 30 * time.Second

	loginMaxFailures = 5
	loginWindow      = 15 * time.Minute
)

var (
	errInvalidCredentials = apperror.Unauthorized("invalid_credentials", "Invalid email or password")
	errUnauthenticated    = apperror.Unauthorized("unauthenticated", "Authentication required")
)

type Config struct {
	SessionTTL       time.Duration
	RegistrationOpen bool
}

type Service struct {
	store     Store
	hasher    *Hasher
	cfg       Config
	limiter   *loginLimiter
	dummyHash string
	clock     func() time.Time
}

func NewService(store Store, hasher *Hasher, cfg Config) (*Service, error) {
	if cfg.SessionTTL <= 0 {
		return nil, errors.New("auth: session TTL must be positive")
	}

	dummy, err := hasher.Hash("timing-equalisation-placeholder")
	if err != nil {
		return nil, fmt.Errorf("auth: create dummy hash: %w", err)
	}
	return &Service{
		store:     store,
		hasher:    hasher,
		cfg:       cfg,
		limiter:   newLoginLimiter(loginMaxFailures, loginWindow),
		dummyHash: dummy,
		clock:     time.Now,
	}, nil
}

type RegisterInput struct {
	Email       string
	DisplayName string
	Password    string
}

type LoginInput struct {
	Email    string
	Password string
}

// ClientMeta is recorded on the session for later display/auditing.
type ClientMeta struct {
	UserAgent string
	IP        string
}

// Session is returned to the HTTP layer so it can set the cookie.
type SessionResult struct {
	User      user.User
	Token     string // raw token; only ever sent to the client, never stored
	ExpiresAt time.Time
	TTL       time.Duration
}

func (s *Service) Register(ctx context.Context, in RegisterInput) (user.User, error) {
	return s.create(ctx, in, s.cfg.RegistrationOpen)
}

// CreateByAdmin adds a regular account regardless of the public registration setting.
func (s *Service) CreateByAdmin(ctx context.Context, in RegisterInput) (user.User, error) {
	return s.create(ctx, in, true)
}

func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	has, err := s.store.HasUsers(ctx)
	return !has, err
}

func (s *Service) create(ctx context.Context, in RegisterInput, open bool) (user.User, error) {
	email := normalizeEmail(in.Email)
	name := strings.TrimSpace(in.DisplayName)

	if problems := validateRegistration(email, name, in.Password); len(problems) > 0 {
		return user.User{}, apperror.Validation(problems)
	}

	hash, err := s.hasher.Hash(in.Password)
	if err != nil {
		return user.User{}, apperror.Internal(err)
	}

	u, err := s.store.CreateUser(ctx, NewUser{Email: email, DisplayName: name, PasswordHash: hash}, open)
	switch {
	case errors.Is(err, ErrEmailTaken):
		return user.User{}, apperror.Conflict("email_taken", "An account with this email already exists")
	case errors.Is(err, ErrRegistrationClosed):
		return user.User{}, apperror.Forbidden("registration_closed", "Registration is disabled on this server")
	case err != nil:
		return user.User{}, apperror.Internal(err)
	}
	return u, nil
}

func (s *Service) Login(ctx context.Context, in LoginInput, meta ClientMeta) (SessionResult, error) {
	email := normalizeEmail(in.Email)

	problems := map[string]string{}
	if email == "" {
		problems["email"] = "Email is required"
	}
	if in.Password == "" {
		problems["password"] = "Password is required"
	} else if len(in.Password) > maxPasswordBytes {
		problems["password"] = "Password is too long"
	}
	if len(problems) > 0 {
		return SessionResult{}, apperror.Validation(problems)
	}

	now := s.clock()
	if s.limiter.blocked(email, now) {
		if u, err := s.store.GetUserByEmail(ctx, email); err == nil && u.IsActive {
			if temp, err := s.matchTempPassword(ctx, u.ID, in.Password); err == nil && temp != "" {
				return SessionResult{}, apperror.Forbidden("password_change_required", "Choose a new password to continue")
			}
		}
		return SessionResult{}, apperror.TooManyRequests("too_many_attempts", "Too many failed login attempts. Try again later.")
	}

	u, err := s.store.GetUserByEmail(ctx, email)
	if errors.Is(err, ErrNotFound) {
		_, _ = s.hasher.Verify(in.Password, s.dummyHash)
		s.limiter.fail(email, now)
		return SessionResult{}, errInvalidCredentials
	}
	if err != nil {
		return SessionResult{}, apperror.Internal(err)
	}

	ok, err := s.hasher.Verify(in.Password, u.PasswordHash)
	if err != nil {
		return SessionResult{}, apperror.Internal(fmt.Errorf("verify password for user %s: %w", u.ID, err))
	}
	if !ok {
		temp, err := s.matchTempPassword(ctx, u.ID, in.Password)
		if err != nil {
			return SessionResult{}, apperror.Internal(err)
		}
		if temp != "" && u.IsActive {
			// No session: a temporary password is only good for choosing a new one.
			return SessionResult{}, apperror.Forbidden("password_change_required", "Choose a new password to continue")
		}
		s.limiter.fail(email, now)
		return SessionResult{}, errInvalidCredentials
	}
	if !u.IsActive {
		return SessionResult{}, apperror.Forbidden("account_disabled", "This account has been disabled")
	}

	s.limiter.reset(email)
	// Signing in with the real password means the reset is no longer wanted.
	if err := s.store.ClearReset(ctx, u.ID); err != nil {
		return SessionResult{}, apperror.Internal(err)
	}
	return s.StartSession(ctx, u, meta)
}

func (s *Service) StartSession(ctx context.Context, u user.User, meta ClientMeta) (SessionResult, error) {
	token, err := newToken()
	if err != nil {
		return SessionResult{}, apperror.Internal(err)
	}
	expires := s.clock().Add(s.cfg.SessionTTL)

	ua := meta.UserAgent
	if len(ua) > maxUserAgentLen {
		ua = ua[:maxUserAgentLen]
	}
	err = s.store.CreateSession(ctx, Session{
		UserID:    u.ID,
		TokenHash: HashToken(token),
		ExpiresAt: expires,
		UserAgent: strings.ToValidUTF8(ua, ""),
		IPAddress: meta.IP,
	})
	if err != nil {
		return SessionResult{}, apperror.Internal(err)
	}
	return SessionResult{User: u, Token: token, ExpiresAt: expires, TTL: s.cfg.SessionTTL}, nil
}

func (s *Service) Authenticate(ctx context.Context, token string) (user.User, error) {
	if token == "" {
		return user.User{}, errUnauthenticated
	}
	u, err := s.store.GetSessionUser(ctx, HashToken(token), s.clock())
	if errors.Is(err, ErrNotFound) {
		return user.User{}, errUnauthenticated
	}
	if err != nil {
		return user.User{}, apperror.Internal(err)
	}
	if !u.IsActive {
		return user.User{}, errUnauthenticated
	}
	// Every authenticated request is a heartbeat.
	_ = s.store.TouchSession(ctx, HashToken(token), s.clock(), sessionTouchEvery)
	return u, nil
}

func (s *Service) Logout(ctx context.Context, token string) error {
	if token == "" {
		return nil
	}
	if err := s.store.DeleteSession(ctx, HashToken(token)); err != nil {
		return apperror.Internal(err)
	}
	return nil
}

// GetUser returns one user, or a 404 if there is no such user.
func (s *Service) GetUser(ctx context.Context, id string) (user.User, error) {
	u, err := s.store.GetUserByID(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return user.User{}, apperror.NotFound("not_found", "User not found")
	}
	if err != nil {
		return user.User{}, apperror.Internal(err)
	}
	return u, nil
}

func (s *Service) ListUsers(ctx context.Context) ([]user.User, error) {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, apperror.Internal(err)
	}
	return users, nil
}

func (s *Service) PurgeExpiredSessions(ctx context.Context) (int64, error) {
	return s.store.DeleteExpiredSessions(ctx, s.clock())
}

func normalizeEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

func validateRegistration(email, name, password string) map[string]string {
	problems := map[string]string{}

	if !validEmail(email) {
		problems["email"] = "Enter a valid email address"
	}

	if msg := validateName(name); msg != "" {
		problems["display_name"] = msg
	}

	if msg := validatePassword(password); msg != "" {
		problems["password"] = msg
	}
	return problems
}

func validateName(name string) string {
	switch {
	case name == "":
		return "Name is required"
	case utf8.RuneCountInString(name) > maxNameRunes:
		return fmt.Sprintf("Name must be at most %d characters", maxNameRunes)
	case strings.IndexFunc(name, unicode.IsControl) >= 0:
		return "Name contains invalid characters"
	}
	return ""
}

// UpdateDisplayName changes the name shown to other users. The email address is the sign-in and cannot be changed here.
func (s *Service) UpdateDisplayName(ctx context.Context, userID, name string) (user.User, error) {
	name = strings.TrimSpace(name)
	if msg := validateName(name); msg != "" {
		return user.User{}, apperror.Validation(map[string]string{"display_name": msg})
	}
	u, err := s.store.UpdateDisplayName(ctx, userID, name)
	if errors.Is(err, ErrNotFound) {
		return user.User{}, errUnauthenticated
	}
	if err != nil {
		return user.User{}, apperror.Internal(err)
	}
	return u, nil
}

func validatePassword(password string) string {
	switch n := utf8.RuneCountInString(password); {
	case n < minPasswordRunes:
		return fmt.Sprintf("Password must be at least %d characters", minPasswordRunes)
	case n > maxPasswordRunes || len(password) > maxPasswordBytes:
		return fmt.Sprintf("Password must be at most %d characters", maxPasswordRunes)
	}
	return ""
}

func validEmail(email string) bool {
	if email == "" || len(email) > maxEmailLen || strings.ContainsAny(email, " <>,;\"") {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Address == email
}

// ChangePassword sets a new password after checking the current one. Every web session of the user is ended and a
// fresh one is returned for the browser that asked; desktop devices use their own tokens and are not touched.
// It returns the new session and how many other sessions were ended.
func (s *Service) ChangePassword(ctx context.Context, u user.User, current, next string, meta ClientMeta) (SessionResult, int64, error) {
	problems := map[string]string{}
	switch {
	case current == "":
		problems["current_password"] = "Enter your current password"
	case len(current) > maxPasswordBytes:
		problems["current_password"] = "Current password is incorrect"
	}
	if msg := validatePassword(next); msg != "" {
		problems["new_password"] = msg
	} else if next == current {
		problems["new_password"] = "Choose a password different from the current one"
	}
	if len(problems) > 0 {
		return SessionResult{}, 0, apperror.Validation(problems)
	}

	key, now := "pw:"+u.ID, s.clock()
	if s.limiter.blocked(key, now) {
		return SessionResult{}, 0, apperror.TooManyRequests("too_many_attempts", "Too many failed attempts. Try again later.")
	}
	stored, err := s.store.GetUserByEmail(ctx, u.Email)
	if errors.Is(err, ErrNotFound) {
		return SessionResult{}, 0, errUnauthenticated
	}
	if err != nil {
		return SessionResult{}, 0, apperror.Internal(err)
	}
	ok, err := s.hasher.Verify(current, stored.PasswordHash)
	if err != nil {
		return SessionResult{}, 0, apperror.Internal(fmt.Errorf("verify password for user %s: %w", u.ID, err))
	}
	if !ok {
		s.limiter.fail(key, now)
		return SessionResult{}, 0, apperror.Validation(map[string]string{"current_password": "Current password is incorrect"})
	}

	hash, err := s.hasher.Hash(next)
	if err != nil {
		return SessionResult{}, 0, apperror.Internal(err)
	}
	ended, err := s.store.ChangePassword(ctx, u.ID, hash)
	if errors.Is(err, ErrNotFound) {
		return SessionResult{}, 0, errUnauthenticated
	}
	if err != nil {
		return SessionResult{}, 0, apperror.Internal(err)
	}
	s.limiter.reset(key)

	res, err := s.StartSession(ctx, u, meta)
	if err != nil {
		return SessionResult{}, 0, err
	}
	return res, max(ended-1, 0), nil
}

type sessionAdmin interface {
	DeleteUserSessions(ctx context.Context, userID string) (int64, error)
	DeleteIdleSessions(ctx context.Context, idle time.Duration) (int64, error)
	SetUserActive(ctx context.Context, userID string, active bool) (user.User, error)
}

func (s *Service) RevokeUserSessions(ctx context.Context, userID string) (int64, error) {
	sa, ok := s.store.(sessionAdmin)
	if !ok {
		return 0, apperror.Internal(errors.New("store cannot revoke sessions"))
	}
	n, err := sa.DeleteUserSessions(ctx, userID)
	if err != nil {
		return 0, apperror.Internal(err)
	}
	return n, nil
}

func (s *Service) SetUserActive(ctx context.Context, userID string, active bool) (user.User, error) {
	sa, ok := s.store.(sessionAdmin)
	if !ok {
		return user.User{}, apperror.Internal(errors.New("store cannot change accounts"))
	}
	u, err := sa.SetUserActive(ctx, userID, active)
	switch {
	case errors.Is(err, ErrNotFound):
		return user.User{}, apperror.NotFound("not_found", "User not found")
	case errors.Is(err, ErrLastAdmin):
		return user.User{}, apperror.Conflict("last_admin", "This is the last active administrator and cannot be disabled")
	case err != nil:
		return user.User{}, apperror.Internal(err)
	}
	if !active {
		if _, err := sa.DeleteUserSessions(ctx, userID); err != nil {
			return u, apperror.Internal(err)
		}
	}
	return u, nil
}

// ExpireIdleSessions deletes sessions unused for idle (a no-op when idle <= 0).
func (s *Service) ExpireIdleSessions(ctx context.Context, idle time.Duration) (int64, error) {
	sa, ok := s.store.(sessionAdmin)
	if !ok || idle <= 0 {
		return 0, nil
	}
	return sa.DeleteIdleSessions(ctx, idle)
}

var (
	ErrInvalidHash         = errors.New("auth: invalid password hash encoding")
	ErrIncompatibleVersion = errors.New("auth: incompatible argon2 version")
)

const (
	saltLength = 16
	keyLength  = 32

	// Upper bounds applied when *decoding* a stored hash, so a corrupted or tampered row can never make verification allocate unbounded memory.
	maxDecodeMemoryKiB  = 1 << 20
	maxDecodeIterations = 20
)

// Argon2Params are the Argon2id cost parameters.
type Argon2Params struct {
	MemoryKiB   uint32
	Iterations  uint32
	Parallelism uint8
}

// Hasher hashes passwords with Argon2id and encodes them in the standard PHC string format: $argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>
type Hasher struct {
	params Argon2Params
}

func NewHasher(p Argon2Params) *Hasher { return &Hasher{params: p} }

func (h *Hasher) Hash(password string) (string, error) {
	salt := make([]byte, saltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, h.params.Iterations, h.params.MemoryKiB, h.params.Parallelism, keyLength)

	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		h.params.MemoryKiB, h.params.Iterations, h.params.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	), nil
}

// Verify checks password against an encoded hash in constant time.
func (h *Hasher) Verify(password, encoded string) (bool, error) {
	params, salt, key, err := decodeHash(encoded)
	if err != nil {
		return false, err
	}
	other := argon2.IDKey([]byte(password), salt, params.Iterations, params.MemoryKiB, params.Parallelism, uint32(len(key)))
	return subtle.ConstantTimeCompare(key, other) == 1, nil
}

func decodeHash(encoded string) (Argon2Params, []byte, []byte, error) {
	var p Argon2Params

	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return p, nil, nil, ErrInvalidHash
	}

	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return p, nil, nil, ErrInvalidHash
	}
	if version != argon2.Version {
		return p, nil, nil, ErrIncompatibleVersion
	}

	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.MemoryKiB, &p.Iterations, &p.Parallelism); err != nil {
		return p, nil, nil, ErrInvalidHash
	}
	if p.Parallelism < 1 || p.Iterations < 1 || p.Iterations > maxDecodeIterations ||
		p.MemoryKiB < 8*uint32(p.Parallelism) || p.MemoryKiB > maxDecodeMemoryKiB {
		return p, nil, nil, ErrInvalidHash
	}

	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return p, nil, nil, ErrInvalidHash
	}
	key, err := base64.RawStdEncoding.Strict().DecodeString(parts[5])
	if err != nil || len(key) < 16 {
		return p, nil, nil, ErrInvalidHash
	}
	return p, salt, key, nil
}

func newToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// HashToken is what gets stored in the database for a bearer token (session, share unlock or device token).
func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

type loginLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	entries map[string]*limitEntry
}

type limitEntry struct {
	failures int
	first    time.Time
}

const maxLimiterEntries = 10000

func newLoginLimiter(max int, window time.Duration) *loginLimiter {
	return &loginLimiter{max: max, window: window, entries: make(map[string]*limitEntry)}
}

func (l *loginLimiter) blocked(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	e, ok := l.entries[key]
	if !ok {
		return false
	}
	if now.Sub(e.first) >= l.window {
		delete(l.entries, key)
		return false
	}
	return e.failures >= l.max
}

func (l *loginLimiter) fail(key string, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.entries) >= maxLimiterEntries {
		for k, e := range l.entries {
			if now.Sub(e.first) >= l.window {
				delete(l.entries, k)
			}
		}
	}

	e, ok := l.entries[key]
	if !ok || now.Sub(e.first) >= l.window {
		if !ok && len(l.entries) >= maxLimiterEntries {
			return
		}
		l.entries[key] = &limitEntry{failures: 1, first: now}
		return
	}
	e.failures++
}

func (l *loginLimiter) reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.entries, key)
}
