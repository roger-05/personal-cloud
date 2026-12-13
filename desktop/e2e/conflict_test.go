package e2e

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func copies(d *device) []string {
	var out []string
	for p, h := range d.Tree() {
		if strings.Contains(p, "(conflicted copy") && h != "" {
			out = append(out, p)
		}
	}
	return out
}

func hasContent(d *device, content string) bool {
	want := sha(content)
	for _, h := range d.Tree() {
		if h == want {
			return true
		}
	}
	return false
}

func versionCount(t *testing.T, acct *account, id string) int {
	t.Helper()
	var out struct {
		Versions []struct{} `json:"versions"`
	}
	if st, b := acct.webCall("GET", "/files/"+id+"/versions", nil, &out); st != 200 {
		t.Fatalf("versions: %d %s", st, b)
	}
	return len(out.Versions)
}

func editBoth(t *testing.T, srv *server, acct *account, a, b *device, name string) {
	t.Helper()
	a.Write(name, "base")
	converge(t, 15*time.Second, a, b)
	a.Engine().Pause()
	b.Engine().Pause()
	a.Write(name, "edit from A")
	b.Write(name, "edit from B")
	time.Sleep(300 * time.Millisecond)
	a.Engine().Resume()
	waitFor(t, 15*time.Second, "A's edit to reach the server", func() bool {
		return acct.serverTree(srv.URL)[name] == sha("edit from A")
	})
	b.Engine().Resume()
}

func TestSimultaneousEditsKeepBothVersionsAndResolveEverywhere(t *testing.T) {
	srv, acct, a, b := pair(t)
	editBoth(t, srv, acct, a, b, "doc.txt")
	converge(t, 20*time.Second, a, b)

	for _, d := range []*device{a, b} {
		if got, _ := d.Read("doc.txt"); got != "edit from A" {
			t.Errorf("%s: doc.txt = %q", d.name, got)
		}
	}

	for _, d := range []*device{a, b} {
		cs := copies(d)
		if len(cs) != 1 {
			t.Fatalf("%s: conflict copies = %v, want exactly one", d.name, cs)
		}
		if got, _ := d.Read(cs[0]); got != "edit from B" {
			t.Errorf("%s: the preserved copy holds %q, want B's edit", d.name, got)
		}
	}
	open := b.Conflicts()
	if len(open) != 1 || open[0].Kind != "edit-edit" || open[0].Path != "doc.txt" || open[0].CopyPath == "" {
		t.Fatalf("the user must be told: %+v", open)
	}
	if n := len(a.Conflicts()); n != 0 {
		t.Errorf("the device whose edit won has no conflict to resolve, has %d", n)
	}

	_, ids := acct.serverEntries(srv.URL)
	if n := versionCount(t, acct, ids["doc.txt"]); n != 2 {
		t.Errorf("history of doc.txt has %d versions, want 2 (base + A)", n)
	}

	if err := b.Engine().ResolveConflict(open[0].ID, "keep-local"); err != nil {
		t.Fatal(err)
	}
	converge(t, 20*time.Second, a, b)
	for _, d := range []*device{a, b} {
		if got, _ := d.Read("doc.txt"); got != "edit from B" {
			t.Errorf("%s: after keep-local doc.txt = %q", d.name, got)
		}
		if cs := copies(d); len(cs) != 0 {
			t.Errorf("%s: conflict copy still present: %v", d.name, cs)
		}
	}
	if n := versionCount(t, acct, ids["doc.txt"]); n != 3 {
		t.Errorf("history has %d versions after keep-local, want 3 (A's version must stay recoverable)", n)
	}
	if left := b.Conflicts(); len(left) != 0 {
		t.Errorf("conflict still open after resolving: %+v", left)
	}
	matchesServer(t, 15*time.Second, a, acct, srv.URL)
}

func TestResolveKeepRemoteRemovesTheCopyEverywhere(t *testing.T) {
	srv, acct, a, b := pair(t)
	editBoth(t, srv, acct, a, b, "notes.txt")
	converge(t, 20*time.Second, a, b)
	open := b.Conflicts()
	if len(open) != 1 {
		t.Fatalf("conflicts: %+v", open)
	}
	if err := b.Engine().ResolveConflict(open[0].ID, "keep-remote"); err != nil {
		t.Fatal(err)
	}
	converge(t, 20*time.Second, a, b)
	for _, d := range []*device{a, b} {
		if got, _ := d.Read("notes.txt"); got != "edit from A" {
			t.Errorf("%s: %q", d.name, got)
		}
		if cs := copies(d); len(cs) != 0 {
			t.Errorf("%s: copy remains: %v", d.name, cs)
		}
	}
	// Discarded locally means moved to the trash folder, not destroyed.
	if !hasTrashed(b, "edit from B") {
		t.Error("the discarded copy must remain recoverable in the local trash folder")
	}
	if err := b.Engine().ResolveConflict(open[0].ID, "keep-both"); err == nil {
		t.Error("resolving the same conflict twice must be refused")
	}
}

func hasTrashed(d *device, content string) bool {
	found := false
	trash := d.path(".pcsync/trash")
	walk(trash, func(p string) {
		if b, ok := readFile(p); ok && b == content {
			found = true
		}
	})
	return found
}

// Both devices edit the same file at the same instant, with the network healthy: whichever reaches the server first wins the name, and the...
func TestRacingEditsNeverLoseAByte(t *testing.T) {
	_, _, a, b := pair(t)
	a.Write("race.txt", "start")
	converge(t, 15*time.Second, a, b)
	for round := 0; round < 6; round++ {
		ca, cb := fmt.Sprintf("round %d from A", round), fmt.Sprintf("round %d from B", round)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); a.Write("race.txt", ca) }()
		go func() { defer wg.Done(); b.Write("race.txt", cb) }()
		wg.Wait()
		converge(t, 30*time.Second, a, b)
		idle(t, a, 15*time.Second)
		idle(t, b, 15*time.Second)
		converge(t, 15*time.Second, a, b)
		for _, c := range []string{ca, cb} {
			if !hasContent(a, c) || !hasContent(b, c) {
				t.Fatalf("round %d: %q was lost.\nlaptop:  %v\ndesktop: %v", round, c, a.Tree(), b.Tree())
			}
		}

		for _, cp := range copies(a) {
			a.Remove(cp)
		}
		converge(t, 15*time.Second, a, b)
	}
}

func TestDeletingWhatAnotherDeviceEditedKeepsTheEdit(t *testing.T) {
	srv, acct, a, b := pair(t)
	a.Write("shared.txt", "original")
	converge(t, 15*time.Second, a, b)

	a.Engine().Pause()
	b.Engine().Pause()
	b.Remove("shared.txt")
	a.Write("shared.txt", "important new work")
	time.Sleep(300 * time.Millisecond)
	a.Engine().Resume()
	waitFor(t, 15*time.Second, "A's edit on the server", func() bool { return acct.serverTree(srv.URL)["shared.txt"] == sha("important new work") })
	b.Engine().Resume()
	converge(t, 20*time.Second, a, b)
	for _, d := range []*device{a, b} {
		if got, _ := d.Read("shared.txt"); got != "important new work" {
			t.Errorf("%s: the edit was destroyed by a delete: %q", d.name, got)
		}
	}

	a.Engine().Pause()
	b.Engine().Pause()
	a.Remove("shared.txt")
	b.Write("shared.txt", "edited after the other side deleted")
	time.Sleep(300 * time.Millisecond)
	a.Engine().Resume()
	waitFor(t, 15*time.Second, "the delete on the server", func() bool { _, ok := acct.serverTree(srv.URL)["shared.txt"]; return !ok })
	b.Engine().Resume()
	converge(t, 20*time.Second, a, b)
	for _, d := range []*device{a, b} {
		if got, _ := d.Read("shared.txt"); got != "edited after the other side deleted" {
			t.Errorf("%s: a delete destroyed an unsaved edit: %q", d.name, got)
		}
	}
	matchesServer(t, 15*time.Second, b, acct, srv.URL)
}

func TestFolderDeletedElsewhereKeepsLocalFilesItHasNeverSynced(t *testing.T) {
	srv, acct, a, b := pair(t)
	a.Write("proj/old.txt", "old")
	converge(t, 15*time.Second, a, b)

	b.Engine().Pause()
	a.Remove("proj")
	waitFor(t, 15*time.Second, "proj to disappear from the server", func() bool { _, ok := acct.serverTree(srv.URL)["proj"]; return !ok })
	b.Write("proj/brand-new.txt", "created while the folder was being deleted elsewhere")
	time.Sleep(300 * time.Millisecond)
	b.Engine().Resume()
	converge(t, 20*time.Second, a, b)
	for _, d := range []*device{a, b} {
		if got, _ := d.Read("proj/brand-new.txt"); got != "created while the folder was being deleted elsewhere" {
			t.Errorf("%s lost a file that no one had ever seen: %q", d.name, got)
		}
		if d.Exists("proj/old.txt") {
			t.Errorf("%s: the deleted file came back", d.name)
		}
	}
	matchesServer(t, 15*time.Second, b, acct, srv.URL)
}
