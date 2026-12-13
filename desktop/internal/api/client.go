// Package api is the desktop client's view of the server's /api/v1/sync API.
package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// Entry is one file or folder as the server reports it.
type Entry struct {
	Kind       string     `json:"kind"`
	ID         string     `json:"id"`
	ParentID   *string    `json:"parent_id"`
	Name       string     `json:"name"`
	Revision   int64      `json:"revision"`
	Version    int        `json:"version"`
	Size       int64      `json:"size_bytes"`
	SHA256     string     `json:"sha256"`
	ModifiedAt *time.Time `json:"modified_at"`
	Deleted    bool       `json:"deleted"`
}

type ChangePage struct {
	Entries []Entry `json:"entries"`
	Cursor  int64   `json:"cursor"`
	HasMore bool    `json:"has_more"`
}

type TreePage struct {
	Entries   []Entry `json:"entries"`
	NextAfter string  `json:"next_after"`
	Cursor    int64   `json:"cursor"`
}

type Info struct {
	Protocol int `json:"protocol"`
	User     struct {
		ID          string `json:"id"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	} `json:"user"`
	Device struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"device"`
	Cursor int64 `json:"cursor"`
	Usage  struct {
		Used  int64 `json:"used_bytes"`
		Limit int64 `json:"limit_bytes"`
	} `json:"usage"`
}

// Error is an answer from the server that says no.
type Error struct {
	Status  int
	Code    string
	Message string
	Details map[string]string
}

func (e *Error) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("server: %s (%s, HTTP %d)", e.Message, e.Code, e.Status)
	}
	return fmt.Sprintf("server: HTTP %d", e.Status)
}

func IsCode(err error, code string) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}

func IsStatus(err error, status int) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == status
}

// IsTransient reports failures that say nothing about the item being synced and everything about reachability: the network is down, the...
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	var ae *Error
	if errors.As(err, &ae) {
		switch ae.Status {
		case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	var ue *url.Error
	return errors.As(err, &ne) || errors.As(err, &ue) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errIdle)
}

var errIdle = errors.New("transfer stalled: no data for too long")

// NewHTTPClient builds the transport the client uses, and the TLS settings for the WebSocket dialer.
func NewHTTPClient(caCert string) (*http.Client, *tls.Config, error) {
	base := &tls.Config{MinVersion: tls.VersionTLS12}
	if caCert != "" {
		pem, err := os.ReadFile(caCert)
		if err != nil {
			return nil, nil, fmt.Errorf("read CA certificate: %w", err)
		}
		pool, err := x509.SystemCertPool()
		if err != nil || pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, nil, fmt.Errorf("%s contains no PEM certificate", caCert)
		}
		base.RootCAs = pool
	}
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       base.Clone(),
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 2 * time.Minute,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       90 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	ws := base.Clone()
	ws.NextProtos = []string{"http/1.1"}
	// No client-wide Timeout: it would cut off large transfers.
	return &http.Client{Transport: tr}, ws, nil
}

// Client talks to one server as one device.
type Client struct {
	base  string
	token string
	hc    *http.Client
	tls   *tls.Config

	IdleTimeout time.Duration
}

func New(serverURL, token string, hc *http.Client, tcfg *tls.Config) *Client {
	return &Client{base: strings.TrimRight(serverURL, "/"), token: token, hc: hc, tls: tcfg, IdleTimeout: 60 * time.Second}
}

// ValidateServerURL checks a user-supplied address.
func ValidateServerURL(raw string, allowInsecure bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", fmt.Errorf("%q is not a valid server address (expected https://host[:port])", raw)
	}
	if u.Scheme == "http" && !allowInsecure && !isLoopback(u.Hostname()) {
		return "", fmt.Errorf("refusing plain HTTP to %s: your password and device token would be sent unencrypted. Use https://, or pass --allow-insecure if you really trust this network", u.Hostname())
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawQuery, u.Fragment = "", ""
	return u.String(), nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

type idleGuard struct {
	timer *time.Timer
	idle  time.Duration
}

func (g *idleGuard) touch() { g.timer.Reset(g.idle) }

// withIdle returns a context that is cancelled if touch is not called for idle.
func withIdle(parent context.Context, idle time.Duration) (context.Context, *idleGuard, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	g := &idleGuard{idle: idle}
	g.timer = time.AfterFunc(idle, func() { cancel(errIdle) })
	return ctx, g, func() { g.timer.Stop(); cancel(nil) }
}

type touchReader struct {
	r        io.Reader
	g        *idleGuard
	ctx      context.Context
	progress func(n int)
}

func (t *touchReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		t.g.touch()
		if t.progress != nil {
			t.progress(n)
		}
	}
	if err != nil && err != io.EOF && t.ctx != nil {
		err = unwrapCause(t.ctx, err)
	}
	return n, err
}

type cancelCloser struct {
	io.ReadCloser
	done func()
}

func (c cancelCloser) Close() error { err := c.ReadCloser.Close(); c.done(); return err }

func (c *Client) newRequest(ctx context.Context, method, path string, hdr map[string]string, body io.Reader, size int64) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1/sync"+path, body)
	if err != nil {
		return nil, err
	}
	if size >= 0 && body != nil {
		req.ContentLength = size
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "pcsync")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	return req, nil
}

func readError(resp *http.Response) error {
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	e := &Error{Status: resp.StatusCode}
	var env struct {
		Error struct {
			Code    string            `json:"code"`
			Message string            `json:"message"`
			Details map[string]string `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &env) == nil {
		e.Code, e.Message, e.Details = env.Error.Code, env.Error.Message, env.Error.Details
	}
	if e.Message == "" {
		e.Message = http.StatusText(resp.StatusCode)
	}
	return e
}

func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	var size int64 = -1
	hdr := map[string]string{}
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body, size = strings.NewReader(string(b)), int64(len(b))
		hdr["Content-Type"] = "application/json"
	}
	ctx, _, done := withIdle(ctx, c.IdleTimeout)
	defer done()
	req, err := c.newRequest(ctx, method, path, hdr, body, size)
	if err != nil {
		return err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return unwrapCause(ctx, err)
	}
	if resp.StatusCode >= 400 {
		return readError(resp)
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return unwrapCause(ctx, fmt.Errorf("decode response: %w", err))
	}
	return nil
}

func unwrapCause(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil && errors.Is(cause, errIdle) {
		return errIdle
	}
	return err
}

func (c *Client) Info(ctx context.Context) (Info, error) {
	var i Info
	return i, c.call(ctx, "GET", "/info", nil, &i)
}

func (c *Client) Changes(ctx context.Context, cursor int64, limit int) (ChangePage, error) {
	var p ChangePage
	return p, c.call(ctx, "GET", fmt.Sprintf("/changes?cursor=%d&limit=%d", cursor, limit), nil, &p)
}

func (c *Client) Tree(ctx context.Context, after string, limit int) (TreePage, error) {
	var p TreePage
	return p, c.call(ctx, "GET", fmt.Sprintf("/tree?limit=%d&after=%s", limit, url.QueryEscape(after)), nil, &p)
}

// GetEntry returns the current state of one item.
func (c *Client) GetEntry(ctx context.Context, id string) (Entry, error) {
	var env struct {
		Entry Entry `json:"entry"`
	}
	err := c.call(ctx, "GET", "/entries/"+url.PathEscape(id), nil, &env)
	return env.Entry, err
}

type envelope struct {
	Entry     Entry `json:"entry"`
	Unchanged bool  `json:"unchanged"`
}

func (c *Client) CreateFolder(ctx context.Context, parentID, name string) (Entry, error) {
	var env envelope
	var parent *string
	if parentID != "" {
		parent = &parentID
	}
	err := c.call(ctx, "POST", "/folders", map[string]any{"name": name, "parent_id": parent}, &env)
	return env.Entry, err
}

func (c *Client) upload(ctx context.Context, method, path, sha string, body io.Reader, size int64, progress func(int)) (envelope, error) {
	var env envelope
	ctx, g, done := withIdle(ctx, c.IdleTimeout)
	defer done()
	req, err := c.newRequest(ctx, method, path, map[string]string{
		"X-Content-SHA256": sha, "Content-Type": "application/octet-stream",
	}, &touchReader{r: body, g: g, progress: progress}, size)
	if err != nil {
		return env, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return env, unwrapCause(ctx, err)
	}
	if resp.StatusCode >= 400 {
		return env, readError(resp)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return env, unwrapCause(ctx, fmt.Errorf("decode response: %w", err))
	}
	return env, nil
}

// CreateFile uploads a new file.
func (c *Client) CreateFile(ctx context.Context, parentID, name, sha string, body io.Reader, size int64, progress func(int)) (Entry, error) {
	q := "?name=" + url.QueryEscape(name)
	if parentID != "" {
		q += "&parent_id=" + url.QueryEscape(parentID)
	}
	env, err := c.upload(ctx, "POST", "/files"+q, sha, body, size, progress)
	return env.Entry, err
}

// PutContent uploads a new version, which the server accepts only if the file is still at baseVersion.
func (c *Client) PutContent(ctx context.Context, id string, baseVersion int, sha string, body io.Reader, size int64, progress func(int)) (e Entry, unchanged bool, err error) {
	env, err := c.upload(ctx, "PUT", fmt.Sprintf("/files/%s/content?base_version=%d", url.PathEscape(id), baseVersion), sha, body, size, progress)
	return env.Entry, env.Unchanged, err
}

// Move renames and/or moves an item if it is still at baseRevision.
func (c *Client) Move(ctx context.Context, id string, name *string, setParent bool, parentID string, baseRevision int64) (Entry, error) {
	req := map[string]any{"base_revision": baseRevision}
	if name != nil {
		req["name"] = *name
	}
	if setParent {
		if parentID == "" {
			req["parent_id"] = nil
		} else {
			req["parent_id"] = parentID
		}
	}
	var env envelope
	err := c.call(ctx, "PATCH", "/items/"+url.PathEscape(id), req, &env)
	return env.Entry, err
}

func (c *Client) DeleteFile(ctx context.Context, id string, baseVersion int) error {
	return c.call(ctx, "DELETE", fmt.Sprintf("/files/%s?base_version=%d", url.PathEscape(id), baseVersion), nil, nil)
}

func (c *Client) DeleteFolder(ctx context.Context, id string) error {
	return c.call(ctx, "DELETE", "/folders/"+url.PathEscape(id), nil, nil)
}

func (c *Client) Logout(ctx context.Context) error { return c.call(ctx, "DELETE", "/device", nil, nil) }

// Download opens a file's content.
func (c *Client) Download(ctx context.Context, id string, offset int64, ifRangeSHA string) (body io.ReadCloser, resumed bool, size int64, err error) {
	ctx, g, done := withIdle(ctx, c.IdleTimeout)
	hdr := map[string]string{}
	if offset > 0 {
		hdr["Range"] = fmt.Sprintf("bytes=%d-", offset)
		hdr["If-Range"] = `"` + ifRangeSHA + `"`
	}
	req, err := c.newRequest(ctx, "GET", "/files/"+url.PathEscape(id)+"/content", hdr, nil, -1)
	if err != nil {
		done()
		return nil, false, 0, err
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		done()
		return nil, false, 0, unwrapCause(ctx, err)
	}
	if resp.StatusCode >= 400 {
		done()
		return nil, false, 0, readError(resp)
	}
	resumed = resp.StatusCode == http.StatusPartialContent
	size = resp.ContentLength
	if resumed {
		size += offset
	}
	tr := &touchReader{r: resp.Body, g: g, ctx: ctx}
	return cancelCloser{ReadCloser: readCloser{tr, resp.Body}, done: done}, resumed, size, nil
}

type readCloser struct {
	io.Reader
	c io.Closer
}

func (r readCloser) Close() error { return r.c.Close() }

// Device is what the server returns when a device is registered.
type Device struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Login exchanges an email and password for a device token.
func Login(ctx context.Context, hc *http.Client, serverURL, email, password, deviceName, platform, clientVersion string) (Device, string, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return Device{}, "", err
	}
	sess := &http.Client{Transport: hc.Transport, Jar: jar, Timeout: 30 * time.Second}
	base := strings.TrimRight(serverURL, "/") + "/api/v1"

	post := func(path string, in, out any) error {
		b, _ := json.Marshal(in)
		req, err := http.NewRequestWithContext(ctx, "POST", base+path, strings.NewReader(string(b)))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := sess.Do(req)
		if err != nil {
			return err
		}
		if resp.StatusCode >= 400 {
			return readError(resp)
		}
		defer resp.Body.Close()
		if out == nil || resp.StatusCode == http.StatusNoContent {
			return nil
		}
		return json.NewDecoder(resp.Body).Decode(out)
	}

	if err := post("/auth/login", map[string]string{"email": email, "password": password}, nil); err != nil {
		return Device{}, "", err
	}
	defer func() { _ = post("/auth/logout", map[string]string{}, nil) }()
	var out struct {
		Device Device `json:"device"`
		Token  string `json:"token"`
	}
	if err := post("/sync/devices", map[string]string{"name": deviceName, "platform": platform, "client_version": clientVersion}, &out); err != nil {
		return Device{}, "", err
	}
	return out.Device, out.Token, nil
}

// Event is a message from the server's WebSocket.
type Event struct {
	Type   string `json:"type"`
	Cursor int64  `json:"cursor"`
}

// Watch keeps a WebSocket open until ctx ends, reconnecting with exponential backoff and jitter.
func (c *Client) Watch(ctx context.Context, onEvent func(Event), onConn func(connected bool)) error {
	u := strings.Replace(strings.Replace(c.base, "https://", "wss://", 1), "http://", "ws://", 1) + "/api/v1/sync/ws"
	d := websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: http.ProxyFromEnvironment, TLSClientConfig: c.tls}
	backoff := time.Second
	for ctx.Err() == nil {
		started := time.Now()
		conn, resp, err := d.DialContext(ctx, u, http.Header{"Authorization": {"Bearer " + c.token}})
		if err == nil {
			onConn(true)
			c.readWS(ctx, conn, onEvent)
			conn.Close()
			onConn(false)
			if time.Since(started) > 30*time.Second {
				backoff = time.Second
			}
		} else if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return &Error{Status: 401, Code: "unauthenticated", Message: "the server rejected this device's token"}
		}
		sleep := backoff/2 + time.Duration(rand.Int63n(int64(backoff)))
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(sleep):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
	return nil
}

func (c *Client) readWS(ctx context.Context, conn *websocket.Conn, onEvent func(Event)) {
	const window = 70 * time.Second
	_ = conn.SetReadDeadline(time.Now().Add(window))
	conn.SetPingHandler(func(s string) error {
		_ = conn.SetReadDeadline(time.Now().Add(window))
		return conn.WriteControl(websocket.PongMessage, []byte(s), time.Now().Add(5*time.Second))
	})
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-stop:
		}
	}()
	for {
		var ev Event
		if err := conn.ReadJSON(&ev); err != nil {
			return
		}
		_ = conn.SetReadDeadline(time.Now().Add(window))
		onEvent(ev)
	}
}
