package httpx

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func nets(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	var out []*net.IPNet
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func TestClientIPResolution(t *testing.T) {
	res := NewClientIPResolver(nets(t, "127.0.0.0/8", "10.0.0.0/8", "192.168.0.0/16"))
	cases := []struct {
		name, remote string
		xff          []string
		want         string
	}{
		{"direct client", "203.0.113.9:5555", nil, "203.0.113.9"},
		{"untrusted peer cannot spoof", "203.0.113.9:5555", []string{"1.2.3.4"}, "203.0.113.9"},
		{"trusted proxy, real client", "10.0.0.5:1", []string{"198.51.100.7"}, "198.51.100.7"},
		{"client-supplied left entry ignored", "10.0.0.5:1", []string{"6.6.6.6, 198.51.100.7"}, "198.51.100.7"},
		{"two trusted hops", "10.0.0.5:1", []string{"198.51.100.7, 10.0.0.9"}, "198.51.100.7"},
		{"multiple header lines", "10.0.0.5:1", []string{"6.6.6.6", "198.51.100.7"}, "198.51.100.7"},
		{"all internal: leftmost", "127.0.0.1:1", []string{"192.168.1.20"}, "192.168.1.20"},
		{"garbage in chain", "10.0.0.5:1", []string{"not-an-ip, 198.51.100.7, nope"}, "10.0.0.5"},
		{"trusted peer, no header", "10.0.0.5:1", nil, "10.0.0.5"},
		{"ipv6", "[2001:db8::1]:80", []string{"1.1.1.1"}, "2001:db8::1"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = c.remote
		for _, v := range c.xff {
			r.Header.Add("X-Forwarded-For", v)
		}
		if got := res.IP(r); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
	var nilRes *ClientIPResolver
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.5:1"
	r.Header.Set("X-Forwarded-For", "1.2.3.4")
	if got := nilRes.IP(r); got != "10.0.0.5" {
		t.Errorf("no trusted proxies configured: got %s", got)
	}
}

func TestRateKeyGroupsIPv6Prefix(t *testing.T) {
	if RateKey("2001:db8:1:2::1") != RateKey("2001:db8:1:2:ffff::9") {
		t.Error("addresses in one /64 must share a bucket")
	}
	if RateKey("2001:db8:1:2::1") == RateKey("2001:db8:1:3::1") {
		t.Error("different /64s must not share a bucket")
	}
	if RateKey("192.0.2.1") != "192.0.2.1" {
		t.Error("ipv4 key")
	}
}

func TestTokenBucket(t *testing.T) {
	l := NewRateLimiter(60, 3)
	now := time.Unix(1000, 0)
	l.now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("burst request %d refused", i)
		}
	}
	ok, wait := l.Allow("a")
	if ok || wait <= 0 || wait > time.Second {
		t.Fatalf("4th: ok=%v wait=%v", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatal("keys are independent")
	}
	now = now.Add(1100 * time.Millisecond)
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("token should have refilled")
	}
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("only one token refilled")
	}
	var nilLim *RateLimiter
	if ok, _ := nilLim.Allow("x"); !ok {
		t.Fatal("nil limiter must allow")
	}
	if NewRateLimiter(0, 5) != nil {
		t.Fatal("zero rate disables")
	}
}

func TestBucketTableIsBounded(t *testing.T) {
	l := NewRateLimiter(60, 2)
	l.max = 100
	now := time.Unix(0, 0)
	l.now = func() time.Time { now = now.Add(time.Millisecond); return now }
	for i := 0; i < 5000; i++ {
		l.Allow(string(rune('a'+i%26)) + time.Duration(i).String())
	}
	if len(l.buckets) > l.max {
		t.Fatalf("table grew to %d (max %d)", len(l.buckets), l.max)
	}
}

func TestRateLimitMiddleware(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	strict := NewRateLimiter(60, 2)
	var limited int
	mw := RateLimit(log, func(r *http.Request) *RateLimiter {
		if r.URL.Path == "/free" {
			return nil
		}
		return strict
	}, func(*http.Request, string) { limited++ })
	h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	do := func(path, addr string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	do("/x", "198.51.100.1:1")
	do("/x", "198.51.100.1:2")
	w := do("/x", "198.51.100.1:3")
	if w.Code != 429 || w.Header().Get("Retry-After") == "" || limited != 1 {
		t.Fatalf("third request: %d retry-after=%q limited=%d", w.Code, w.Header().Get("Retry-After"), limited)
	}
	if do("/x", "198.51.100.2:1").Code != 204 {
		t.Fatal("another client must be unaffected")
	}
	for i := 0; i < 10; i++ {
		if do("/free", "198.51.100.1:9").Code != 204 {
			t.Fatal("unclassified paths are never limited")
		}
	}
}
