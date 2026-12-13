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

func TestEveryoneCanBrowseEveryonesSpace(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")

	docs := alice.mustMkdir("", "docs")
	inner := alice.mustMkdir(docs.ID, "inner")
	alice.mustUpload("", "top.txt", []byte("top"))
	alice.mustUpload(inner.ID, "deep.txt", []byte("deep"))
	bob.mustMkdir("", "bobs")

	// The library lists everyone by display name and never shows addresses.
	var lib struct {
		Owners []ownerDTO `json:"owners"`
	}
	st, raw := bob.doJSON("GET", "/library", nil)
	if st != 200 {
		t.Fatalf("library: %d %s", st, raw)
	}
	_ = json.Unmarshal(raw, &lib)
	if len(lib.Owners) != 3 {
		t.Fatalf("library: %+v", lib.Owners)
	}
	you := 0
	for _, o := range lib.Owners {
		if o.IsYou {
			you++
			if o.ID != bob.ID {
				t.Errorf("is_you on the wrong owner: %+v", o)
			}
		}
	}
	if you != 1 {
		t.Errorf("exactly one owner must be you, got %d", you)
	}
	if strings.Contains(string(raw), `"email"`) {
		t.Errorf("the library leaks email addresses: %s", raw)
	}

	// Bob browses Alice's top level, read-only.
	st, sp := bob.space(alice.ID)
	if st != 200 {
		t.Fatalf("browse alice's space: %d", st)
	}
	if f, fl := listNames(sp.listing); !same(f, []string{"docs"}) || !same(fl, []string{"top.txt"}) {
		t.Errorf("alice's top level: folders %v files %v", f, fl)
	}
	if sp.Owner.ID != alice.ID || sp.Owner.IsYou {
		t.Errorf("owner: %+v", sp.Owner)
	}
	if sp.Permissions.CanModify || sp.Permissions.CanUpload {
		t.Errorf("bob must have no write permissions in alice's space: %+v", sp.Permissions)
	}

	st, sp = bob.folderView(inner.ID)
	if st != 200 {
		t.Fatalf("browse alice's folder: %d", st)
	}
	if _, fl := listNames(sp.listing); !same(fl, []string{"deep.txt"}) {
		t.Errorf("alice's inner folder: %v", fl)
	}
	if len(sp.Breadcrumbs) != 2 || sp.Breadcrumbs[0].Name != "docs" || sp.Owner.ID != alice.ID || sp.Permissions.CanModify {
		t.Errorf("breadcrumbs/owner/permissions: %+v %+v %+v", sp.Breadcrumbs, sp.Owner, sp.Permissions)
	}

	st, sp = bob.space("")
	if f, _ := listNames(sp.listing); st != 200 || !same(f, []string{"bobs"}) || !sp.Owner.IsYou || !sp.Permissions.CanModify || !sp.Permissions.CanUpload {
		t.Errorf("bob's own space: %d %v %+v %+v", st, f, sp.Owner, sp.Permissions)
	}
	if _, sp = alice.space(alice.ID); !sp.Owner.IsYou || !sp.Permissions.CanModify {
		t.Errorf("naming yourself must equal your own space: %+v", sp)
	}

	if _, sp = admin.space(alice.ID); sp.Owner.IsYou || !sp.Permissions.CanModify || !sp.Permissions.CanUpload {
		t.Errorf("admin in alice's space: %+v %+v", sp.Owner, sp.Permissions)
	}

	if st, _ := bob.space("00000000-0000-0000-0000-000000000000"); st != 404 {
		t.Errorf("unknown owner: %d", st)
	}
	if st, _ := bob.space("not-a-user"); st != 422 && st != 400 {
		t.Errorf("malformed owner: %d", st)
	}
	anon := env.anonymous()
	for _, p := range []string{"/library", "/folders/root?owner_id=" + alice.ID, "/folders/" + inner.ID} {
		if st, _, _ := anon.get(p); st != 401 {
			t.Errorf("anonymous GET %s: %d", p, st)
		}
	}
}

func TestEveryoneCanDownloadEveryonesFiles(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	data := []byte("0123456789 alice's file")
	f := alice.mustUpload("", "notes.txt", data)

	st, got, hdr := bob.download(f.ID)
	if st != 200 || !bytes.Equal(got, data) {
		t.Fatalf("download: %d %q", st, got)
	}
	if cd := hdr.Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
		t.Errorf("downloads must stay attachments, got %q", cd)
	}

	if st, part := bob.getRange("/files/"+f.ID+"/content", "bytes=2-5"); st != http.StatusPartialContent || string(part) != "2345" {
		t.Errorf("range download: %d %q", st, part)
	}
	if st, b, _ := bob.get("/files/" + f.ID + "/preview"); st != 200 || !strings.Contains(string(b), "alice's file") {
		t.Errorf("preview: %d %s", st, b)
	}
	if st, b, _ := bob.get("/files/" + f.ID + "/versions"); st != 200 {
		t.Errorf("versions: %d %s", st, b)
	}

	if u := bob.usage(); u.Used != 0 || u.Files != 0 {
		t.Errorf("bob's usage after downloading: %+v", u)
	}
	if u := alice.usage(); u.Used != int64(len(data)) || u.Files != 1 {
		t.Errorf("alice's usage after being downloaded: %+v", u)
	}
	env.settle()
}

func TestUsersUploadOnlyIntoTheirOwnSpace(t *testing.T) {
	env := newEnv(t, 1<<30)
	env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	aDir := alice.mustMkdir("", "alice-dir")

	bDir := bob.mustMkdir("", "project")
	sub := bob.mustMkdir(bDir.ID, "src")
	bob.mustUpload(sub.ID, "main.go", []byte("package main"))
	bob.mustUpload("", "top.txt", []byte("x"))
	if u := bob.usage(); u.Files != 2 || u.Folders != 2 {
		t.Errorf("bob's usage: %+v", u)
	}

	st, _, body := bob.uploadAs(alice.ID, "", "planted.txt", []byte("x"))
	wantForbidden(t, "upload to alice's top level via owner_id", st, body)
	st, _, body = bob.uploadAs("", aDir.ID, "planted.txt", []byte("x"))
	wantForbidden(t, "upload into alice's folder", st, body)
	st, b := bob.doJSON("POST", "/folders", map[string]any{"name": "planted", "parent_id": nil, "owner_id": alice.ID})
	wantForbidden(t, "mkdir at alice's top level via owner_id", st, b)
	st, b = bob.doJSON("POST", "/folders", map[string]any{"name": "planted", "parent_id": aDir.ID})
	wantForbidden(t, "mkdir in alice's folder", st, b)

	st, _, body = bob.uploadAs(alice.ID, aDir.ID, "planted.txt", []byte("x"))
	wantForbidden(t, "upload with both owner_id and parent_id", st, body)

	if _, l := alice.list(""); len(l.Files) != 0 || len(l.Folders) != 1 {
		t.Errorf("alice's top level was modified: %+v", l)
	}
	if _, l := alice.list(aDir.ID); len(l.Files) != 0 || len(l.Folders) != 0 {
		t.Errorf("alice's folder was modified: %+v", l)
	}
	if u := alice.usage(); u.Used != 0 || u.Files != 0 {
		t.Errorf("alice's quota was charged: %+v", u)
	}

	if st, f, b := bob.uploadAs(bob.ID, "", "mine.txt", []byte("ok")); st != 201 || f.Name != "mine.txt" {
		t.Errorf("owner_id of yourself: %d %s", st, b)
	}
	env.settle()
}

func TestCopyingSomeoneElsesFileLandsInYourOwnSpace(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	data := []byte("shareable bytes")
	src := alice.mustUpload("", "report.txt", data)
	aDir := alice.mustMkdir("", "alice-dir")
	bDir := bob.mustMkdir("", "bob-dir")
	n := int64(len(data))

	var out struct {
		File fileDTO `json:"file"`
	}
	if st := bob.call("POST", "/files/"+src.ID+"/copy", map[string]any{}, &out); st != 201 {
		t.Fatalf("copy: %d", st)
	}
	if _, l := bob.list(""); !contains(fileNames(l), "report.txt") {
		t.Errorf("the copy is not in bob's space: %v", fileNames(l))
	}
	if _, got, _ := bob.download(out.File.ID); !bytes.Equal(got, data) {
		t.Error("the copy has different content")
	}
	if u := bob.usage(); u.Used != n || u.Files != 1 {
		t.Errorf("bob must pay for his copy: %+v", u)
	}
	if u := alice.usage(); u.Used != n || u.Files != 1 {
		t.Errorf("alice's usage changed: %+v", u)
	}

	if st := bob.call("POST", "/files/"+src.ID+"/copy", map[string]any{"parent_id": bDir.ID, "name": "mine.txt"}, nil); st != 201 {
		t.Errorf("copy into own folder: %d", st)
	}

	st, b := bob.doJSON("POST", "/files/"+src.ID+"/copy", map[string]any{"parent_id": aDir.ID})
	wantForbidden(t, "copy into alice's folder", st, b)
	if _, l := alice.list(aDir.ID); len(l.Files) != 0 {
		t.Errorf("a refused copy still created a file: %+v", l)
	}
	if u := bob.usage(); u.Files != 2 || u.Used != 2*n {
		t.Errorf("bob's usage: %+v", u)
	}

	// The administrator copying with no destination stays beside the original, in alice's space, as owners always did.
	if st := admin.call("POST", "/files/"+src.ID+"/copy", map[string]any{}, nil); st != 201 {
		t.Fatalf("admin copy: %d", st)
	}
	if u := alice.usage(); u.Files != 2 || u.Used != 2*n {
		t.Errorf("an admin copy must land in the owner's space: %+v", u)
	}
	if u := admin.usage(); u.Files != 0 || u.Used != 0 {
		t.Errorf("admin's own usage must be unchanged: %+v", u)
	}
	env.settle()
}

func fileNames(l listing) []string { _, f := listNames(l); return f }

func TestOnlyOwnersDeleteTheirOwnData(t *testing.T) {
	env := newEnv(t, 1<<30)
	env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	aFile := alice.mustUpload("", "alice.txt", []byte("a"))
	aDir := alice.mustMkdir("", "alice-dir")
	bFile := bob.mustUpload("", "bob.txt", []byte("b"))
	bDir := bob.mustMkdir("", "bob-dir")

	// Bob cannot delete Alice's file or folder; both are still there.
	st, b := bob.doJSON("DELETE", "/files/"+aFile.ID, nil)
	wantForbidden(t, "delete alice's file", st, b)
	st, b = bob.doJSON("DELETE", "/folders/"+aDir.ID, nil)
	wantForbidden(t, "delete alice's folder", st, b)
	f, fl := listNames(func() listing { _, l := alice.list(""); return l }())
	if !same(f, []string{"alice-dir"}) || !same(fl, []string{"alice.txt"}) {
		t.Fatalf("alice's data was deleted: %v %v", f, fl)
	}
	if _, rows := alice.trashOf(""); len(rows) != 0 {
		t.Errorf("a refused delete still trashed something: %+v", rows)
	}

	// Each deletes their own, which goes to the owner's trash only.
	if st, _ := bob.doJSON("DELETE", "/files/"+bFile.ID, nil); st != 204 {
		t.Errorf("bob deletes his file: %d", st)
	}
	if st, _ := bob.doJSON("DELETE", "/folders/"+bDir.ID, nil); st != 204 {
		t.Errorf("bob deletes his folder: %d", st)
	}
	if st, _ := alice.doJSON("DELETE", "/files/"+aFile.ID, nil); st != 204 {
		t.Errorf("alice deletes her file: %d", st)
	}
	if _, rows := bob.trashOf(""); len(rows) != 2 {
		t.Errorf("bob's trash: %+v", rows)
	}
	if _, rows := alice.trashOf(""); len(rows) != 1 || rows[0].Name != "alice.txt" {
		t.Errorf("alice's trash: %+v", rows)
	}
	env.settle()
}

func TestAdminHasFullControlOverEveryonesData(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")

	aDir := alice.mustMkdir("", "alice-dir")
	aOther := alice.mustMkdir("", "other")
	f := alice.mustUpload(aDir.ID, "draft.txt", []byte("v1"))
	bDir := bob.mustMkdir("", "bob-dir")
	adminDir := admin.mustMkdir("", "admins")

	if st, got, _ := admin.download(f.ID); st != 200 || string(got) != "v1" {
		t.Errorf("admin download: %d %q", st, got)
	}

	if st, b := admin.doJSON("PATCH", "/files/"+f.ID, map[string]any{"name": "final.txt"}); st != 200 {
		t.Fatalf("admin rename: %d %s", st, b)
	}
	if st, b := admin.doJSON("PATCH", "/files/"+f.ID, map[string]any{"parent_id": aOther.ID}); st != 200 {
		t.Fatalf("admin move: %d %s", st, b)
	}
	if _, l := alice.list(aOther.ID); !same(fileNames(l), []string{"final.txt"}) {
		t.Errorf("alice does not see the admin's changes: %v", fileNames(l))
	}
	// Items never leave their owner's tree: moving into another user's folder (or the admin's own) is a clear 400, not a silent cross-user move.
	for label, target := range map[string]string{"bob's folder": bDir.ID, "the admin's own folder": adminDir.ID} {
		st, b := admin.doJSON("PATCH", "/files/"+f.ID, map[string]any{"parent_id": target})
		if st != 400 || errCode(b) != "cross_owner_move" {
			t.Errorf("move into %s: %d %s", label, st, b)
		}
	}
	if st, b := admin.doJSON("PATCH", "/folders/"+aOther.ID, map[string]any{"name": "renamed-by-admin"}); st != 200 {
		t.Errorf("admin renames alice's folder: %d %s", st, b)
	}

	st, up, b := admin.uploadAs("", aDir.ID, "from-admin.txt", []byte("12345"))
	if st != 201 {
		t.Fatalf("admin upload into alice's folder: %d %s", st, b)
	}
	if st, _, b := admin.uploadAs(alice.ID, "", "top-from-admin.txt", []byte("123")); st != 201 {
		t.Fatalf("admin upload at alice's top level: %d %s", st, b)
	}
	if st, _ := admin.doJSON("POST", "/folders", map[string]any{"name": "made-by-admin", "parent_id": nil, "owner_id": alice.ID}); st != 201 {
		t.Errorf("admin mkdir at alice's top level: %d", st)
	}
	if st, _ := admin.doJSON("POST", "/folders", map[string]any{"name": "nested", "parent_id": aDir.ID}); st != 201 {
		t.Errorf("admin mkdir in alice's folder: %d", st)
	}
	if u := alice.usage(); u.Files != 3 || u.Used != 2+5+3 {
		t.Errorf("uploads by the admin must be alice's: %+v", u)
	}
	if u := admin.usage(); u.Files != 0 || u.Used != 0 || u.Folders != 1 {
		t.Errorf("admin's own usage must be unchanged: %+v", u)
	}
	if _, got, _ := alice.download(up.ID); string(got) != "12345" {
		t.Error("alice cannot read the file the admin uploaded for her")
	}

	if st, _, b := admin.addVersion(f.ID, []byte("v2-by-admin")); st != 201 {
		t.Fatalf("admin new version: %d %s", st, b)
	}
	if st, b := admin.doJSON("POST", "/files/"+f.ID+"/versions/1/restore", nil); st != 201 {
		t.Errorf("admin restores a version: %d %s", st, b)
	}
	if st, b := admin.doJSON("DELETE", "/files/"+f.ID+"/versions/2", nil); st != 204 {
		t.Errorf("admin deletes a version: %d %s", st, b)
	}

	if st, _ := admin.doJSON("DELETE", "/files/"+f.ID, nil); st != 204 {
		t.Fatalf("admin delete: %d", st)
	}
	if _, rows := alice.trashOf(""); len(rows) != 1 || rows[0].Name != "final.txt" {
		t.Fatalf("alice's trash: %+v", rows)
	}
	if _, rows := admin.trashOf(""); len(rows) != 0 {
		t.Errorf("the admin's own trash must stay empty: %+v", rows)
	}
	st2, rows := admin.trashOf(alice.ID)
	if st2 != 200 || len(rows) != 1 {
		t.Fatalf("admin reads alice's trash: %d %+v", st2, rows)
	}
	if st, b := admin.doJSON("POST", "/trash/file/"+rows[0].ID+"/restore?owner_id="+alice.ID, nil); st != 200 {
		t.Errorf("admin restores from alice's trash: %d %s", st, b)
	}
	if _, l := alice.list(aOther.ID); !same(fileNames(l), []string{"final.txt"}) {
		t.Errorf("restored file: %v", fileNames(l))
	}

	if st, _ := admin.doJSON("DELETE", "/folders/"+aOther.ID, nil); st != 204 {
		t.Errorf("admin deletes alice's folder: %d", st)
	}
	_, rows = admin.trashOf(alice.ID)
	if len(rows) != 1 || rows[0].Kind != "folder" {
		t.Fatalf("alice's trash after the folder delete: %+v", rows)
	}
	if st, b := admin.doJSON("DELETE", "/trash/folder/"+rows[0].ID+"?owner_id="+alice.ID, nil); st != 204 {
		t.Errorf("admin purges: %d %s", st, b)
	}
	if _, rows := alice.trashOf(""); len(rows) != 0 {
		t.Errorf("alice's trash after the purge: %+v", rows)
	}
	env.settle()
}

func TestPrivilegeEscalationAttemptsFail(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	aFile := alice.mustUpload("", "a.txt", []byte("a"))
	aDir := alice.mustMkdir("", "dir")

	// Registration can never mint an administrator, whatever the body says.
	for _, body := range []string{
		`{"email":"mallory@example.com","display_name":"M","password":"correct horse battery staple","role":"admin"}`,
		`{"email":"mallory@example.com","display_name":"M","password":"correct horse battery staple","is_admin":true}`,
	} {
		c := env.anonymous()
		st, b := c.rawJSON("POST", "/auth/register", body)
		if st == http.StatusCreated {
			var out struct {
				User struct {
					Role string `json:"role"`
				} `json:"user"`
			}
			_ = json.Unmarshal(b, &out)
			if out.User.Role != "user" {
				t.Fatalf("registration produced role %q", out.User.Role)
			}
			env.exec(`DELETE FROM users WHERE email = 'mallory@example.com'`)
		}
	}
	var me struct {
		User struct {
			Role string `json:"role"`
		} `json:"user"`
	}
	bob.call("GET", "/auth/me", nil, &me)
	if me.User.Role != "user" {
		t.Fatalf("bob's role: %q", me.User.Role)
	}

	// Admin-only surfaces are closed to ordinary users and to nobody-at-all.
	for _, p := range []string{"/admin/users", "/admin/users/" + alice.ID, "/admin/activity", "/admin/activity?admin_only=true"} {
		if st, b, _ := bob.get(p); st != 403 || errCode(b) != "forbidden" {
			t.Errorf("bob GET %s: %d %s, want 403", p, st, b)
		}
		if st, _, _ := env.anonymous().get(p); st != 401 {
			t.Errorf("anonymous GET %s: %d, want 401", p, st)
		}
	}

	// Owner-naming parameters are admin-only for writes, in every route that accepts them (trash included).
	st, b := bob.doJSON("GET", "/trash?owner_id="+alice.ID, nil)
	wantForbidden(t, "read alice's trash", st, b)
	st, b = bob.doJSON("DELETE", "/trash?owner_id="+alice.ID, nil)
	wantForbidden(t, "empty alice's trash", st, b)
	st, b = bob.doJSON("POST", "/trash/file/"+aFile.ID+"/restore?owner_id="+alice.ID, nil)
	wantForbidden(t, "restore into alice's tree", st, b)
	st, b = bob.doJSON("DELETE", "/trash/file/"+aFile.ID+"?owner_id="+alice.ID, nil)
	wantForbidden(t, "purge alice's trash entry", st, b)
	st, b = bob.doJSON("POST", "/folders", map[string]any{"name": "x", "owner_id": admin.ID})
	wantForbidden(t, "create a folder in the admin's space", st, b)
	if st, _, b := bob.uploadAs(admin.ID, "", "x.txt", []byte("x")); st != 403 {
		t.Errorf("upload into the admin's space: %d %s", st, b)
	}

	if st, b, _ := bob.get("/files/" + aFile.ID + "/activity"); st != 403 {
		t.Errorf("bob reads alice's file history: %d %s", st, b)
	}
	if st, b, _ := alice.get("/files/" + aFile.ID + "/activity"); st != 200 {
		t.Errorf("alice reads her file history: %d %s", st, b)
	}
	if st, b, _ := admin.get("/files/" + aFile.ID + "/activity"); st != 200 {
		t.Errorf("admin reads alice's file history: %d %s", st, b)
	}
	if st, _ := bob.doJSON("POST", "/files/"+aFile.ID+"/shares", map[string]any{}); st < 400 {
		t.Errorf("bob created a public link to alice's file: %d", st)
	}
	// Alice has a live public link; Bob must not be able to see or manage it.
	link := alice.mustShare(aFile.ID, map[string]any{})
	if st, b, _ := bob.get("/files/" + aFile.ID + "/shares"); st < 400 && strings.Contains(string(b), link.ID) {
		t.Errorf("bob listed alice's share: %d %s", st, b)
	}
	if st, b, _ := bob.get("/shares"); st != 200 || strings.Contains(string(b), link.ID) {
		t.Errorf("bob's share list: %d %s", st, b)
	}
	if st, _ := bob.doJSON("DELETE", "/shares/"+link.ID, nil); st < 400 {
		t.Errorf("bob revoked alice's share: %d", st)
	}
	if st, _ := bob.doJSON("PATCH", "/shares/"+link.ID, map[string]any{"allow_download": false}); st < 400 {
		t.Errorf("bob edited alice's share: %d", st)
	}
	if got := alice.shareByID(link.ID); got.ID != link.ID {
		t.Errorf("alice's share changed: %+v", got)
	}

	// A move cannot be used to smuggle his data into her tree, or hers out.
	bFile := bob.mustUpload("", "b.txt", []byte("b"))
	st, b = bob.doJSON("PATCH", "/files/"+bFile.ID, map[string]any{"parent_id": aDir.ID})
	wantForbidden(t, "move bob's file into alice's folder", st, b)

	if u := alice.usage(); u.Files != 1 || u.Folders != 1 || u.Used != 1 {
		t.Errorf("alice's data changed: %+v", u)
	}
	if u := admin.usage(); u.Files != 0 || u.Folders != 0 {
		t.Errorf("admin's data changed: %+v", u)
	}
	env.settle()
}

func TestAdminEditsReachTheOwnersDevicesAndDevicesStayOwnerScoped(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	secret := alice.mustUpload("", "secret.txt", []byte("alice only"))
	alicePC := alice.registerDevice("alice laptop")
	adminPC := admin.registerDevice("admin laptop")
	admin.mustUpload("", "admins.txt", []byte("admin"))

	cursor := alicePC.changes(0).Cursor

	// A device acts as its owner only: even an ADMINISTRATOR's device cannot see or touch another user's tree through the sync API.
	for _, e := range adminPC.changes(0).Entries {
		if e.ID == secret.ID || e.Name == "secret.txt" {
			t.Fatalf("the admin's device feed leaked alice's file: %+v", e)
		}
	}
	if st, _, _ := adminPC.read(secret.ID); st != 404 {
		t.Errorf("admin's device read alice's content: %d", st)
	}
	if st, _, _ := adminPC.put(secret.ID, 1, []byte("overwritten")); st != 404 {
		t.Errorf("admin's device overwrote alice's file: %d", st)
	}

	if st, b := admin.doJSON("PATCH", "/files/"+secret.ID, map[string]any{"name": "renamed.txt"}); st != 200 {
		t.Fatalf("admin rename: %d %s", st, b)
	}
	st, _, b := admin.uploadAs(alice.ID, "", "added.txt", []byte("from admin"))
	if st != 201 {
		t.Fatalf("admin upload: %d %s", st, b)
	}
	seen := map[string]bool{}
	for _, e := range alicePC.changes(cursor).Entries {
		seen[e.Name] = true
	}
	if !seen["renamed.txt"] || !seen["added.txt"] {
		t.Errorf("alice's device did not receive the admin's edits: %v", seen)
	}

	if st, got, _ := alicePC.read(secret.ID); st != 200 || string(got) != "alice only" {
		t.Errorf("alice's device read: %d %q", st, got)
	}
	env.settle()
}

// "Copy to my files" in the UI sends an explicit top level (parent_id: null).
func TestCopyToExplicitTopLevelMeansTheCallersOwnTopLevel(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	aDir := alice.mustMkdir("", "alice-dir")
	src := alice.mustUpload(aDir.ID, "doc.txt", []byte("12345"))

	for _, c := range []*client{bob, admin, alice} {
		var out struct {
			File fileDTO `json:"file"`
		}
		if st := c.call("POST", "/files/"+src.ID+"/copy", map[string]any{"parent_id": nil}, &out); st != 201 {
			t.Fatalf("%s: copy to top level: %d", c.mail, st)
		}
		_, l := c.list("")
		if !contains(fileNames(l), "doc.txt") {
			t.Errorf("%s: the copy is not at the top of their own files: %v", c.mail, fileNames(l))
		}
	}
	// Alice's folder still holds only the original; the others' copies are theirs.
	if _, l := alice.list(aDir.ID); len(l.Files) != 1 {
		t.Errorf("the original's folder changed: %v", fileNames(l))
	}
	if u := bob.usage(); u.Files != 1 || u.Used != 5 {
		t.Errorf("bob's copy: %+v", u)
	}
	if u := admin.usage(); u.Files != 1 || u.Used != 5 {
		t.Errorf("the admin's copy goes to the admin's own space, not alice's: %+v", u)
	}
	env.settle()
}
