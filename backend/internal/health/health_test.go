package health

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/personal-cloud/personal-cloud/backend/internal/httpx"
)

type fakePinger struct{ err error }

func (f fakePinger) Ping(context.Context) error { return f.err }

func serve(h httpx.HandlerFunc) *httptest.ResponseRecorder {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	rr := httptest.NewRecorder()
	httpx.Handler(log, h).ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	return rr
}

func TestLiveDoesNotNeedDatabase(t *testing.T) {
	rr := serve(New(fakePinger{err: errors.New("down")}, "1.2.3").Live)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"status":"ok"`) || !strings.Contains(rr.Body.String(), "1.2.3") {
		t.Fatalf("%d %s", rr.Code, rr.Body.String())
	}
}

func TestReady(t *testing.T) {
	rr := serve(New(fakePinger{}, "dev").Ready)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"database":"ok"`) {
		t.Fatalf("healthy: %d %s", rr.Code, rr.Body.String())
	}

	rr = serve(New(fakePinger{err: errors.New("dial tcp 10.0.0.9:5432: refused")}, "dev").Ready)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("unhealthy status = %d", rr.Code)
	}
	if strings.Contains(rr.Body.String(), "10.0.0.9") {
		t.Fatal("ready endpoint leaks connection details")
	}
}
