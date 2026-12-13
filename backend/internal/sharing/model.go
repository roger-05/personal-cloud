// Package sharing implements public share links for files: unguessable tokens, optional password, expiry, a no-download mode, revocation and...

package sharing

import (
	"errors"
	"time"
)

// Share is a link as shown to its owner.
type Share struct {
	ID             string     `json:"id"`
	FileID         string     `json:"file_id"`
	FileName       string     `json:"file_name"`
	FileSize       int64      `json:"file_size_bytes"`
	MimeType       string     `json:"mime_type"`
	URL            string     `json:"url"`
	HasPassword    bool       `json:"has_password"`
	AllowDownload  bool       `json:"allow_download"`
	ExpiresAt      *time.Time `json:"expires_at"`
	RevokedAt      *time.Time `json:"revoked_at"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	AccessCount    int64      `json:"access_count"`
	DownloadCount  int64      `json:"download_count"`
	LastAccessedAt *time.Time `json:"last_accessed_at"`
	Status         string     `json:"status"`
}

const (
	StatusActive    = "active"
	StatusExpired   = "expired"
	StatusRevoked   = "revoked"
	StatusFileTrash = "file_in_trash"
)

// record is the stored row, including fields that never leave the server.
type record struct {
	Share
	OwnerID        string
	Token          string
	PasswordHash   *string
	FailedAttempts int
	LockedUntil    *time.Time
	FileLive       bool
}

// Optional is a JSON field that distinguishes "omitted" from "null".
type Optional[T any] struct {
	Set   bool
	Null  bool
	Value T
}

var (
	ErrNotFound = errors.New("sharing: not found")
	ErrRevoked  = errors.New("sharing: link was revoked")
)

const (
	MaxPasswordAttempts = 5
	PasswordLockout     = 15 * time.Minute
	UnlockSessionTTL    = 2 * time.Hour
	MinPasswordLen      = 6
	MaxPasswordLen      = 128
	minLifetime         = time.Minute
)
