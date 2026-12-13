package e2e

import (
	"fmt"
	"testing"
	"time"
)

func TestRenamesAndMovesKeepIdentityAndTransferNothing(t *testing.T) {
	srv, acct, a, b := pair(t)
	a.Write("report.txt", "the report")
	a.Write("photos/2024/a.jpg", string(randBytes(3000)))
	a.Write("photos/2024/b.jpg", string(randBytes(4000)))
	a.Write("photos/c.jpg", string(randBytes(5000)))
	a.Mkdir("archive")
	converge(t, 20*time.Second, a, b)
	idle(t, a, 10*time.Second)
	idle(t, b, 10*time.Second)
	_, before := acct.serverEntries(srv.URL)
	ca, cb := a.Engine().Status().Counters, b.Engine().Status().Counters

	a.Rename("report.txt", "final report.txt")
	a.Rename("photos/c.jpg", "archive/c.jpg")
	a.Rename("photos", "pictures")
	converge(t, 30*time.Second, a, b)
	idle(t, a, 10*time.Second)
	idle(t, b, 10*time.Second)

	if !b.Exists("pictures/2024/a.jpg") || !b.Exists("archive/c.jpg") || !b.Exists("final report.txt") || b.Exists("photos") || b.Exists("report.txt") {
		t.Fatalf("structure on the second device: %v", keysOf(b.Tree()))
	}
	_, after := acct.serverEntries(srv.URL)
	for old, new := range map[string]string{
		"report.txt": "final report.txt", "photos/c.jpg": "archive/c.jpg", "photos": "pictures",
		"photos/2024": "pictures/2024", "photos/2024/a.jpg": "pictures/2024/a.jpg", "photos/2024/b.jpg": "pictures/2024/b.jpg",
	} {
		if before[old] == "" || after[new] != before[old] {
			t.Errorf("%s -> %s: server id %q became %q; a rename must keep the item's identity (and its history and share links)", old, new, before[old], after[new])
		}
	}
	if na, nb := a.Engine().Status().Counters, b.Engine().Status().Counters; na.Uploaded != ca.Uploaded || nb.Downloaded != cb.Downloaded {
		t.Errorf("renames transferred content: uploads %d->%d, downloads %d->%d", ca.Uploaded, na.Uploaded, cb.Downloaded, nb.Downloaded)
	}
	if n := versionCount(t, acct, after["pictures/2024/a.jpg"]); n != 1 {
		t.Errorf("a rename created versions: %d", n)
	}
	matchesServer(t, 15*time.Second, a, acct, srv.URL)
}

func TestRemoteRenamesAndMovesAreAppliedInPlace(t *testing.T) {
	_, _, a, b := pair(t)
	a.Write("one/x.txt", "x")
	a.Write("one/y.txt", "y")
	a.Mkdir("two")
	converge(t, 20*time.Second, a, b)
	cb := b.Engine().Status().Counters
	a.Rename("one/x.txt", "two/moved.txt")
	a.Rename("one", "uno")
	converge(t, 30*time.Second, a, b)
	if got, _ := b.Read("two/moved.txt"); got != "x" {
		t.Errorf("moved file: %q", got)
	}
	if got, _ := b.Read("uno/y.txt"); got != "y" {
		t.Errorf("renamed folder content: %q", got)
	}
	if n := b.Engine().Status().Counters.Downloaded; n != cb.Downloaded {
		t.Errorf("renames were applied by downloading again (%d -> %d)", cb.Downloaded, n)
	}
}

func TestRenameOnOneDeviceAndEditOnAnotherAreBothKept(t *testing.T) {
	for _, order := range []string{"rename first", "edit first"} {
		t.Run(order, func(t *testing.T) {
			srv, acct, a, b := pair(t)
			a.Write("draft.txt", "version one")
			converge(t, 20*time.Second, a, b)
			a.Engine().Pause()
			b.Engine().Pause()
			b.Rename("draft.txt", "final.txt")
			a.Write("draft.txt", "version two, edited elsewhere")
			time.Sleep(300 * time.Millisecond)
			first, second := b, a
			if order == "edit first" {
				first, second = a, b
			}
			first.Engine().Resume()
			time.Sleep(1500 * time.Millisecond)
			second.Engine().Resume()
			converge(t, 40*time.Second, a, b)
			idle(t, a, 15*time.Second)
			idle(t, b, 15*time.Second)
			for _, d := range []*device{a, b} {
				if got, _ := d.Read("final.txt"); got != "version two, edited elsewhere" {
					t.Errorf("%s: final.txt = %q (the rename and the edit must both survive)", d.name, got)
				}
				if d.Exists("draft.txt") {
					t.Errorf("%s: old name still present", d.name)
				}
				if cs := copies(d); len(cs) != 0 {
					t.Errorf("%s: a rename plus an edit is not a conflict, but there are copies: %v", d.name, cs)
				}
			}
			matchesServer(t, 15*time.Second, a, acct, srv.URL)
		})
	}
}

func TestMovingAFolderWithManyFilesIsCheap(t *testing.T) {
	srv, acct, a, b := pair(t)
	for i := 0; i < 60; i++ {
		a.Write(fmt.Sprintf("big/sub%d/f%d.txt", i%6, i), fmt.Sprintf("content %d", i))
	}
	converge(t, 60*time.Second, a, b)
	idle(t, a, 20*time.Second)
	ca := a.Engine().Status().Counters
	_, before := acct.serverEntries(srv.URL)
	a.Rename("big", "moved/deep/big")
	converge(t, 40*time.Second, a, b)
	_, after := acct.serverEntries(srv.URL)
	if before["big"] != after["moved/deep/big"] {
		t.Error("the folder lost its identity")
	}
	if a.Engine().Status().Counters.Uploaded != ca.Uploaded {
		t.Error("re-uploaded files that were only moved")
	}
}

func keysOf(m map[string]string) []string {
	var k []string
	for p := range m {
		k = append(k, p)
	}
	return k
}
