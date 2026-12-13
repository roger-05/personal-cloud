package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (e *testEnv) browser() *client {
	jar, _ := cookiejar.New(nil)
	return &client{t: e.t, env: e, hc: &http.Client{Jar: jar, Timeout: time.Minute}}
}

func (c *client) get(path string) (int, []byte, http.Header) {
	c.t.Helper()
	resp, err := c.hc.Get(c.url(path))
	if err != nil {
		c.t.Fatalf("GET %s: %v", path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b, resp.Header
}

func (c *client) getRange(path, rng string) (int, []byte) {
	c.t.Helper()
	req, _ := http.NewRequest("GET", c.url(path), nil)
	req.Header.Set("Range", rng)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (c *client) call(method, path string, body, out any) int {
	c.t.Helper()
	st, b := c.doJSON(method, path, body)
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatalf("%s %s: decode %q: %v", method, path, b, err)
		}
	}
	return st
}

type versionDTO struct {
	Number       int    `json:"version"`
	Size         int64  `json:"size_bytes"`
	SHA256       string `json:"sha256"`
	IsCurrent    bool   `json:"is_current"`
	RestoredFrom *int   `json:"restored_from"`
}

type versionEnv struct {
	File    fileDTO    `json:"file"`
	Version versionDTO `json:"version"`
}

func (c *client) addVersion(id string, data []byte) (int, versionEnv, []byte) {
	c.t.Helper()
	head, tail, ct := multipartBody("ignored.bin", "", int64(len(data)))
	req, _ := http.NewRequest("POST", c.url("/files/"+id+"/versions"),
		io.MultiReader(bytes.NewReader(head), bytes.NewReader(data), bytes.NewReader(tail)))
	req.ContentLength = int64(len(head)+len(data)) + int64(len(tail))
	req.Header.Set("Content-Type", ct)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out versionEnv
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out, b
}

func (c *client) mustAddVersion(id string, data []byte) versionEnv {
	c.t.Helper()
	st, v, b := c.addVersion(id, data)
	if st != http.StatusCreated {
		c.t.Fatalf("add version: %d %s", st, b)
	}
	return v
}

func (c *client) versions(id string) (int, []versionDTO) {
	c.t.Helper()
	var out struct {
		Versions []versionDTO `json:"versions"`
	}
	st := c.call("GET", "/files/"+id+"/versions", nil, &out)
	return st, out.Versions
}

type shareDTO struct {
	ID            string     `json:"id"`
	FileID        string     `json:"file_id"`
	FileName      string     `json:"file_name"`
	URL           string     `json:"url"`
	HasPassword   bool       `json:"has_password"`
	AllowDownload bool       `json:"allow_download"`
	ExpiresAt     *time.Time `json:"expires_at"`
	Status        string     `json:"status"`
	AccessCount   int64      `json:"access_count"`
	DownloadCount int64      `json:"download_count"`
}

func (s shareDTO) token() string { return s.URL[strings.LastIndex(s.URL, "/")+1:] }

func (c *client) share(fileID string, body map[string]any) (int, shareDTO, []byte) {
	c.t.Helper()
	if body == nil {
		body = map[string]any{}
	}
	var out struct {
		Share shareDTO `json:"share"`
	}
	st, b := c.doJSON("POST", "/files/"+fileID+"/shares", body)
	_ = json.Unmarshal(b, &out)
	return st, out.Share, b
}

func (c *client) mustShare(fileID string, body map[string]any) shareDTO {
	c.t.Helper()
	st, s, b := c.share(fileID, body)
	if st != http.StatusCreated {
		c.t.Fatalf("create share: %d %s", st, b)
	}
	return s
}

func (c *client) shareByID(id string) shareDTO {
	c.t.Helper()
	var out struct {
		Share shareDTO `json:"share"`
	}
	if st := c.call("GET", "/shares/"+id, nil, &out); st != 200 {
		c.t.Fatalf("get share: %d", st)
	}
	return out.Share
}

type searchItemDTO struct {
	Kind     string  `json:"kind"`
	ID       string  `json:"id"`
	ParentID *string `json:"parent_id"`
	Name     string  `json:"name"`
	Size     int64   `json:"size_bytes"`
	Category string  `json:"category"`
	Path     string  `json:"path"`
}

type searchOut struct {
	Items  []searchItemDTO `json:"items"`
	Total  int             `json:"total"`
	Limit  int             `json:"limit"`
	Offset int             `json:"offset"`
}

func (c *client) search(q url.Values) (int, searchOut) {
	c.t.Helper()
	var out searchOut
	st := c.call("GET", "/search?"+q.Encode(), nil, &out)
	return st, out
}

func names(items []searchItemDTO) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Name
	}
	return out
}

type activityEntry struct {
	ID       int64           `json:"id"`
	Event    string          `json:"event"`
	FileID   *string         `json:"file_id"`
	ItemName string          `json:"item_name"`
	Detail   json.RawMessage `json:"detail"`
}

func (c *client) activity(query string) []activityEntry {
	c.t.Helper()
	var out struct {
		Entries []activityEntry `json:"entries"`
	}
	if st := c.call("GET", "/activity?"+query, nil, &out); st != 200 {
		c.t.Fatalf("activity: %d", st)
	}
	return out.Entries
}

func events(es []activityEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = e.Event
	}
	return out
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// settle finishes pending physical deletions and then fails the test if any storage invariant is broken.
func (e *testEnv) settle() {
	e.t.Helper()
	e.files.Maintain(context.Background())
	for _, p := range e.drift() {
		e.t.Error(p)
	}
}

func (e *testEnv) drift() []string {
	e.t.Helper()
	ctx := context.Background()
	var problems []string
	var versions int
	if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM file_versions`).Scan(&versions); err != nil {
		e.t.Fatal(err)
	}
	wantObjs := versions
	if e.dedups() {
		_ = e.pool.QueryRow(ctx, `SELECT count(DISTINCT r.physical_id) FROM file_versions v JOIN blob_refs r USING (storage_id)`).Scan(&wantObjs)
	}
	if objs, tmp := e.blobCount(); objs != wantObjs || tmp != 0 {
		problems = append(problems, fmt.Sprintf("storage drift: %d objects on disk, want %d (%d version rows), %d temp files", objs, wantObjs, versions, tmp))
	}
	if e.mode != "plain" {
		var orphanRefs, dangling int
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM blob_refs r WHERE NOT EXISTS (SELECT 1 FROM file_versions v WHERE v.storage_id = r.storage_id)`).Scan(&orphanRefs)
		_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM blob_refs r LEFT JOIN blob_objects o USING (physical_id) WHERE o.physical_id IS NULL`).Scan(&dangling)
		if orphanRefs != 0 || dangling != 0 {
			problems = append(problems, fmt.Sprintf("registry drift: %d references without a version, %d without an object", orphanRefs, dangling))
		}
	}
	var pending int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM blob_deletions`).Scan(&pending)
	if pending != 0 {
		problems = append(problems, fmt.Sprintf("deletion outbox not drained: %d", pending))
	}
	rows, err := e.pool.Query(ctx, `
		SELECT q.user_id::text, q.used_bytes, COALESCE((SELECT sum(size_bytes) FROM file_versions v WHERE v.owner_id = q.user_id), 0)
		FROM storage_quotas q`)
	if err != nil {
		e.t.Fatal(err)
	}
	for rows.Next() {
		var u string
		var used, sum int64
		_ = rows.Scan(&u, &used, &sum)
		if used != sum {
			problems = append(problems, fmt.Sprintf("quota drift for %s: used_bytes=%d but retained versions total %d", u, used, sum))
		}
	}
	rows.Close()
	var bad int
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM files f JOIN file_versions v ON v.file_id = f.id AND v.version_number = f.current_version
		WHERE v.storage_id <> f.storage_id OR v.size_bytes <> f.size_bytes OR v.checksum_sha256 <> f.checksum_sha256`).Scan(&bad)
	if bad != 0 {
		problems = append(problems, fmt.Sprintf("%d files do not mirror their current version", bad))
	}
	_ = e.pool.QueryRow(ctx, `SELECT count(*) FROM files f WHERE NOT EXISTS
		(SELECT 1 FROM file_versions v WHERE v.file_id = f.id AND v.version_number = f.current_version)`).Scan(&bad)
	if bad != 0 {
		problems = append(problems, fmt.Sprintf("%d files have no current version row", bad))
	}
	return problems
}

func (e *testEnv) exec(sql string, args ...any) {
	e.t.Helper()
	if _, err := e.pool.Exec(context.Background(), sql, args...); err != nil {
		e.t.Fatalf("exec %q: %v", sql, err)
	}
}

func (e *testEnv) objectPath(fileID string, version int) string {
	e.t.Helper()
	var sid string
	if err := e.pool.QueryRow(context.Background(),
		`SELECT storage_id FROM file_versions WHERE file_id = $1::uuid AND version_number = $2`, fileID, version).Scan(&sid); err != nil {
		e.t.Fatal(err)
	}
	var found string
	_ = filepath.Walk(e.storage, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.Contains(p, sid) {
			found = p
		}
		return nil
	})
	if found == "" {
		e.t.Fatalf("object for %s v%d not found under %s", fileID, version, e.storage)
	}
	return found
}

func pngBytes(n int) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"), randBytes(n)...)
}

func pdfBytes(n int) []byte {
	return append([]byte("%PDF-1.4\n"), randBytes(n)...)
}

func newRequest(method, u, origin string) (*http.Request, error) {
	req, err := http.NewRequest(method, u, nil)
	if err == nil {
		req.Header.Set("Origin", origin)
	}
	return req, err
}
