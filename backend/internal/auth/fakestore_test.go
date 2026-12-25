package auth

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/roger-05/personal-cloud/backend/internal/user"
)

// fakeStore is an in-memory Store that mirrors the semantics the PostgreSQL
// store guarantees (first user is admin, unique emails, expiry filtering).
type fakeStore struct {
	mu       sync.Mutex
	seq      int
	users    map[string]user.User // by id
	sessions map[string]Session   // by hex(tokenHash)
	touched  map[string]time.Time // last heartbeat by hex(tokenHash)
}

func newFakeStore() *fakeStore {
	return &fakeStore{users: map[string]user.User{}, sessions: map[string]Session{}, touched: map[string]time.Time{}}
}

func (f *fakeStore) CreateUser(_ context.Context, nu NewUser, registrationOpen bool) (user.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	exists := len(f.users) > 0
	if exists && !registrationOpen {
		return user.User{}, ErrRegistrationClosed
	}
	for _, u := range f.users {
		if u.Email == nu.Email {
			return user.User{}, ErrEmailTaken
		}
	}
	f.seq++
	role := user.RoleUser
	if !exists {
		role = user.RoleAdmin
	}
	u := user.User{
		ID:           fmt.Sprintf("user-%d", f.seq),
		Email:        nu.Email,
		DisplayName:  nu.DisplayName,
		Role:         role,
		IsActive:     true,
		CreatedAt:    time.Now(),
		PasswordHash: nu.PasswordHash,
	}
	f.users[u.ID] = u
	return u, nil
}

func (f *fakeStore) GetUserByEmail(_ context.Context, email string) (user.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u.Email == email {
			return u, nil
		}
	}
	return user.User{}, ErrNotFound
}

func (f *fakeStore) GetUserByID(_ context.Context, id string) (user.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if u, ok := f.users[id]; ok {
		return u, nil
	}
	return user.User{}, ErrNotFound
}

func (f *fakeStore) ListUsers(context.Context) ([]user.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]user.User, 0, len(f.users))
	for _, u := range f.users {
		u.PasswordHash = ""
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (f *fakeStore) UpdateDisplayName(_ context.Context, userID, name string) (user.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[userID]
	if !ok {
		return user.User{}, ErrNotFound
	}
	u.DisplayName = name
	f.users[userID] = u
	u.PasswordHash = ""
	return u, nil
}

func (f *fakeStore) ChangePassword(_ context.Context, userID, passwordHash string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.users[userID]
	if !ok {
		return 0, ErrNotFound
	}
	u.PasswordHash = passwordHash
	f.users[userID] = u
	var n int64
	for k, s := range f.sessions {
		if s.UserID == userID {
			delete(f.sessions, k)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) CreateSession(_ context.Context, s Session) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[hex.EncodeToString(s.TokenHash)] = s
	return nil
}

func (f *fakeStore) GetSessionUser(_ context.Context, tokenHash []byte, now time.Time) (user.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[hex.EncodeToString(tokenHash)]
	if !ok || !s.ExpiresAt.After(now) {
		return user.User{}, ErrNotFound
	}
	u, ok := f.users[s.UserID]
	if !ok {
		return user.User{}, ErrNotFound
	}
	u.PasswordHash = ""
	return u, nil
}

func (f *fakeStore) TouchSession(_ context.Context, tokenHash []byte, now time.Time, every time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := hex.EncodeToString(tokenHash)
	if last, ok := f.touched[k]; ok && now.Sub(last) < every {
		return nil
	}
	f.touched[k] = now
	return nil
}

func (f *fakeStore) DeleteSession(_ context.Context, tokenHash []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, hex.EncodeToString(tokenHash))
	return nil
}

func (f *fakeStore) DeleteExpiredSessions(_ context.Context, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for k, s := range f.sessions {
		if !s.ExpiresAt.After(now) {
			delete(f.sessions, k)
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) setActive(id string, active bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u := f.users[id]
	u.IsActive = active
	f.users[id] = u
}

func (f *fakeStore) sessionCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

func (f *fakeStore) HasUsers(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.users) > 0, nil
}

// The reset flow is tested against PostgreSQL in the server package.
func (f *fakeStore) RequestReset(context.Context, string, time.Time) (string, bool, error) {
	return "", false, nil
}
func (f *fakeStore) ListResets(context.Context) ([]PasswordReset, error) { return nil, nil }
func (f *fakeStore) SetTempPassword(context.Context, string, string, time.Time, time.Time) error {
	return nil
}
func (f *fakeStore) GetTempPassword(context.Context, string, time.Time) (string, error) {
	return "", ErrNotFound
}
func (f *fakeStore) CompleteReset(context.Context, string, string, string, time.Time) error {
	return ErrNotFound
}
func (f *fakeStore) ClearReset(context.Context, string) error { return nil }
