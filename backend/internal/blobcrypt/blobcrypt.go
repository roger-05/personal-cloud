// Package blobcrypt provides optional encryption at rest for stored objects.

package blobcrypt

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	ChunkSize = 64 << 10
	tagSize   = 16
	keySize   = 32

	KeyIDSize = 8

	magic         = "PCBE"
	formatVersion = 1
	wrapNonceSize = 12

	headerSize = 4 + 1 + KeyIDSize + wrapNonceSize + keySize + tagSize
)

var (
	// ErrCorrupt means authentication failed: the data was modified, truncated or is not an object this package wrote.
	ErrCorrupt = errors.New("blobcrypt: object is corrupt or was tampered with")
	// ErrUnknownKey means the object was encrypted with a key that is not in the key file.
	ErrUnknownKey = errors.New("blobcrypt: object was encrypted with a key that is not available")
)

// Keyring holds the active key and any older keys kept for decryption.
type Keyring struct {
	active key
	all    map[[KeyIDSize]byte]key
}

type key struct {
	id   [KeyIDSize]byte
	aead cipher.AEAD
}

func newKey(raw []byte) (key, error) {
	if len(raw) != keySize {
		return key{}, fmt.Errorf("blobcrypt: key must be %d bytes", keySize)
	}
	blk, err := aes.NewCipher(raw)
	if err != nil {
		return key{}, err
	}
	g, err := cipher.NewGCM(blk)
	if err != nil {
		return key{}, err
	}
	sum := sha256.Sum256(append([]byte("pc-key-id:"), raw...))
	k := key{aead: g}
	copy(k.id[:], sum[:KeyIDSize])
	return k, nil
}

func NewKeyring(keys ...[]byte) (*Keyring, error) {
	if len(keys) == 0 {
		return nil, errors.New("blobcrypt: at least one key is required")
	}
	kr := &Keyring{all: map[[KeyIDSize]byte]key{}}
	for i, raw := range keys {
		k, err := newKey(raw)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			kr.active = k
		}
		kr.all[k.id] = k
	}
	return kr, nil
}

func (k *Keyring) ActiveKeyID() string { return hex.EncodeToString(k.active.id[:]) }

func GenerateKey() (string, error) {
	b := make([]byte, keySize)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func ParseKeyFile(data []byte) (*Keyring, error) {
	var keys [][]byte
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		raw, err := hex.DecodeString(line)
		if err != nil || len(raw) != keySize {
			return nil, errors.New("blobcrypt: key file lines must be 64 hexadecimal characters (256-bit keys)")
		}
		keys = append(keys, raw)
	}
	if len(keys) == 0 {
		return nil, errors.New("blobcrypt: key file contains no key")
	}
	return NewKeyring(keys...)
}

// LoadKeyFile reads a key file.
func LoadKeyFile(path string) (*Keyring, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("blobcrypt: encryption key file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("blobcrypt: %s is not a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("blobcrypt: %s has permissions %v; it must be readable by its owner only (chmod 600)", path, st.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("blobcrypt: read key file: %w", err)
	}
	return ParseKeyFile(data)
}

func chunkNonce(index uint64) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[4:], index)
	return n
}

func chunkAAD(header []byte, final bool) []byte {
	aad := make([]byte, 0, len(header)+1)
	aad = append(aad, header...)
	if final {
		return append(aad, 1)
	}
	return append(aad, 0)
}

// Writer encrypts everything written to it into dst.
type Writer struct {
	dst    io.Writer
	dek    cipher.AEAD
	header []byte
	buf    []byte // holds up to ChunkSize bytes; the last chunk is only sealed at Close
	index  uint64
	closed bool
	err    error
}

func (k *Keyring) NewWriter(dst io.Writer) (*Writer, error) {
	dekRaw := make([]byte, keySize)
	if _, err := rand.Read(dekRaw); err != nil {
		return nil, err
	}
	blk, err := aes.NewCipher(dekRaw)
	if err != nil {
		return nil, err
	}
	dek, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, 0, headerSize)
	hdr = append(hdr, magic...)
	hdr = append(hdr, formatVersion)
	hdr = append(hdr, k.active.id[:]...)
	wrapNonce := make([]byte, wrapNonceSize)
	if _, err := rand.Read(wrapNonce); err != nil {
		return nil, err
	}
	hdr = append(hdr, wrapNonce...)
	// The wrapped DEK is authenticated together with everything before it.
	hdr = k.active.aead.Seal(hdr, wrapNonce, dekRaw, hdr[:5+KeyIDSize])
	if len(hdr) != headerSize {
		return nil, errors.New("blobcrypt: internal header size mismatch")
	}
	if _, err := dst.Write(hdr); err != nil {
		return nil, err
	}
	return &Writer{dst: dst, dek: dek, header: hdr, buf: make([]byte, 0, ChunkSize)}, nil
}

func (w *Writer) flushFull() error {
	ct := w.dek.Seal(nil, chunkNonce(w.index), w.buf, chunkAAD(w.header, false))
	if _, err := w.dst.Write(ct); err != nil {
		return err
	}
	w.index++
	w.buf = w.buf[:0]
	return nil
}

func (w *Writer) Write(p []byte) (int, error) {
	if w.closed {
		return 0, errors.New("blobcrypt: write after close")
	}
	if w.err != nil {
		return 0, w.err
	}
	total := len(p)
	for len(p) > 0 {
		// A full buffer is only sealed once more data arrives, so the final chunk (which may also be full-sized) can be marked as final.
		if len(w.buf) == ChunkSize {
			if err := w.flushFull(); err != nil {
				w.err = err
				return total - len(p), err
			}
		}
		n := copy(w.buf[len(w.buf):ChunkSize], p)
		w.buf = w.buf[:len(w.buf)+n]
		p = p[n:]
	}
	return total, nil
}

// Close seals the final chunk.
func (w *Writer) Close() error {
	if w.closed {
		return w.err
	}
	w.closed = true
	if w.err != nil {
		return w.err
	}
	ct := w.dek.Seal(nil, chunkNonce(w.index), w.buf, chunkAAD(w.header, true))
	if _, err := w.dst.Write(ct); err != nil {
		w.err = err
	}
	return w.err
}

func PlaintextSize(storedSize int64) (int64, error) {
	body := storedSize - headerSize
	if body < tagSize {
		return 0, ErrCorrupt
	}
	full := int64(ChunkSize + tagSize)
	n := (body + full - 1) / full
	last := body - (n-1)*full
	if last < tagSize {
		return 0, ErrCorrupt
	}
	return (n-1)*ChunkSize + (last - tagSize), nil
}

// Reader gives random access to the plaintext of an encrypted object.
type Reader struct {
	src    io.ReaderAt
	closer io.Closer
	dek    cipher.AEAD
	header []byte
	stored int64
	size   int64
	chunks int64

	mu       sync.Mutex
	cacheIdx int64
	cache    []byte
	pos      int64
}

func (k *Keyring) Open(src io.ReaderAt, storedSize int64, closer io.Closer) (*Reader, error) {
	size, err := PlaintextSize(storedSize)
	if err != nil {
		return nil, err
	}
	hdr := make([]byte, headerSize)
	if _, err := src.ReadAt(hdr, 0); err != nil {
		return nil, ErrCorrupt
	}
	if string(hdr[:4]) != magic || hdr[4] != formatVersion {
		return nil, ErrCorrupt
	}
	var id [KeyIDSize]byte
	copy(id[:], hdr[5:5+KeyIDSize])
	kek, ok := k.all[id]
	if !ok {
		return nil, ErrUnknownKey
	}
	wrapNonce := hdr[5+KeyIDSize : 5+KeyIDSize+wrapNonceSize]
	dekRaw, err := kek.aead.Open(nil, wrapNonce, hdr[5+KeyIDSize+wrapNonceSize:], hdr[:5+KeyIDSize])
	if err != nil {
		return nil, ErrCorrupt
	}
	blk, err := aes.NewCipher(dekRaw)
	if err != nil {
		return nil, err
	}
	dek, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	full := int64(ChunkSize + tagSize)
	return &Reader{
		src: src, closer: closer, dek: dek, header: hdr, stored: storedSize, size: size,
		chunks: (storedSize - headerSize + full - 1) / full, cacheIdx: -1,
	}, nil
}

func (r *Reader) Size() int64 { return r.size }

type info struct {
	size int64
}

func (i info) Name() string       { return "object" }
func (i info) Size() int64        { return i.size }
func (i info) Mode() fs.FileMode  { return 0o400 }
func (i info) ModTime() time.Time { return time.Time{} }
func (i info) IsDir() bool        { return false }
func (i info) Sys() any           { return nil }

func (r *Reader) Stat() (fs.FileInfo, error) { return info{size: r.size}, nil }

func (r *Reader) loadChunk(idx int64) ([]byte, error) {
	if idx == r.cacheIdx {
		return r.cache, nil
	}
	full := int64(ChunkSize + tagSize)
	off := headerSize + idx*full
	want := full
	final := idx == r.chunks-1
	if final {
		want = r.stored - off
	}
	ct := make([]byte, want)
	if _, err := r.src.ReadAt(ct, off); err != nil {
		return nil, ErrCorrupt
	}
	pt, err := r.dek.Open(nil, chunkNonce(uint64(idx)), ct, chunkAAD(r.header, final))
	if err != nil {
		return nil, ErrCorrupt
	}
	r.cacheIdx, r.cache = idx, pt
	return pt, nil
}

func (r *Reader) ReadAt(p []byte, off int64) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if off < 0 {
		return 0, errors.New("blobcrypt: negative offset")
	}
	n := 0
	for n < len(p) {
		pos := off + int64(n)
		if pos >= r.size {
			return n, io.EOF
		}
		pt, err := r.loadChunk(pos / ChunkSize)
		if err != nil {
			return n, err
		}
		n += copy(p[n:], pt[pos%ChunkSize:])
	}
	return n, nil
}

func (r *Reader) Read(p []byte) (int, error) {
	n, err := r.ReadAt(p, r.pos)
	r.pos += int64(n)
	if err == io.EOF && n > 0 {
		err = nil
	}
	return n, err
}

func (r *Reader) Seek(offset int64, whence int) (int64, error) {
	var abs int64
	switch whence {
	case io.SeekStart:
		abs = offset
	case io.SeekCurrent:
		abs = r.pos + offset
	case io.SeekEnd:
		abs = r.size + offset
	default:
		return 0, errors.New("blobcrypt: invalid whence")
	}
	if abs < 0 {
		return 0, errors.New("blobcrypt: negative position")
	}
	r.pos = abs
	return abs, nil
}

func (r *Reader) Close() error {
	if r.closer != nil {
		return r.closer.Close()
	}
	return nil
}

func (k *Keyring) Encrypt(plain []byte) ([]byte, error) {
	var buf bytes.Buffer
	w, err := k.NewWriter(&buf)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(plain); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (k *Keyring) Decrypt(stored []byte) ([]byte, error) {
	r, err := k.Open(bytes.NewReader(stored), int64(len(stored)), nil)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}
