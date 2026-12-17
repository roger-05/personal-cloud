package grants

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

const (
	keyPrefix   = "pck_"
	keyBytes    = 32 // 256 bits from crypto/rand
	keyEncLen   = 43 // base64url of 32 bytes without padding
	minSecret   = 16
	sealContext = "personal-cloud/sharing-key/v1"
)

// GenerateKey returns a new sharing key. Keys are only ever produced here: no API accepts a key value from a caller.
func GenerateKey() (string, error) {
	b := make([]byte, keyBytes)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("grants: random key: %w", err)
	}
	return keyPrefix + base64.RawURLEncoding.EncodeToString(b), nil
}

// normalizeKey trims what a person pastes and rejects anything that cannot be a key, before any database work is done.
func normalizeKey(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, keyPrefix) || len(s) != len(keyPrefix)+keyEncLen {
		return "", false
	}
	if _, err := base64.RawURLEncoding.DecodeString(s[len(keyPrefix):]); err != nil {
		return "", false
	}
	return s, true
}

// hashKey is what the database indexes. Keys carry 256 bits of entropy, so a plain SHA-256 is enough; it only has to avoid storing the key in a searchable form.
func hashKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

// Sealer encrypts keys at rest (AES-256-GCM) so their owner can read them again, and so an administrator-generated key can reach its owner.
type Sealer struct{ aead cipher.AEAD }

// NewSealer derives the encryption key from a server secret.
func NewSealer(secret []byte) (*Sealer, error) {
	if len(secret) < minSecret {
		return nil, errors.New("grants: sharing-key secret must be at least 16 bytes")
	}
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(sealContext))
	blk, err := aes.NewCipher(m.Sum(nil))
	if err != nil {
		return nil, err
	}
	a, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	return &Sealer{aead: a}, nil
}

// Seal binds the ciphertext to its owner, so one user's stored key cannot be copied onto another user's row.
func (s *Sealer) Seal(userID, key string) ([]byte, error) {
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return s.aead.Seal(nonce, nonce, []byte(key), []byte(userID)), nil
}

func (s *Sealer) Open(userID string, blob []byte) (string, error) {
	n := s.aead.NonceSize()
	if len(blob) < n {
		return "", errors.New("grants: sealed key too short")
	}
	pt, err := s.aead.Open(nil, blob[:n], blob[n:], []byte(userID))
	if err != nil {
		return "", err
	}
	return string(pt), nil
}
