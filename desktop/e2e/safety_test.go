package e2e

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/desktop/internal/engine"
)

func TestAnUnmountedOrReplacedFolderIsNeverReadAsMassDeletion(t *testing.T) {
	srv, acct, a, b := pair(t)
	for _, f := range []string{"a.txt", "b.txt", "dir/c.txt"} {
		a.Write(f, "precious "+f)
	}
	converge(t, 20*time.Second, a, b)
	before := acct.serverTree(srv.URL)
	a.Stop()

	if err := os.RemoveAll(a.root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(a.root, 0o755); err != nil {
		t.Fatal(err)
	}
	err := a.StartExpectingExit(15 * time.Second)
	if !errors.Is(err, engine.ErrFolderIdentity) {
		t.Fatalf("Run returned %v, want ErrFolderIdentity", err)
	}
	if diff(before, acct.serverTree(srv.URL)) != "" {
		t.Fatalf("the server lost data:\n  %s", diff(before, acct.serverTree(srv.URL)))
	}
	converge(t, 10*time.Second, b, b)
	if !b.Exists("a.txt") {
		t.Error("the other device lost a file")
	}
}

func TestARestoredFolderIsAcceptedOnlyOnRequest(t *testing.T) {
	srv, acct, a, b := pair(t)
	a.Write("keep.txt", "k")
	a.Write("dir/also.txt", "a")
	converge(t, 20*time.Second, a, b)
	before := acct.serverTree(srv.URL)
	a.Stop()
	// Restored from a backup that did not include hidden folders: content is present, the marker is not.
	if err := os.RemoveAll(a.path(".pcsync")); err != nil {
		t.Fatal(err)
	}
	if err := a.StartExpectingExit(10 * time.Second); !errors.Is(err, engine.ErrFolderIdentity) {
		t.Fatalf("without confirmation: %v", err)
	}
	a.tcfg.acceptFolder = true
	a.Start()
	idle(t, a, 30*time.Second)
	if diff(before, acct.serverTree(srv.URL)) != "" {
		t.Errorf("accepting a restored folder changed the server:\n  %s", diff(before, acct.serverTree(srv.URL)))
	}
	converge(t, 15*time.Second, a, b)
}

func TestARevokedDeviceStopsAndTouchesNothing(t *testing.T) {
	srv, acct, a, b := pair(t)
	a.Write("x.txt", "x")
	converge(t, 20*time.Second, a, b)
	if st, body := acct.webCall("DELETE", "/sync/devices/"+b.devID, nil, nil); st != 204 {
		t.Fatalf("revoke: %d %s", st, body)
	}
	waitFor(t, 40*time.Second, "the revoked device to stop", func() bool { return b.Engine().Status().State == "error" })
	if msg := b.Engine().Status().LastError; msg == "" {
		t.Error("the user is not told why synchronization stopped")
	}

	b.Write("after-revoke.txt", "should never reach the server")
	time.Sleep(2 * time.Second)
	if _, ok := acct.serverTree(srv.URL)["after-revoke.txt"]; ok {
		t.Error("a revoked device uploaded a file")
	}
	if got, _ := b.Read("x.txt"); got != "x" {
		t.Error("revocation must not delete local files")
	}
}
