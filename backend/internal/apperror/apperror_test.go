package apperror

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
)

func TestFromPassesThroughAppErrors(t *testing.T) {
	orig := Conflict("email_taken", "taken")
	wrapped := fmt.Errorf("context: %w", orig)
	got := From(wrapped)
	if got.Code != "email_taken" || got.Status != http.StatusConflict {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestFromHidesUnknownErrors(t *testing.T) {
	cause := errors.New("pq: password authentication failed")
	got := From(cause)
	if got.Status != http.StatusInternalServerError || got.Code != "internal_error" {
		t.Fatalf("unexpected: %+v", got)
	}
	if got.Message == cause.Error() {
		t.Fatal("internal message must not leak the underlying error")
	}
	if !errors.Is(got, cause) {
		t.Fatal("cause should be retained for logging")
	}
}

func TestWithCauseDoesNotMutateOriginal(t *testing.T) {
	base := NotFound("x", "y")
	derived := base.WithCause(errors.New("boom"))
	if base.Err != nil {
		t.Fatal("original mutated")
	}
	if derived.Err == nil {
		t.Fatal("cause not set")
	}
}
