package httpx

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/personal-cloud/personal-cloud/backend/internal/apperror"
)

const MaxBodyBytes = 1 << 20

// HandlerFunc is an http handler that returns an error.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

func Handler(log *slog.Logger, h HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			WriteError(w, r, log, err)
		}
	})
}

type errorBody struct {
	Error errorPayload `json:"error"`
}

type errorPayload struct {
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	Details   map[string]string `json:"details,omitempty"`
	RequestID string            `json:"request_id,omitempty"`
}

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// WriteError renders err as the standard JSON error envelope.
func WriteError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	ae := apperror.From(err)
	reqID := RequestIDFromContext(r.Context())

	attrs := []any{"status", ae.Status, "code", ae.Code, "method", r.Method, "path", SafePath(r.URL.Path), "request_id", reqID}
	if ae.Err != nil {
		attrs = append(attrs, "error", ae.Err)
	}
	if ae.Status >= 500 {
		log.Error("request failed", attrs...)
	} else {
		log.Debug("request rejected", attrs...)
	}

	WriteJSON(w, ae.Status, errorBody{Error: errorPayload{
		Code:      ae.Code,
		Message:   ae.Message,
		Details:   ae.Details,
		RequestID: reqID,
	}})
}

func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return apperror.New(http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return apperror.New(http.StatusRequestEntityTooLarge, "body_too_large", "Request body is too large")
		}
		return apperror.BadRequest("invalid_json", "Request body must be valid JSON with known fields only")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return apperror.BadRequest("invalid_json", "Request body must contain a single JSON value")
	}
	return nil
}

// Middleware wraps an http.Handler.
type Middleware func(http.Handler) http.Handler

// Chain applies middlewares so that the first one listed is the outermost.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

type ctxKey int

const requestIDKey ctxKey = iota

func RequestIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validRequestID(id) {
			id = newRequestID()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

func validRequestID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_'
		if !ok {
			return false
		}
	}
	return true
}

func newRequestID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(b)
}

const publicSharePrefix = "/api/v1/public/shares/"

// SafePath returns path in a form that is safe to write to logs: the share token in public link URLs is replaced, so logs never contain a...
func SafePath(path string) string {
	if strings.HasPrefix(path, publicSharePrefix) {
		rest := path[len(publicSharePrefix):]
		suffix := ""
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			suffix = rest[i:]
		}
		return publicSharePrefix + "[token]" + suffix
	}
	return path
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	n, err := s.ResponseWriter.Write(b)
	s.bytes += n
	return n, err
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// Hijack lets WebSocket upgrades through the access-log wrapper.
func (s *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(s.ResponseWriter).Hijack()
	if err == nil && s.status == 0 {
		s.status = http.StatusSwitchingProtocols
	}
	return conn, rw, err
}

func (s *statusRecorder) Flush() { _ = http.NewResponseController(s.ResponseWriter).Flush() }

// AccessLog logs one structured line per request.
func AccessLog(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rec := &statusRecorder{ResponseWriter: w}
			next.ServeHTTP(rec, r)

			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			level := slog.LevelInfo
			if strings.HasPrefix(r.URL.Path, "/api/v1/health") {
				level = slog.LevelDebug
			}
			log.Log(r.Context(), level, "http request",
				"method", r.Method,
				"path", SafePath(r.URL.Path),
				"status", status,
				"bytes", rec.bytes,
				"duration_ms", time.Since(start).Milliseconds(),
				"request_id", RequestIDFromContext(r.Context()),
				"remote_addr", ClientIP(r),
			)
		})
	}
}

func Recover(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				if rec == http.ErrAbortHandler {
					panic(rec)
				}
				log.Error("panic recovered",
					"panic", fmt.Sprint(rec),
					"stack", string(debug.Stack()),
					"request_id", RequestIDFromContext(r.Context()),
				)
				WriteError(w, r, log, apperror.Internal(fmt.Errorf("panic: %v", rec)))
			}()
			next.ServeHTTP(w, r)
		})
	}
}

func SecurityHeaders(next http.Handler) http.Handler { return securityHeaders(false)(next) }

// SecurityHeadersHSTS is SecurityHeaders plus Strict-Transport-Security.
func SecurityHeadersHSTS(hsts bool) Middleware { return securityHeaders(hsts) }

func securityHeaders(hsts bool) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cache-Control", "no-store")
			h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
			if hsts {
				h.Set("Strict-Transport-Security", "max-age=31536000")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// OriginCheck is a CSRF defence-in-depth layer (on top of SameSite=Lax cookies): state-changing requests that carry an Origin header must...
func OriginCheck(allowedOrigin string, log *slog.Logger, onBlocked ...func(r *http.Request)) Middleware {
	return OriginCheckAny([]string{allowedOrigin}, log, onBlocked...)
}

func OriginCheckAny(allowedOrigins []string, log *slog.Logger, onBlocked ...func(r *http.Request)) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				next.ServeHTTP(w, r)
				return
			}
			if origin := r.Header.Get("Origin"); origin != "" && !containsOrigin(allowedOrigins, origin) {
				for _, f := range onBlocked {
					f(r)
				}
				WriteError(w, r, log, apperror.Forbidden("origin_not_allowed", "Request origin is not allowed"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func containsOrigin(origins []string, origin string) bool {
	for _, allowed := range origins {
		if origin == allowed {
			return true
		}
	}
	return false
}

// ClientIPResolver finds the real client address of a request.
type ClientIPResolver struct{ trusted []*net.IPNet }

func NewClientIPResolver(trusted []*net.IPNet) *ClientIPResolver {
	return &ClientIPResolver{trusted: trusted}
}

func (c *ClientIPResolver) isTrusted(ip net.IP) bool {
	for _, n := range c.trusted {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func (c *ClientIPResolver) IP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(host)
	if peer == nil {
		return host
	}
	if c == nil || !c.isTrusted(peer) {
		return peer.String()
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				hops = append(hops, p)
			}
		}
	}
	var leftmost net.IP
	for i := len(hops) - 1; i >= 0; i-- {
		ip := net.ParseIP(hops[i])
		if ip == nil {
			return peer.String() // garbage in the chain: do not trust any of it
		}
		if !c.isTrusted(ip) {
			return ip.String()
		}
		leftmost = ip
	}
	if leftmost != nil {
		return leftmost.String()
	}
	return peer.String()
}

type ipKey struct{}

func (c *ClientIPResolver) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ipKey{}, c.IP(r))))
	})
}

// ClientIP returns the client address resolved by the middleware, falling back to the TCP peer when the middleware is not installed.
func ClientIP(r *http.Request) string {
	if v, ok := r.Context().Value(ipKey{}).(string); ok {
		return v
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// RateKey collapses an address into the unit that is rate limited: a single IPv4 address, or a whole /64 for IPv6 (one host commonly owns a...
func RateKey(ip string) string {
	p := net.ParseIP(ip)
	if p == nil {
		return ip
	}
	if v4 := p.To4(); v4 != nil {
		return v4.String()
	}
	return p.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

// RateLimiter is an in-memory token bucket per key.
type RateLimiter struct {
	mu      sync.Mutex
	rate    float64
	burst   float64
	buckets map[string]*bucket
	now     func() time.Time
	max     int
}

type bucket struct {
	tokens float64
	last   time.Time
}

// maxBuckets bounds memory: an attacker rotating source addresses must not be able to grow the table without limit.
const maxBuckets = 50_000

// NewRateLimiter allows perMin requests per minute per key with a burst of burst.
func NewRateLimiter(perMin, burst int) *RateLimiter {
	if perMin <= 0 {
		return nil
	}
	if burst < 1 {
		burst = 1
	}
	return &RateLimiter{rate: float64(perMin) / 60, burst: float64(burst), buckets: map[string]*bucket{}, now: time.Now, max: maxBuckets}
}

func (l *RateLimiter) Allow(key string) (bool, time.Duration) {
	if l == nil {
		return true, 0
	}
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.max {
			l.evict(now)
		}
		b = &bucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	b.tokens = math.Min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0
	}
	return false, time.Duration((1 - b.tokens) / l.rate * float64(time.Second))
}

func (l *RateLimiter) evict(now time.Time) {
	for k, b := range l.buckets {
		if math.Min(l.burst, b.tokens+now.Sub(b.last).Seconds()*l.rate) >= l.burst {
			delete(l.buckets, k)
		}
	}
	if len(l.buckets) < l.max {
		return
	}
	cutoff := now.Add(-time.Minute)
	for k, b := range l.buckets {
		if b.last.Before(cutoff) || len(l.buckets) > l.max*3/4 {
			delete(l.buckets, k)
		}
	}
}

// LimitClass picks the limiter for a request; nil means "do not limit".
type LimitClass func(r *http.Request) *RateLimiter

func RateLimit(log *slog.Logger, classify LimitClass, onLimited func(r *http.Request, ip string)) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lim := classify(r)
			if lim == nil {
				next.ServeHTTP(w, r)
				return
			}
			ip := ClientIP(r)
			if ok, wait := lim.Allow(RateKey(ip)); !ok {
				secs := int(math.Ceil(wait.Seconds()))
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				if onLimited != nil {
					onLimited(r, ip)
				}
				WriteError(w, r, log, apperror.TooManyRequests("rate_limited", "Too many requests; slow down and try again shortly"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// StreamIdleTimeout is how long a streaming transfer may make no progress before it is cut off.
const StreamIdleTimeout = 2 * time.Minute

// The server-wide ReadTimeout/WriteTimeout protect ordinary JSON endpoints but would abort any large upload or download.
func extend(rc *http.ResponseController, idle time.Duration, read, write bool) {
	deadline := time.Now().Add(idle)
	if read {
		if err := rc.SetReadDeadline(deadline); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return
		}
	}
	if write {
		_ = rc.SetWriteDeadline(deadline)
	}
}

func ExtendWriteDeadline(w http.ResponseWriter, d time.Duration) {
	extend(http.NewResponseController(w), d, false, true)
}

type rollingBody struct {
	io.ReadCloser
	rc   *http.ResponseController
	idle time.Duration
}

func (b *rollingBody) Read(p []byte) (int, error) {
	extend(b.rc, b.idle, true, true)
	return b.ReadCloser.Read(p)
}

// RollingReadBody wraps a request body so that every Read extends the connection's read (and write) deadline by idle.
func RollingReadBody(w http.ResponseWriter, body io.ReadCloser, idle time.Duration) io.ReadCloser {
	rb := &rollingBody{ReadCloser: body, rc: http.NewResponseController(w), idle: idle}
	extend(rb.rc, idle, true, true)
	return rb
}

type rollingWriter struct {
	http.ResponseWriter
	rc   *http.ResponseController
	idle time.Duration
}

func (w *rollingWriter) Write(p []byte) (int, error) {
	extend(w.rc, w.idle, false, true)
	return w.ResponseWriter.Write(p)
}

func (w *rollingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// RollingResponseWriter wraps w so that every Write extends the write deadline by idle.
func RollingResponseWriter(w http.ResponseWriter, idle time.Duration) http.ResponseWriter {
	rw := &rollingWriter{ResponseWriter: w, rc: http.NewResponseController(w), idle: idle}
	extend(rw.rc, idle, false, true)
	return rw
}
