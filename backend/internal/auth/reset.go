package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/apperror"
	"github.com/roger-05/personal-cloud/backend/internal/user"
)

const tempPasswordTTL = 15 * time.Minute

// 32 symbols, so a random byte maps onto them without bias. No l or o, which are easy to misread.
const tempAlphabet = "abcdefghijkmnpqrstuvwxyz23456789"

var errBadTempPassword = apperror.Unauthorized("invalid_temporary_password", "The temporary password is wrong or has expired")

func newTempPassword() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	var out strings.Builder
	for i, v := range b {
		if i > 0 && i%4 == 0 {
			out.WriteByte('-')
		}
		out.WriteByte(tempAlphabet[int(v)%len(tempAlphabet)])
	}
	return out.String(), nil
}

// RequestReset flags an account for the administrator. It succeeds for any address, so it does not reveal who has an account.
func (s *Service) RequestReset(ctx context.Context, email string) (userID string, created bool, err error) {
	email = normalizeEmail(email)
	if !validEmail(email) {
		return "", false, apperror.Validation(map[string]string{"email": "Enter a valid email address"})
	}
	userID, created, err = s.store.RequestReset(ctx, email, s.clock())
	if err != nil {
		return "", false, apperror.Internal(err)
	}
	return userID, created, nil
}

func (s *Service) ListResets(ctx context.Context) ([]PasswordReset, error) {
	list, err := s.store.ListResets(ctx)
	if err != nil {
		return nil, apperror.Internal(err)
	}
	return list, nil
}

func (s *Service) DismissReset(ctx context.Context, userID string) error {
	if err := s.store.ClearReset(ctx, userID); err != nil {
		return apperror.Internal(err)
	}
	return nil
}

// IssueTempPassword creates a temporary password for another user. The old password keeps working until it is used.
func (s *Service) IssueTempPassword(ctx context.Context, adminID, userID string) (user.User, string, time.Time, error) {
	fail := func(err error) (user.User, string, time.Time, error) { return user.User{}, "", time.Time{}, err }

	if adminID == userID {
		return fail(apperror.Forbidden("own_account", "Change your own password in Settings"))
	}
	u, err := s.GetUser(ctx, userID)
	if err != nil {
		return fail(err)
	}
	if !u.IsActive {
		return fail(apperror.Conflict("account_disabled", "Enable this account first"))
	}
	temp, err := newTempPassword()
	if err != nil {
		return fail(apperror.Internal(err))
	}
	hash, err := s.hasher.Hash(temp)
	if err != nil {
		return fail(apperror.Internal(err))
	}
	now := s.clock()
	expires := now.Add(tempPasswordTTL)
	if err := s.store.SetTempPassword(ctx, u.ID, hash, now, expires); err != nil {
		return fail(apperror.Internal(err))
	}
	return u, temp, expires, nil
}

// matchTempPassword returns the stored hash if password is the user's unexpired temporary password, else "".
func (s *Service) matchTempPassword(ctx context.Context, userID, password string) (string, error) {
	hash, err := s.store.GetTempPassword(ctx, userID, s.clock())
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if ok, err := s.hasher.Verify(password, hash); err != nil || !ok {
		return "", err
	}
	return hash, nil
}

// ResetPassword trades a temporary password for a new one and signs the user in.
func (s *Service) ResetPassword(ctx context.Context, email, temp, next string, meta ClientMeta) (SessionResult, error) {
	email = normalizeEmail(email)
	if msg := validatePassword(next); msg != "" {
		return SessionResult{}, apperror.Validation(map[string]string{"new_password": msg})
	}
	if next == temp {
		return SessionResult{}, apperror.Validation(map[string]string{"new_password": "Choose a password different from the temporary one"})
	}
	if len(temp) > maxPasswordBytes {
		return SessionResult{}, errBadTempPassword
	}
	now := s.clock()
	// A correct temporary password gets through a lockout: forgetting a password is how most lockouts happen.
	blocked := s.limiter.blocked(email, now)
	tooMany := apperror.TooManyRequests("too_many_attempts", "Too many failed attempts. Try again later.")
	u, err := s.store.GetUserByEmail(ctx, email)
	if errors.Is(err, ErrNotFound) {
		_, _ = s.hasher.Verify(temp, s.dummyHash)
		s.limiter.fail(email, now)
		if blocked {
			return SessionResult{}, tooMany
		}
		return SessionResult{}, errBadTempPassword
	}
	if err != nil {
		return SessionResult{}, apperror.Internal(err)
	}
	tempHash, err := s.matchTempPassword(ctx, u.ID, temp)
	if err != nil {
		return SessionResult{}, apperror.Internal(err)
	}
	if tempHash == "" || !u.IsActive {
		s.limiter.fail(email, now)
		if blocked {
			return SessionResult{}, tooMany
		}
		return SessionResult{}, errBadTempPassword
	}
	hash, err := s.hasher.Hash(next)
	if err != nil {
		return SessionResult{}, apperror.Internal(err)
	}
	err = s.store.CompleteReset(ctx, u.ID, tempHash, hash, now)
	if errors.Is(err, ErrNotFound) {
		return SessionResult{}, errBadTempPassword
	}
	if err != nil {
		return SessionResult{}, apperror.Internal(err)
	}
	s.limiter.reset(email)
	s.limiter.reset("pw:" + u.ID)
	return s.StartSession(ctx, u, meta)
}
