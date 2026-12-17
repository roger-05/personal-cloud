package server

// Shared file access.
import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"testing"
)

type ownerDTO struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	IsYou       bool   `json:"is_you"`
}

type permsDTO struct {
	CanModify bool `json:"can_modify"`
	CanUpload bool `json:"can_upload"`
}

type spaceListing struct {
	listing
	Owner       ownerDTO `json:"owner"`
	Permissions permsDTO `json:"permissions"`
}

// space lists the top level of owner's space ("" = the caller's own).
func (c *client) space(owner string) (int, spaceListing) {
	c.t.Helper()
	path := "/folders/root"
	if owner != "" {
		path += "?owner_id=" + url.QueryEscape(owner)
	}
	st, b := c.doJSON("GET", path, nil)
	var l spaceListing
	_ = json.Unmarshal(b, &l)
	return st, l
}

func (c *client) folderView(id string) (int, spaceListing) {
	c.t.Helper()
	st, b := c.doJSON("GET", "/folders/"+id, nil)
	var l spaceListing
	_ = json.Unmarshal(b, &l)
	return st, l
}

func (c *client) uploadAs(owner, parent, name string, data []byte) (int, fileDTO, []byte) {
	c.t.Helper()
	head, tail, ct := multipartBody(name, "", int64(len(data)))
	q := url.Values{}
	if owner != "" {
		q.Set("owner_id", owner)
	}
	if parent != "" {
		q.Set("parent_id", parent)
	}
	req, _ := http.NewRequest("POST", c.url("/files?"+q.Encode()),
		io.MultiReader(bytes.NewReader(head), bytes.NewReader(data), bytes.NewReader(tail)))
	req.ContentLength = int64(len(head)) + int64(len(data)) + int64(len(tail))
	req.Header.Set("Content-Type", ct)
	resp, err := c.hc.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var out struct {
		File fileDTO `json:"file"`
	}
	_ = json.Unmarshal(b, &out)
	return resp.StatusCode, out.File, b
}

func listNames(l listing) (folders, files []string) {
	for _, f := range l.Folders {
		folders = append(folders, f.Name)
	}
	for _, f := range l.Files {
		files = append(files, f.Name)
	}
	sort.Strings(folders)
	sort.Strings(files)
	return
}

func same(a, b []string) bool { return strings.Join(a, "\x00") == strings.Join(b, "\x00") }

func wantForbidden(t *testing.T, label string, st int, body []byte) {
	t.Helper()
	if st != http.StatusForbidden || errCode(body) != "forbidden" {
		t.Errorf("%s: status %d %s, want 403 forbidden", label, st, body)
	}
}

type trashRow struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *client) trashOf(ownerQuery string) (int, []trashRow) {
	c.t.Helper()
	path := "/trash"
	if ownerQuery != "" {
		path += "?owner_id=" + ownerQuery
	}
	var out struct {
		Entries []trashRow `json:"entries"`
	}
	st := c.call("GET", path, nil, &out)
	return st, out.Entries
}

func fileNames(l listing) []string { _, f := listNames(l); return f }
