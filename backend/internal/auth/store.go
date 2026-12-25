package auth

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/roger-05/personal-cloud/backend/internal/user"
)

var (
	ErrNotFound           = errors.New("auth: not found")
	ErrEmailTaken         = errors.New("auth: email already registered")
	ErrRegistrationClosed = errors.New("auth: registration is closed")
)

type NewUser struct {
	Email        string
	DisplayName  string
	PasswordHash string
}

type PasswordReset struct {
	UserID      string     `json:"user_id"`
	Email       string     `json:"email"`
	DisplayName string     `json:"display_name"`
	RequestedAt time.Time  `json:"requested_at"`
	ExpiresAt   *time.Time `json:"expires_at"` // nil until a temporary password is issued
}

type Session struct {
	UserID    string
	TokenHash []byte
	ExpiresAt time.Time
	UserAgent string
	IPAddress string
}

// Store is the persistence port for the auth module.
type Store interface {
	// CreateUser inserts a user.
	CreateUser(ctx context.Context, nu NewUser, registrationOpen bool) (user.User, error)
	GetUserByEmail(ctx context.Context, email string) (user.User, error)
	GetUserByID(ctx context.Context, id string) (user.User, error)
	ListUsers(ctx context.Context) ([]user.User, error)
	HasUsers(ctx context.Context) (bool, error)

	UpdateDisplayName(ctx context.Context, userID, name string) (user.User, error)
	// ChangePassword replaces the password hash and deletes all of the user's sessions in one transaction.
	ChangePassword(ctx context.Context, userID, passwordHash string) (revoked int64, err error)

	// RequestReset records a request from an active account. created is false for unknown addresses and repeats.
	RequestReset(ctx context.Context, email string, now time.Time) (userID string, created bool, err error)
	ListResets(ctx context.Context) ([]PasswordReset, error)
	SetTempPassword(ctx context.Context, userID, hash string, now, expires time.Time) error
	GetTempPassword(ctx context.Context, userID string, now time.Time) (string, error)
	// CompleteReset uses up the temporary password, sets the new one and ends all sessions and desktop devices.
	CompleteReset(ctx context.Context, userID, tempHash, passwordHash string, now time.Time) error
	ClearReset(ctx context.Context, userID string) error

	CreateSession(ctx context.Context, s Session) error

	GetSessionUser(ctx context.Context, tokenHash []byte, now time.Time) (user.User, error)
	// TouchSession records that the session was just used (its heartbeat).
	TouchSession(ctx context.Context, tokenHash []byte, now time.Time, every time.Duration) error
	DeleteSession(ctx context.Context, tokenHash []byte) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error)
}

// firstUserLockKey serialises registrations so that "first user becomes admin" cannot be raced by two simultaneous sign-ups.
const firstUserLockKey int64 = 727275

const pgUniqueViolation = "23505"

type PostgresStore struct {
	pool    *pgxpool.Pool
	idleTTL time.Duration
}

// StoreOption tunes a PostgresStore.
type StoreOption func(*PostgresStore)

func WithIdleTTL(d time.Duration) StoreOption { return func(s *PostgresStore) { s.idleTTL = d } }

func NewPostgresStore(pool *pgxpool.Pool, opts ...StoreOption) *PostgresStore {
	s := &PostgresStore{pool: pool}
	for _, o := range opts {
		o(s)
	}
	return s
}

var _ Store = (*PostgresStore)(nil)

const userColumns = `id::text, email, display_name, role, is_active, created_at`

func scanUser(row pgx.Row) (user.User, error) {
	var u user.User
	var role string
	if err := row.Scan(&u.ID, &u.Email, &u.DisplayName, &role, &u.IsActive, &u.CreatedAt); err != nil {
		return user.User{}, err
	}
	u.Role = user.Role(role)
	return u, nil
}

func (s *PostgresStore) CreateUser(ctx context.Context, nu NewUser, registrationOpen bool) (user.User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return user.User{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", firstUserLockKey); err != nil {
		return user.User{}, fmt.Errorf("lock: %w", err)
	}

	var exists bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM users)").Scan(&exists); err != nil {
		return user.User{}, fmt.Errorf("check existing users: %w", err)
	}
	if exists && !registrationOpen {
		return user.User{}, ErrRegistrationClosed
	}

	role := user.RoleUser
	if !exists {
		role = user.RoleAdmin
	}

	row := tx.QueryRow(ctx,
		`INSERT INTO users (email, display_name, password_hash, role)
		 VALUES ($1, $2, $3, $4)
		 RETURNING `+userColumns,
		nu.Email, nu.DisplayName, nu.PasswordHash, string(role))

	u, err := scanUser(row)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == pgUniqueViolation {
			return user.User{}, ErrEmailTaken
		}
		return user.User{}, fmt.Errorf("insert user: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return user.User{}, fmt.Errorf("commit: %w", err)
	}
	return u, nil
}

func (s *PostgresStore) GetUserByEmail(ctx context.Context, email string) (user.User, error) {
	var u user.User
	var role string
	err := s.pool.QueryRow(ctx,
		`SELECT `+userColumns+`, password_hash FROM users WHERE email = $1`, email,
	).Scan(&u.ID, &u.Email, &u.DisplayName, &role, &u.IsActive, &u.CreatedAt, &u.PasswordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return user.User{}, ErrNotFound
	}
	if err != nil {
		return user.User{}, fmt.Errorf("get user by email: %w", err)
	}
	u.Role = user.Role(role)
	return u, nil
}

func (s *PostgresStore) GetUserByID(ctx context.Context, id string) (user.User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id = $1::uuid`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return user.User{}, ErrNotFound
	}
	if err != nil {
		return user.User{}, fmt.Errorf("get user by id: %w", err)
	}
	return u, nil
}

func (s *PostgresStore) ListUsers(ctx context.Context) ([]user.User, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+userColumns+` FROM users ORDER BY created_at, email`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()

	users := []user.User{}
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	return users, nil
}

func (s *PostgresStore) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO sessions (user_id, token_hash, expires_at, user_agent, ip_address)
		 VALUES ($1::uuid, $2, $3, $4, $5)`,
		sess.UserID, sess.TokenHash, sess.ExpiresAt, sess.UserAgent, sess.IPAddress)
	if err != nil {
		return fmt.Errorf("create session: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetSessionUser(ctx context.Context, tokenHash []byte, now time.Time) (user.User, error) {
	row := s.pool.QueryRow(ctx,
		`SELECT u.id::text, u.email, u.display_name, u.role, u.is_active, u.created_at
		 FROM sessions s
		 JOIN users u ON u.id = s.user_id
		 WHERE s.token_hash = $1 AND s.expires_at > $2
		   AND ($3::float8 <= 0 OR s.last_seen_at > $2::timestamptz - make_interval(secs => $3::float8))`,
		tokenHash, now, s.idleTTL.Seconds())

	u, err := scanUser(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return user.User{}, ErrNotFound
	}
	if err != nil {
		return user.User{}, fmt.Errorf("get session user: %w", err)
	}
	return u, nil
}

func (s *PostgresStore) TouchSession(ctx context.Context, tokenHash []byte, now time.Time, every time.Duration) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE sessions SET last_seen_at = $2::timestamptz
		 WHERE token_hash = $1 AND last_seen_at < $2::timestamptz - make_interval(secs => $3::float8)`,
		tokenHash, now, every.Seconds())
	if err != nil {
		return fmt.Errorf("touch session: %w", err)
	}
	return nil
}

func (s *PostgresStore) DeleteSession(ctx context.Context, tokenHash []byte) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE token_hash = $1`, tokenHash); err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

func (s *PostgresStore) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE expires_at <= $1`, now)
	if err != nil {
		return 0, fmt.Errorf("delete expired sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) UpdateDisplayName(ctx context.Context, userID, name string) (user.User, error) {
	u, err := scanUser(s.pool.QueryRow(ctx, `UPDATE users SET display_name = $2, updated_at = now() WHERE id = $1::uuid RETURNING `+userColumns, userID, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return user.User{}, ErrNotFound
	}
	if err != nil {
		return user.User{}, fmt.Errorf("update display name: %w", err)
	}
	return u, nil
}

func (s *PostgresStore) ChangePassword(ctx context.Context, userID, passwordHash string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1::uuid`, userID, passwordHash)
	if err != nil {
		return 0, fmt.Errorf("update password: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return 0, ErrNotFound
	}
	del, err := tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1::uuid`, userID)
	if err != nil {
		return 0, fmt.Errorf("delete sessions: %w", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE user_id = $1::uuid`, userID); err != nil {
		return 0, fmt.Errorf("clear password reset: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return del.RowsAffected(), nil
}

func (s *PostgresStore) DeleteUserSessions(ctx context.Context, userID string) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1::uuid`, userID)
	if err != nil {
		return 0, fmt.Errorf("delete user sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

func (s *PostgresStore) DeleteIdleSessions(ctx context.Context, idle time.Duration) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM sessions WHERE last_seen_at < now() - make_interval(secs => $1::float8)`, idle.Seconds())
	if err != nil {
		return 0, fmt.Errorf("delete idle sessions: %w", err)
	}
	return tag.RowsAffected(), nil
}

// ErrLastAdmin is returned when disabling the account would leave no active administrator.
var ErrLastAdmin = errors.New("auth: cannot disable the last active administrator")

func (s *PostgresStore) SetUserActive(ctx context.Context, userID string, active bool) (user.User, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return user.User{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('admin-count', 3))`); err != nil {
		return user.User{}, err
	}
	var role string
	if err := tx.QueryRow(ctx, `SELECT role FROM users WHERE id = $1::uuid FOR UPDATE`, userID).Scan(&role); errors.Is(err, pgx.ErrNoRows) {
		return user.User{}, ErrNotFound
	} else if err != nil {
		return user.User{}, err
	}
	if !active && role == "admin" {
		var others int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM users WHERE role = 'admin' AND is_active AND id <> $1::uuid`, userID).Scan(&others); err != nil {
			return user.User{}, err
		}
		if others == 0 {
			return user.User{}, ErrLastAdmin
		}
	}
	u, err := scanUser(tx.QueryRow(ctx, `UPDATE users SET is_active = $2, updated_at = now() WHERE id = $1::uuid RETURNING `+userColumns, userID, active))
	if err != nil {
		return user.User{}, err
	}
	return u, tx.Commit(ctx)
}

func (s *PostgresStore) HasUsers(ctx context.Context) (bool, error) {
	var has bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users)`).Scan(&has)
	return has, err
}

func (s *PostgresStore) RequestReset(ctx context.Context, email string, now time.Time) (string, bool, error) {
	var id string
	err := s.pool.QueryRow(ctx,
		`INSERT INTO password_resets (user_id, requested_at)
		 SELECT id, $2 FROM users WHERE email = $1 AND is_active
		 ON CONFLICT (user_id) DO UPDATE SET requested_at = $2, temp_hash = NULL, expires_at = NULL
		 WHERE password_resets.expires_at <= $2
		 RETURNING user_id::text`, email, now).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("request password reset: %w", err)
	}
	return id, true, nil
}

func (s *PostgresStore) ListResets(ctx context.Context) ([]PasswordReset, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT u.id::text, u.email, u.display_name, r.requested_at, r.expires_at
		 FROM password_resets r JOIN users u ON u.id = r.user_id
		 WHERE u.is_active ORDER BY r.requested_at DESC`)
	if err != nil {
		return nil, fmt.Errorf("list password resets: %w", err)
	}
	defer rows.Close()
	out := []PasswordReset{}
	for rows.Next() {
		var r PasswordReset
		if err := rows.Scan(&r.UserID, &r.Email, &r.DisplayName, &r.RequestedAt, &r.ExpiresAt); err != nil {
			return nil, fmt.Errorf("scan password reset: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *PostgresStore) SetTempPassword(ctx context.Context, userID, hash string, now, expires time.Time) error {
	_, err := s.pool.Exec(ctx,
		`INSERT INTO password_resets (user_id, requested_at, temp_hash, expires_at) VALUES ($1::uuid, $2, $3, $4)
		 ON CONFLICT (user_id) DO UPDATE SET temp_hash = $3, expires_at = $4`, userID, now, hash, expires)
	if err != nil {
		return fmt.Errorf("set temporary password: %w", err)
	}
	return nil
}

func (s *PostgresStore) GetTempPassword(ctx context.Context, userID string, now time.Time) (string, error) {
	var hash string
	err := s.pool.QueryRow(ctx,
		`SELECT temp_hash FROM password_resets WHERE user_id = $1::uuid AND expires_at > $2`, userID, now).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("get temporary password: %w", err)
	}
	return hash, nil
}

func (s *PostgresStore) CompleteReset(ctx context.Context, userID, tempHash, passwordHash string, now time.Time) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// The delete goes first so that two simultaneous attempts cannot both use one temporary password.
	tag, err := tx.Exec(ctx, `DELETE FROM password_resets WHERE user_id = $1::uuid AND temp_hash = $2 AND expires_at > $3`, userID, tempHash, now)
	if err != nil {
		return fmt.Errorf("use temporary password: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1::uuid`, []any{userID, passwordHash}},
		{`DELETE FROM sessions WHERE user_id = $1::uuid`, []any{userID}},
		{`UPDATE sync_devices SET revoked_at = now() WHERE owner_id = $1::uuid AND revoked_at IS NULL`, []any{userID}},
	} {
		if _, err := tx.Exec(ctx, q.sql, q.args...); err != nil {
			return fmt.Errorf("reset password: %w", err)
		}
	}
	return tx.Commit(ctx)
}

func (s *PostgresStore) ClearReset(ctx context.Context, userID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM password_resets WHERE user_id = $1::uuid`, userID); err != nil {
		return fmt.Errorf("clear password reset: %w", err)
	}
	return nil
}
