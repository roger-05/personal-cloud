package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

// These tests pin down the default-deny model: files are private to their owner; nobody else, administrators included, reaches them except
// through an explicit folder share, a whole-space share, or a redeemed sharing key.

func wantStatus(t *testing.T, label string, st int, body []byte, want int) {
	t.Helper()
	if st != want {
		t.Errorf("%s: status %d %s, want %d", label, st, body, want)
	}
}

func (c *client) shareFolder(folderID string, users ...*client) int {
	c.t.Helper()
	ids := make([]string, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	st, _ := c.doJSON("POST", "/share/folders", map[string]any{"folder_id": folderID, "user_ids": ids})
	return st
}

func (c *client) shareAll(users ...*client) int {
	c.t.Helper()
	ids := make([]string, len(users))
	for i, u := range users {
		ids[i] = u.ID
	}
	st, _ := c.doJSON("POST", "/share/all", map[string]any{"user_ids": ids})
	return st
}

func (c *client) generateKey() string {
	c.t.Helper()
	var out struct {
		Key struct {
			Key string `json:"key"`
		} `json:"key"`
	}
	if st := c.call("POST", "/share/key", nil, &out); st != 200 || out.Key.Key == "" {
		c.t.Fatalf("generate key: %d", st)
	}
	return out.Key.Key
}

func (c *client) currentKey() string {
	c.t.Helper()
	var out struct {
		Key *struct {
			Key string `json:"key"`
		} `json:"key"`
	}
	if st := c.call("GET", "/share/key", nil, &out); st != 200 {
		c.t.Fatalf("get key: %d", st)
	}
	if out.Key == nil {
		return ""
	}
	return out.Key.Key
}

func (c *client) redeem(key string) (int, []byte) {
	return c.doJSON("POST", "/share/key/redeem", map[string]any{"key": key})
}

// privateWorld: alice owns /Projects/{Plans/{plan.txt}, readme.txt} and /Diary/secret.txt.
type privateWorld struct {
	projects, plans, diary           folderDTO
	plan, readme, secret             fileDTO
	planBody, readmeBody, secretBody []byte
}

func newWorld(alice *client) privateWorld {
	w := privateWorld{planBody: []byte("the plan"), readmeBody: []byte("read me"), secretBody: []byte("dear diary")}
	w.projects = alice.mustMkdir("", "Projects")
	w.plans = alice.mustMkdir(w.projects.ID, "Plans")
	w.diary = alice.mustMkdir("", "Diary")
	w.plan = alice.mustUpload(w.plans.ID, "plan.txt", w.planBody)
	w.readme = alice.mustUpload(w.projects.ID, "readme.txt", w.readmeBody)
	w.secret = alice.mustUpload(w.diary.ID, "secret.txt", w.secretBody)
	return w
}

// everyEndpointDenies hits every file and folder endpoint as who and expects "not found" from each: the item is indistinguishable from one that
// does not exist.
func everyEndpointDenies(t *testing.T, who *client, owner *client, w privateWorld) {
	t.Helper()
	probe := func(label, method, path string, body any) {
		t.Helper()
		st, b := who.doJSON(method, path, body)
		if st != 404 {
			t.Errorf("%s %s: %s %s -> %d %s, want 404", who.mail, label, method, path, st, b)
		}
		if bytes.Contains(b, w.secretBody) || bytes.Contains(b, w.planBody) {
			t.Errorf("%s %s leaked file content", who.mail, label)
		}
	}
	for _, f := range []fileDTO{w.plan, w.readme, w.secret} {
		probe("metadata", "GET", "/files/"+f.ID, nil)
		probe("download", "GET", "/files/"+f.ID+"/content", nil)
		probe("preview", "GET", "/files/"+f.ID+"/preview", nil)
		probe("inline", "GET", "/files/"+f.ID+"/inline", nil)
		probe("versions", "GET", "/files/"+f.ID+"/versions", nil)
		probe("version content", "GET", "/files/"+f.ID+"/versions/1/content", nil)
		probe("rename", "PATCH", "/files/"+f.ID, map[string]any{"name": "x.txt"})
		probe("move", "PATCH", "/files/"+f.ID, map[string]any{"parent_id": nil})
		probe("copy", "POST", "/files/"+f.ID+"/copy", map[string]any{})
		probe("delete", "DELETE", "/files/"+f.ID, nil)
		probe("history", "GET", "/files/"+f.ID+"/activity", nil)
		probe("public link", "POST", "/files/"+f.ID+"/shares", map[string]any{})
	}
	for _, d := range []folderDTO{w.projects, w.plans, w.diary} {
		probe("list", "GET", "/folders/"+d.ID, nil)
		probe("rename", "PATCH", "/folders/"+d.ID, map[string]any{"name": "x"})
		probe("delete", "DELETE", "/folders/"+d.ID, nil)
		probe("mkdir", "POST", "/folders", map[string]any{"name": "x", "parent_id": d.ID})
		probe("search in", "GET", "/search?folder_id="+d.ID, nil)
		st, _, body := who.upload(d.ID, "planted.txt", []byte("x"))
		if st != 404 {
			t.Errorf("%s upload into %s: %d %s, want 404", who.mail, d.Name, st, body)
		}
	}
	probe("alice's top level", "GET", "/folders/root?owner_id="+owner.ID, nil)
	probe("alice's recent", "GET", "/recent?owner_id="+owner.ID, nil)
	probe("alice's trash", "GET", "/trash?owner_id="+owner.ID, nil)
	probe("alice's search", "GET", "/search?owner_id="+owner.ID+"&q=secret", nil)
	probe("mkdir at alice's top level", "POST", "/folders", map[string]any{"name": "x", "owner_id": owner.ID})
	if st, _, body := who.uploadAs(owner.ID, "", "planted.txt", []byte("x")); st != 404 {
		t.Errorf("%s upload to alice's top level: %d %s", who.mail, st, body)
	}
}

func TestDefaultDenyIncludesAdministrators(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	w := newWorld(alice)
	alice.mustAddVersion(w.secret.ID, []byte("v2"))

	everyEndpointDenies(t, bob, alice, w)
	everyEndpointDenies(t, admin, alice, w)

	// Unchanged afterwards.
	if _, got, _ := alice.download(w.secret.ID); !bytes.Equal(got, []byte("v2")) {
		t.Errorf("alice's file changed: %q", got)
	}
	if _, l := alice.list(w.diary.ID); len(l.Files) != 1 || len(l.Folders) != 0 {
		t.Errorf("alice's diary changed: %+v", l)
	}
	// Their own top levels never mention her folders.
	for _, c := range []*client{bob, admin} {
		_, l := c.list("")
		if len(l.Folders)+len(l.Files) != 0 {
			t.Errorf("%s's own space shows other people's things: %+v", c.mail, l)
		}
	}
	// The old "browse everyone" listing is gone.
	if st, _, _ := bob.get("/library"); st != 404 {
		t.Errorf("/library: %d", st)
	}
}

func TestFolderSharingGivesReadOnlyAccessToThatFolderAndWhatIsBelowIt(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	carol := env.newClient("carol@example.com")
	w := newWorld(alice)

	if st := alice.shareFolder(w.projects.ID, bob); st != 204 {
		t.Fatalf("share: %d", st)
	}

	// Bob sees the folder, its files and subfolders, and the files below.
	st, l := bob.folderView(w.projects.ID)
	if st != 200 || len(l.Files) != 1 || len(l.Folders) != 1 {
		t.Fatalf("shared folder: %d %+v", st, l)
	}
	if l.Permissions.CanModify || l.Permissions.CanUpload || l.Owner.IsYou {
		t.Errorf("a shared view must be read-only: %+v", l.Permissions)
	}
	if st, _ := bob.folderView(w.plans.ID); st != 200 {
		t.Errorf("subfolder: %d", st)
	}
	if st, got, _ := bob.download(w.plan.ID); st != 200 || !bytes.Equal(got, w.planBody) {
		t.Errorf("file in subfolder: %d %q", st, got)
	}
	if st, got, _ := bob.download(w.readme.ID); st != 200 || !bytes.Equal(got, w.readmeBody) {
		t.Errorf("file in folder: %d %q", st, got)
	}
	if st, _ := bob.preview(w.readme.ID); st != 200 {
		t.Errorf("preview: %d", st)
	}
	// A folder created later below the share is covered too.
	later := alice.mustMkdir(w.plans.ID, "Later")
	if st, _ := bob.folderView(later.ID); st != 200 {
		t.Errorf("later subfolder: %d", st)
	}

	// Never any change, whatever the endpoint.
	for _, c := range []struct {
		label, m, p string
		body        any
	}{
		{"rename file", "PATCH", "/files/" + w.readme.ID, map[string]any{"name": "x"}},
		{"delete file", "DELETE", "/files/" + w.readme.ID, nil},
		{"rename folder", "PATCH", "/folders/" + w.projects.ID, map[string]any{"name": "x"}},
		{"delete folder", "DELETE", "/folders/" + w.plans.ID, nil},
		{"mkdir", "POST", "/folders", map[string]any{"name": "x", "parent_id": w.projects.ID}},
		{"move own folder in", "PATCH", "/folders/" + bob.mustMkdir("", "mine").ID, map[string]any{"parent_id": w.projects.ID}},
		{"versions", "GET", "/files/" + w.readme.ID + "/versions", nil},
		{"history", "GET", "/files/" + w.readme.ID + "/activity", nil},
		{"restore version", "POST", "/files/" + w.readme.ID + "/versions/1/restore", nil},
	} {
		st, b := bob.doJSON(c.m, c.p, c.body)
		if st != 403 && st != 404 {
			t.Errorf("%s: %d %s, want denied", c.label, st, b)
		}
	}
	if st, _, _ := bob.upload(w.projects.ID, "planted.txt", []byte("x")); st != 403 {
		t.Errorf("upload into shared folder: %d", st)
	}
	if st, _, _ := bob.addVersion(w.readme.ID, []byte("hijack")); st != 403 {
		t.Errorf("new version of shared file: %d", st)
	}
	if st, _ := bob.doJSON("GET", "/trash?owner_id="+alice.ID, nil); st != 404 && st != 403 {
		t.Errorf("alice's trash: %d", st)
	}

	// Copying a shared file puts a copy in bob's own space and never alters alice's.
	if st, b := bob.doJSON("POST", "/files/"+w.readme.ID+"/copy", map[string]any{}); st != 201 {
		t.Errorf("copy shared file: %d %s", st, b)
	}
	if _, l := bob.list(""); len(l.Files) != 1 || l.Files[0].Name != "readme.txt" {
		t.Errorf("bob's copy: %+v", l.Files)
	}

	// Nothing outside the share, nothing for anybody else.
	for _, id := range []string{w.diary.ID} {
		if st, _ := bob.folderView(id); st != 404 {
			t.Errorf("sibling folder: %d", st)
		}
	}
	if st, _, _ := bob.download(w.secret.ID); st != 404 {
		t.Errorf("file outside the share: %d", st)
	}
	if st, _ := bob.space(alice.ID); st != 404 {
		t.Errorf("alice's top level: %d", st)
	}
	for _, c := range []*client{carol, admin} {
		if st, _ := c.folderView(w.projects.ID); st != 404 {
			t.Errorf("%s sees the shared folder: %d", c.mail, st)
		}
		if st, _, _ := c.download(w.readme.ID); st != 404 {
			t.Errorf("%s downloads the shared file: %d", c.mail, st)
		}
	}
	if _, l := alice.list(w.projects.ID); len(l.Files) != 1 {
		t.Errorf("alice's folder changed: %+v", l)
	}
}

func TestSharedViewStartsAtTheSharedFolder(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	outer := alice.mustMkdir("", "Private Outer Name")
	shared := alice.mustMkdir(outer.ID, "Shared")
	inner := alice.mustMkdir(shared.ID, "Inner")
	alice.mustUpload(inner.ID, "needle.txt", []byte("n"))
	if st := alice.shareFolder(shared.ID, bob); st != 204 {
		t.Fatal(st)
	}

	st, l := bob.folderView(inner.ID)
	if st != 200 {
		t.Fatal(st)
	}
	names := []string{}
	for _, b := range l.Breadcrumbs {
		names = append(names, b.Name)
	}
	if strings.Join(names, "/") != "Shared/Inner" {
		t.Errorf("breadcrumbs leak the owner's layout: %v", names)
	}
	_, top := bob.folderView(shared.ID)
	if top.Folder == nil || top.Folder.ParentID != nil {
		t.Errorf("the shared root must not name its parent: %+v", top.Folder)
	}

	st, b := bob.doJSON("GET", "/search?folder_id="+shared.ID+"&q=needle", nil)
	if st != 200 || strings.Contains(string(b), "Private Outer Name") || !strings.Contains(string(b), `"/Shared/Inner"`) {
		t.Errorf("search results leak or lose their path: %d %s", st, b)
	}
}

func TestRevocationIsImmediateAndPrecise(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	carol := env.newClient("carol@example.com")
	w := newWorld(alice)
	alice.shareFolder(w.projects.ID, bob, carol)
	alice.shareFolder(w.diary.ID, bob)

	if st, b := alice.doJSON("DELETE", fmt.Sprintf("/share/folders/%s/users/%s", w.projects.ID, bob.ID), nil); st != 204 {
		t.Fatalf("revoke: %d %s", st, b)
	}
	if st, _, _ := bob.download(w.readme.ID); st != 404 {
		t.Errorf("bob still reads a revoked folder: %d", st)
	}
	if st, _ := bob.folderView(w.plans.ID); st != 404 {
		t.Errorf("bob still lists a revoked subfolder: %d", st)
	}
	// Revoking one person on one folder touches nobody and nothing else.
	if st, _, _ := carol.download(w.readme.ID); st != 200 {
		t.Errorf("carol lost access: %d", st)
	}
	if st, _, _ := bob.download(w.secret.ID); st != 200 {
		t.Errorf("bob lost his other share: %d", st)
	}
	// Revoking something that was never granted is a plain 404.
	if st, _ := alice.doJSON("DELETE", fmt.Sprintf("/share/folders/%s/users/%s", w.projects.ID, bob.ID), nil); st != 404 {
		t.Errorf("second revoke: %d", st)
	}
	// Trashing the folder closes it; the others are unaffected.
	if st, _ := alice.doJSON("DELETE", "/folders/"+w.diary.ID, nil); st != 204 {
		t.Fatal("trash")
	}
	if st, _, _ := bob.download(w.secret.ID); st != 404 {
		t.Errorf("trashed folder still readable: %d", st)
	}
}

func TestOnlyOwnersControlTheirShares(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	carol := env.newClient("carol@example.com")
	w := newWorld(alice)
	alice.shareFolder(w.projects.ID, bob)

	// Bob cannot pass alice's folder on, nor share any folder that is not his.
	if st := bob.shareFolder(w.projects.ID, carol); st != 404 {
		t.Errorf("re-sharing: %d", st)
	}
	if st := carol.shareFolder(w.projects.ID, carol); st != 404 && st != 422 {
		t.Errorf("sharing somebody else's folder with yourself: %d", st)
	}
	if st := admin.shareFolder(w.diary.ID, admin); st != 404 {
		t.Errorf("admin sharing alice's folder with themselves: %d", st)
	}
	// Nor remove her shares.
	if st, _ := bob.doJSON("DELETE", fmt.Sprintf("/share/folders/%s/users/%s", w.projects.ID, bob.ID), nil); st != 404 {
		t.Errorf("grantee revoking via the owner's endpoint: %d", st)
	}
	// Validation.
	if st := alice.shareFolder(w.projects.ID, alice); st != 422 {
		t.Errorf("sharing with yourself: %d", st)
	}
	if st, _ := alice.doJSON("POST", "/share/folders", map[string]any{"folder_id": w.projects.ID, "user_ids": []string{"00000000-0000-0000-0000-000000000000"}}); st != 404 {
		t.Errorf("unknown user: %d", st)
	}
	if st, _ := alice.doJSON("POST", "/share/folders", map[string]any{"folder_id": w.projects.ID, "user_ids": []string{}}); st != 422 {
		t.Errorf("no users: %d", st)
	}
	// The share lists show exactly the right people, and the directory shows no emails.
	var mine struct {
		Folders []struct {
			FolderID string `json:"folder_id"`
			Users    []struct {
				ID string `json:"id"`
			} `json:"users"`
		} `json:"folders"`
	}
	if st := alice.call("GET", "/share/mine", nil, &mine); st != 200 || len(mine.Folders) != 1 || len(mine.Folders[0].Users) != 1 || mine.Folders[0].Users[0].ID != bob.ID {
		t.Errorf("my shared folders: %d %+v", st, mine)
	}
	var wm struct {
		Owners []struct {
			Owner struct {
				ID string `json:"id"`
			} `json:"owner"`
			Folders []struct {
				ID string `json:"id"`
			} `json:"folders"`
		} `json:"owners"`
	}
	if st := bob.call("GET", "/share/with-me", nil, &wm); st != 200 || len(wm.Owners) != 1 || wm.Owners[0].Owner.ID != alice.ID || len(wm.Owners[0].Folders) != 1 {
		t.Errorf("shared with me: %d %+v", st, wm)
	}
	if st := carol.call("GET", "/share/with-me", nil, &wm); st != 200 || len(wm.Owners) != 0 {
		t.Errorf("carol sees shares that are not hers: %+v", wm)
	}
	if _, b, _ := bob.get("/share/users"); strings.Contains(string(b), `"email"`) {
		t.Errorf("the people list exposes email addresses: %s", b)
	}
}

func TestSharingKeysGiveWholeSpaceAccessAndNothingElse(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	carol := env.newClient("carol@example.com")
	w := newWorld(alice)

	if k := alice.currentKey(); k != "" {
		t.Fatalf("a key exists before one was generated: %q", k)
	}
	key := alice.generateKey()
	if !strings.HasPrefix(key, "pck_") || len(key) != 47 {
		t.Errorf("unexpected key shape: %q", key)
	}
	if alice.currentKey() != key {
		t.Error("the owner cannot read their own key back")
	}
	// A caller cannot pick a key.
	if st, _ := alice.doJSON("POST", "/share/key", map[string]any{"key": "pck_" + strings.Repeat("A", 43)}); st != 200 || alice.currentKey() == "pck_"+strings.Repeat("A", 43) {
		t.Error("a caller-supplied key was accepted")
	}
	key = alice.currentKey()
	if st, _ := alice.doJSON("PUT", "/share/key", map[string]any{"key": "pck_x"}); st != 404 && st != 405 {
		t.Errorf("keys must not be editable: %d", st)
	}

	// Before redeeming: nothing. After: everything, read-only.
	if st, _, _ := bob.download(w.secret.ID); st != 404 {
		t.Fatalf("before the key: %d", st)
	}
	if st, b := bob.redeem(key); st != 200 {
		t.Fatalf("redeem: %d %s", st, b)
	}
	st, top := bob.space(alice.ID)
	if st != 200 || len(top.Folders) != 2 || top.Permissions.CanModify {
		t.Fatalf("whole space: %d %+v", st, top)
	}
	for _, f := range []fileDTO{w.plan, w.readme, w.secret} {
		if st, _, _ := bob.download(f.ID); st != 200 {
			t.Errorf("key holder cannot read %s: %d", f.Name, st)
		}
	}
	later := alice.mustMkdir("", "Created after redeeming")
	if st, _ := bob.folderView(later.ID); st != 200 {
		t.Errorf("a key opens folders created later: %d", st)
	}
	if st, _ := bob.doJSON("DELETE", "/files/"+w.secret.ID, nil); st != 403 {
		t.Errorf("key holder deleting: %d", st)
	}
	if st, _, _ := bob.upload(w.diary.ID, "x.txt", []byte("x")); st != 403 {
		t.Errorf("key holder uploading: %d", st)
	}
	if st, _ := bob.doJSON("GET", "/files/"+w.secret.ID+"/versions", nil); st != 403 {
		t.Errorf("key holder reading versions: %d", st)
	}
	if st, _, _ := carol.download(w.secret.ID); st != 404 {
		t.Errorf("a key opens doors for the person who redeemed it only: %d", st)
	}

	// Bad keys all look the same, and guessing is rate limited.
	for _, bad := range []string{"", "nonsense", "pck_" + strings.Repeat("A", 43), key + "x", strings.ToUpper(key)} {
		st, b := carol.redeem(bad)
		if st != 404 || errCode(b) != "invalid_key" {
			t.Errorf("redeem %q: %d %s", bad, st, b)
		}
	}
	if st, _ := alice.redeem(key); st != 404 {
		t.Errorf("redeeming your own key: %d", st)
	}
	limited := false
	for i := 0; i < 15; i++ {
		if st, _ := carol.redeem("pck_" + strings.Repeat("B", 43)); st == 429 {
			limited = true
		}
	}
	if !limited {
		t.Error("key guessing is not rate limited")
	}
	if st, _ := carol.redeem(key); st != 429 {
		t.Errorf("a blocked guesser could still redeem: %d", st)
	}
}

func TestRegeneratingAKeyInvalidatesItAtOnceButKeepsExplicitShares(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	carol := env.newClient("carol@example.com")
	w := newWorld(alice)
	old := alice.generateKey()
	bob.redeem(old)
	alice.shareFolder(w.projects.ID, bob)
	alice.shareFolder(w.diary.ID, carol)

	fresh := alice.generateKey()
	if fresh == old {
		t.Fatal("regenerating returned the same key")
	}
	if alice.currentKey() != fresh {
		t.Error("the new key is not the current key")
	}
	if st, _, _ := bob.download(w.secret.ID); st != 404 {
		t.Errorf("the old key still works: %d", st)
	}
	if st, _ := bob.space(alice.ID); st != 404 {
		t.Errorf("the old key still opens the top level: %d", st)
	}
	if st, _, _ := bob.download(w.readme.ID); st != 200 {
		t.Errorf("an explicit share was lost when the key changed: %d", st)
	}
	if st, _, _ := carol.download(w.secret.ID); st != 200 {
		t.Errorf("another person's explicit share was lost: %d", st)
	}
	if st, _ := carol.redeem(old); st != 404 {
		t.Errorf("redeeming the old key: %d", st)
	}
	if st, b := carol.redeem(fresh); st != 200 {
		t.Errorf("redeeming the new key: %d %s", st, b)
	}
}

func TestOwnersCanRevokeKeyHoldersAndAllFoldersShares(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	carol := env.newClient("carol@example.com")
	w := newWorld(alice)
	bob.redeem(alice.generateKey())
	if st := alice.shareAll(carol); st != 204 {
		t.Fatal(st)
	}
	var mine struct {
		All []struct {
			ID string `json:"id"`
		} `json:"all_folders"`
		Keys []struct {
			ID string `json:"id"`
		} `json:"key_holders"`
	}
	alice.call("GET", "/share/mine", nil, &mine)
	if len(mine.All) != 1 || mine.All[0].ID != carol.ID || len(mine.Keys) != 1 || mine.Keys[0].ID != bob.ID {
		t.Fatalf("lists: %+v", mine)
	}
	if st, _ := alice.doJSON("DELETE", "/share/key-holders/"+bob.ID, nil); st != 204 {
		t.Fatal("revoke key holder")
	}
	if st, _, _ := bob.download(w.secret.ID); st != 404 {
		t.Errorf("revoked key holder: %d", st)
	}
	if st, _, _ := carol.download(w.secret.ID); st != 200 {
		t.Errorf("revoking bob touched carol: %d", st)
	}
	if st, _ := alice.doJSON("DELETE", "/share/all/users/"+carol.ID, nil); st != 204 {
		t.Fatal("revoke all-folders share")
	}
	if st, _, _ := carol.download(w.secret.ID); st != 404 {
		t.Errorf("revoked all-folders share: %d", st)
	}
	// Redeeming again brings the key holder back: the key is still valid until it is regenerated.
	if st, _ := bob.redeem(alice.currentKey()); st != 200 {
		t.Error("re-redeem")
	}
}

func TestAdministratorsSeeRelationshipsButNeverKeysOrFiles(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	carol := env.newClient("carol@example.com")
	w := newWorld(alice)
	key := alice.generateKey()
	bob.redeem(key)
	alice.shareFolder(w.projects.ID, carol)

	var rel struct {
		Relations []struct {
			ID, Kind, Via string
			Owner         struct{ ID, DisplayName string } `json:"owner"`
			Folder        *struct{ ID, Name string }       `json:"folder"`
			Grantee       struct{ ID string }              `json:"grantee"`
		} `json:"relations"`
	}
	if st := admin.call("GET", "/admin/sharing", nil, &rel); st != 200 || len(rel.Relations) != 2 {
		t.Fatalf("admin list: %d %+v", st, rel)
	}
	if st, _ := bob.doJSON("GET", "/admin/sharing", nil); st != 403 {
		t.Errorf("a non-admin reads relationships: %d", st)
	}

	// The key is in no administrator response, nor in the audit log, and the admin cannot read the shared files either.
	for _, p := range []string{"/admin/sharing", "/admin/users", "/admin/users/" + alice.ID, "/admin/audit?limit=200", "/admin/activity?limit=200"} {
		if _, b, _ := admin.get(p); strings.Contains(string(b), key) {
			t.Errorf("%s exposes a sharing key", p)
		}
	}
	if st, _, _ := admin.download(w.readme.ID); st != 404 {
		t.Errorf("admin reads a file that is shared with others: %d", st)
	}
	_, b, _ := admin.get("/admin/activity?limit=200")
	if strings.Contains(string(b), "readme.txt") || strings.Contains(string(b), "secret.txt") {
		t.Errorf("the admin activity feed leaks file names: %s", b)
	}

	// Revoke through the admin view; the audit log records who did it.
	var relID, relKind string
	for _, r := range rel.Relations {
		if r.Kind == "folder" {
			relID, relKind = r.ID, r.Kind
		}
	}
	if st, b := admin.doJSON("DELETE", "/admin/sharing/"+relKind+"/"+relID, nil); st != 204 {
		t.Fatalf("admin revoke: %d %s", st, b)
	}
	if st, _, _ := carol.download(w.readme.ID); st != 404 {
		t.Errorf("revoked by admin but still readable: %d", st)
	}
	if st, _, _ := bob.download(w.readme.ID); st != 200 {
		t.Errorf("an unrelated key grant was affected: %d", st)
	}
	if st, _ := admin.doJSON("DELETE", "/admin/sharing/"+relKind+"/"+relID, nil); st != 404 {
		t.Errorf("revoking twice: %d", st)
	}

	// Grant on a user's behalf: a folder, then the whole space. Never to the administrator themselves.
	if st, b := admin.doJSON("POST", "/admin/sharing", map[string]any{"owner_id": alice.ID, "grantee_id": carol.ID, "folder_id": w.diary.ID}); st != 204 {
		t.Fatalf("admin grant: %d %s", st, b)
	}
	if st, _, _ := carol.download(w.secret.ID); st != 200 {
		t.Errorf("granted on alice's behalf but unreadable: %d", st)
	}
	if st, _, _ := carol.download(w.readme.ID); st != 404 {
		t.Errorf("a one-folder grant opened more: %d", st)
	}
	if st, _ := admin.doJSON("POST", "/admin/sharing", map[string]any{"owner_id": alice.ID, "grantee_id": admin.ID, "folder_id": w.diary.ID}); st != 403 {
		t.Errorf("admin granting themselves alice's folder: %d", st)
	}
	if st, _ := admin.doJSON("POST", "/admin/sharing", map[string]any{"owner_id": alice.ID, "grantee_id": admin.ID}); st != 403 {
		t.Errorf("admin granting themselves alice's whole space: %d", st)
	}
	if st, _ := bob.doJSON("POST", "/admin/sharing", map[string]any{"owner_id": alice.ID, "grantee_id": bob.ID}); st != 403 {
		t.Errorf("non-admin granting: %d", st)
	}
	if st, _ := admin.doJSON("POST", "/admin/sharing", map[string]any{"owner_id": alice.ID, "grantee_id": carol.ID, "folder_id": w.secret.ID}); st != 404 {
		t.Errorf("granting a file id as a folder: %d", st)
	}
	if st, _ := admin.doJSON("POST", "/admin/sharing", map[string]any{"owner_id": bob.ID, "grantee_id": carol.ID, "folder_id": w.diary.ID}); st != 404 {
		t.Errorf("granting somebody else's folder on bob's behalf: %d", st)
	}

	// Administrators can regenerate a key, which ends the old one. The new one is not in the response, but its owner can read it.
	st, body := admin.doJSON("POST", "/admin/users/"+alice.ID+"/sharing-key/regenerate", nil)
	if st != 204 || len(body) != 0 {
		t.Fatalf("admin regenerate: %d %s", st, body)
	}
	fresh := alice.currentKey()
	if fresh == "" || fresh == key {
		t.Errorf("owner's key after an admin regenerated it: %q", fresh)
	}
	if st, _, _ := bob.download(w.readme.ID); st != 404 {
		t.Errorf("old key survived the admin's regeneration: %d", st)
	}
	for _, p := range []string{"/admin/sharing", "/admin/audit?limit=200"} {
		if _, b, _ := admin.get(p); strings.Contains(string(b), fresh) || strings.Contains(string(b), key) {
			t.Errorf("%s exposes a key after regeneration", p)
		}
	}
	if st, _ := admin.doJSON("POST", "/admin/users/00000000-0000-0000-0000-000000000000/sharing-key/regenerate", nil); st != 404 {
		t.Errorf("regenerating for nobody: %d", st)
	}
	if st, _ := bob.doJSON("POST", "/admin/users/"+alice.ID+"/sharing-key/regenerate", nil); st != 403 {
		t.Errorf("non-admin regenerating: %d", st)
	}

	// Every administrative permission change is in the audit log, and nothing in it is a key.
	var entries struct {
		Items []struct {
			Event  string         `json:"event"`
			Actor  *string        `json:"actor_id"`
			Detail map[string]any `json:"detail"`
		} `json:"entries"`
	}
	if st := admin.call("GET", "/admin/audit?event=admin.&limit=200", nil, &entries); st != 200 {
		t.Fatalf("audit: %d", st)
	}
	seen := map[string]int{}
	for _, e := range entries.Items {
		seen[e.Event]++
		if e.Actor == nil || *e.Actor != admin.ID {
			t.Errorf("%s not attributed to the administrator: %+v", e.Event, e)
		}
	}
	for ev, n := range map[string]int{"admin.share_granted": 1, "admin.share_revoked": 1, "admin.key_regenerated": 1} {
		if seen[ev] != n {
			t.Errorf("audit %s: %d entries, want %d (%v)", ev, seen[ev], n, seen)
		}
	}
	_ = url.Values{}
	_ = json.Marshal
}

// Desktop sync only ever works on the device owner's own files, even for folders that others have shared with them.
func TestSyncStaysWithinTheDeviceOwnersOwnFiles(t *testing.T) {
	env := newEnv(t, 1<<30)
	admin := env.newClient("admin@example.com")
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	w := newWorld(alice)
	alice.shareFolder(w.projects.ID, bob)
	bob.redeem(alice.generateKey())

	for _, c := range []*client{bob, admin} {
		dev := c.registerDevice(c.mail + " laptop")
		if page := dev.changes(0); len(page.Entries) != 0 {
			t.Errorf("%s's device is told about alice's files: %+v", c.mail, page.Entries)
		}
		for _, id := range []string{w.readme.ID, w.secret.ID} {
			if st, _, _ := dev.read(id); st != 404 {
				t.Errorf("%s's device reads alice's file: %d", c.mail, st)
			}
			if st, _, _ := dev.put(id, 1, []byte("overwrite")); st != 404 {
				t.Errorf("%s's device overwrites alice's file: %d", c.mail, st)
			}
			if st, _ := dev.jsonCall("DELETE", "/sync/files/"+id, nil, nil); st != 404 {
				t.Errorf("%s's device deletes alice's file: %d", c.mail, st)
			}
		}
		if st, _ := dev.jsonCall("DELETE", "/sync/folders/"+w.projects.ID, nil, nil); st != 404 {
			t.Errorf("%s's device deletes alice's folder: %d", c.mail, st)
		}
		pid := w.projects.ID
		if st, _, _ := dev.create(&pid, "planted.txt", []byte("x")); st != 404 {
			t.Errorf("%s's device plants a file in alice's folder: %d", c.mail, st)
		}
	}
	if _, got, _ := alice.download(w.readme.ID); !bytes.Equal(got, w.readmeBody) {
		t.Errorf("alice's file changed: %q", got)
	}
}

// If the secret protecting stored keys is replaced (a restore onto a new machine), a key can no longer be shown, but the old key keeps working
// until its owner generates a new one; nothing errors.
func TestKeyStaysUsableWhenItsSecretIsLost(t *testing.T) {
	env := newEnv(t, 1<<30)
	alice := env.newClient("alice@example.com")
	bob := env.newClient("bob@example.com")
	w := newWorld(alice)
	key := alice.generateKey()
	if _, err := env.pool.Exec(context.Background(), `UPDATE sharing_keys SET key_enc = '\x00112233445566778899aabbccddeeff00112233'::bytea`); err != nil {
		t.Fatal(err)
	}
	if got := alice.currentKey(); got != "" {
		t.Errorf("an unreadable key was shown: %q", got)
	}
	if st, b := bob.redeem(key); st != 200 {
		t.Fatalf("the key stopped working: %d %s", st, b)
	}
	if st, _, _ := bob.download(w.readme.ID); st != 200 {
		t.Errorf("key holder cannot read: %d", st)
	}
	fresh := alice.generateKey()
	if alice.currentKey() != fresh || fresh == key {
		t.Error("regenerating did not recover")
	}
}
