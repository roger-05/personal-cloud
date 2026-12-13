package objstore

import (
	"bytes"
	"crypto/sha256"
	"hash"
)

func newHash() hash.Hash { return sha256.New() }

func equal(a, b []byte) bool { return bytes.Equal(a, b) }
