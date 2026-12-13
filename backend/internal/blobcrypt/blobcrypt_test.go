package blobcrypt

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func ring(t *testing.T, n int) (*Keyring, [][]byte) {
	t.Helper()
	var raws [][]byte
	for i := 0; i < n; i++ {
		b := make([]byte, 32)
		rand.Read(b)
		raws = append(raws, b)
	}
	k, err := NewKeyring(raws...)
	if err != nil {
		t.Fatal(err)
	}
	return k, raws
}

func rnd(n int) []byte { b := make([]byte, n); rand.Read(b); return b }

func TestRoundTripSizes(t *testing.T) {
	k, _ := ring(t, 1)
	for _, n := range []int{0, 1, 15, ChunkSize - 1, ChunkSize, ChunkSize + 1, 2 * ChunkSize, 3*ChunkSize + 77} {
		plain := rnd(n)
		ct, err := k.Encrypt(plain)
		if err != nil {
			t.Fatal(err)
		}
		if n >= 16 && bytes.Contains(ct, plain[:min(n, 32)]) {
			t.Fatalf("n=%d: plaintext visible in ciphertext", n)
		}
		got, err := k.Decrypt(ct)
		if err != nil || !bytes.Equal(got, plain) {
			t.Fatalf("n=%d: round trip failed: %v", n, err)
		}
		if sz, err := PlaintextSize(int64(len(ct))); err != nil || sz != int64(n) {
			t.Fatalf("n=%d: PlaintextSize=%d err=%v", n, sz, err)
		}
	}
}

func TestRandomAccessMatchesPlaintext(t *testing.T) {
	k, _ := ring(t, 1)
	plain := rnd(5*ChunkSize + 1234)
	ct, _ := k.Encrypt(plain)
	r, err := k.Open(bytes.NewReader(ct), int64(len(ct)), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ off, n int }{{0, 10}, {ChunkSize - 5, 10}, {3*ChunkSize + 1, 2 * ChunkSize}, {len(plain) - 7, 7}} {
		buf := make([]byte, c.n)
		n, err := r.ReadAt(buf, int64(c.off))
		if n != c.n || (err != nil && err != io.EOF) || !bytes.Equal(buf, plain[c.off:c.off+c.n]) {
			t.Fatalf("off=%d n=%d: got %d err=%v", c.off, c.n, n, err)
		}
	}
	if _, err := r.Seek(int64(ChunkSize+3), io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 100)
	io.ReadFull(r, b)
	if !bytes.Equal(b, plain[ChunkSize+3:ChunkSize+103]) {
		t.Fatal("seek+read mismatch")
	}
}

func TestTamperingIsDetected(t *testing.T) {
	k, _ := ring(t, 1)
	plain := rnd(3*ChunkSize + 10)
	ct, _ := k.Encrypt(plain)
	chunk := ChunkSize + tagSize

	flip := func(i int) []byte { c := bytes.Clone(ct); c[i] ^= 1; return c }
	cases := map[string][]byte{
		"header bit":            flip(6),
		"first chunk bit":       flip(headerSize + 5),
		"last chunk bit":        flip(len(ct) - 3),
		"truncated whole chunk": ct[:len(ct)-(len(ct)-headerSize)%chunk-0],
		"truncated tail":        ct[:len(ct)-1],
		"extra bytes":           append(bytes.Clone(ct), 0),
	}

	sw := bytes.Clone(ct)
	copy(sw[headerSize:], ct[headerSize+chunk:headerSize+2*chunk])
	copy(sw[headerSize+chunk:], ct[headerSize:headerSize+chunk])
	cases["chunks swapped"] = sw

	cases["final chunk removed"] = ct[:headerSize+3*chunk]

	for name, c := range cases {
		if _, err := k.Decrypt(c); err == nil {
			t.Errorf("%s: tampering not detected", name)
		}
	}
}

func TestWrongAndRotatedKeys(t *testing.T) {
	k1, raws := ring(t, 1)
	other, _ := ring(t, 1)
	ct, _ := k1.Encrypt([]byte("secret"))
	if _, err := other.Decrypt(ct); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("want ErrUnknownKey, got %v", err)
	}

	newRaw := rnd(32)
	rotated, err := NewKeyring(newRaw, raws[0])
	if err != nil {
		t.Fatal(err)
	}
	if got, err := rotated.Decrypt(ct); err != nil || string(got) != "secret" {
		t.Fatalf("rotated ring cannot read old object: %v", err)
	}
	if rotated.ActiveKeyID() == k1.ActiveKeyID() {
		t.Fatal("active key did not change")
	}
}

func TestNoncesAndDEKsDiffer(t *testing.T) {
	k, _ := ring(t, 1)
	a, _ := k.Encrypt([]byte("same"))
	b, _ := k.Encrypt([]byte("same"))
	if bytes.Equal(a, b) {
		t.Fatal("two encryptions of the same data are identical (DEK/nonce reuse)")
	}
}

func TestKeyFile(t *testing.T) {
	dir := t.TempDir()
	hex1, _ := GenerateKey()
	hex2, _ := GenerateKey()
	p := filepath.Join(dir, "k")
	os.WriteFile(p, []byte("# comment\n"+hex1+"\n\n"+hex2+"\n"), 0o600)
	kr, err := LoadKeyFile(p)
	if err != nil || len(kr.all) != 2 {
		t.Fatalf("load: %v", err)
	}
	os.Chmod(p, 0o644)
	if _, err := LoadKeyFile(p); err == nil {
		t.Fatal("world-readable key file accepted")
	}
	os.Chmod(p, 0o600)
	os.WriteFile(p, []byte("not-hex\n"), 0o600)
	if _, err := LoadKeyFile(p); err == nil {
		t.Fatal("malformed key accepted")
	}
	os.WriteFile(p, []byte("\n# only comments\n"), 0o600)
	if _, err := LoadKeyFile(p); err == nil {
		t.Fatal("empty key file accepted")
	}
}
