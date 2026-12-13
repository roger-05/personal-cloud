package auth

import (
	"errors"
	"strings"
	"testing"
)

// Cheap parameters keep unit tests fast; production defaults are 64 MiB, t=3, p=2.
var testParams = Argon2Params{MemoryKiB: 64, Iterations: 1, Parallelism: 1}

func TestHashProducesArgon2idPHCString(t *testing.T) {
	h := NewHasher(Argon2Params{MemoryKiB: 64 * 1024, Iterations: 3, Parallelism: 2})
	enc, err := h.Hash("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(enc, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected encoding: %s", enc)
	}
	if strings.Contains(enc, "correct horse") {
		t.Fatal("hash must not contain the plaintext password")
	}
}

func TestVerify(t *testing.T) {
	h := NewHasher(testParams)
	enc, err := h.Hash("s3cret-passphrase")
	if err != nil {
		t.Fatal(err)
	}

	if ok, err := h.Verify("s3cret-passphrase", enc); err != nil || !ok {
		t.Fatalf("correct password rejected: ok=%v err=%v", ok, err)
	}
	for _, wrong := range []string{"", "s3cret-passphras", "S3cret-passphrase", "s3cret-passphrase "} {
		if ok, err := h.Verify(wrong, enc); err != nil || ok {
			t.Errorf("wrong password %q accepted: ok=%v err=%v", wrong, ok, err)
		}
	}
}

func TestHashUsesUniqueSalts(t *testing.T) {
	h := NewHasher(testParams)
	a, _ := h.Hash("same password")
	b, _ := h.Hash("same password")
	if a == b {
		t.Fatal("two hashes of the same password must differ (random salt)")
	}
}

func TestVerifyReadsParamsFromHash(t *testing.T) {
	enc, err := NewHasher(Argon2Params{MemoryKiB: 64, Iterations: 2, Parallelism: 1}).Hash("pw-for-params")
	if err != nil {
		t.Fatal(err)
	}
	// A hasher configured with different parameters must still verify old hashes.
	other := NewHasher(Argon2Params{MemoryKiB: 128, Iterations: 1, Parallelism: 1})
	if ok, err := other.Verify("pw-for-params", enc); err != nil || !ok {
		t.Fatalf("verification should use embedded params: ok=%v err=%v", ok, err)
	}
}

func TestVerifyRejectsMalformedHashes(t *testing.T) {
	h := NewHasher(testParams)
	good, _ := h.Hash("x")
	parts := strings.Split(good, "$")

	cases := map[string]string{
		"empty":            "",
		"plaintext":        "hunter2",
		"wrong algorithm":  strings.Replace(good, "argon2id", "argon2i", 1),
		"missing segment":  strings.Join(parts[:5], "$"),
		"bad params":       "$argon2id$v=19$m=abc,t=1,p=1$" + parts[4] + "$" + parts[5],
		"zero parallelism": "$argon2id$v=19$m=64,t=1,p=0$" + parts[4] + "$" + parts[5],
		"huge memory":      "$argon2id$v=19$m=4294967295,t=1,p=1$" + parts[4] + "$" + parts[5],
		"bad base64 salt":  "$argon2id$v=19$m=64,t=1,p=1$!!!$" + parts[5],
		"short key":        "$argon2id$v=19$m=64,t=1,p=1$" + parts[4] + "$AAAA",
	}
	for name, enc := range cases {
		t.Run(name, func(t *testing.T) {
			ok, err := h.Verify("x", enc)
			if ok || err == nil {
				t.Fatalf("expected rejection, got ok=%v err=%v", ok, err)
			}
		})
	}

	v18 := strings.Replace(good, "v=19", "v=18", 1)
	if _, err := h.Verify("x", v18); !errors.Is(err, ErrIncompatibleVersion) {
		t.Errorf("expected ErrIncompatibleVersion, got %v", err)
	}
}
