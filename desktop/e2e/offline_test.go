package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func viaProxy(t *testing.T) (*server, *account, *device, *device, *proxy) {
	t.Helper()
	srv := startServer(t)
	acct := srv.register("alice@example.com", "correct horse battery")
	px := newProxy(t, srv.addr)
	a := newDevice(t, acct, "laptop", defaultTuning)
	tn := defaultTuning
	tn.proxyServer = px.URL()
	b := newDevice(t, acct, "desktop", tn)
	a.Start()
	b.Start()
	return srv, acct, a, b, px
}

func TestChangesMadeWhileTheClientWasNotRunningMergeOnRestart(t *testing.T) {
	srv, acct, a, b := pair(t)
	for i := 1; i <= 6; i++ {
		a.Write(fmt.Sprintf("f%d.txt", i), fmt.Sprintf("original %d", i))
	}
	a.Write("dir/inner.txt", "inner")
	converge(t, 20*time.Second, a, b)

	b.Stop()

	a.Write("f1.txt", "edited on laptop")
	a.Remove("f2.txt")
	a.Rename("f3.txt", "renamed-on-laptop.txt")
	a.Write("new-on-laptop.txt", "n")

	b.Write("f4.txt", "edited on desktop")
	b.Remove("f5.txt")
	b.Write("new-on-desktop.txt", "d")
	b.Mkdir("new-dir-on-desktop")

	b.Start()
	converge(t, 30*time.Second, a, b)
	for _, c := range []struct{ file, want string }{
		{"f1.txt", "edited on laptop"}, {"f4.txt", "edited on desktop"}, {"new-on-laptop.txt", "n"},
		{"new-on-desktop.txt", "d"}, {"renamed-on-laptop.txt", "original 3"},
	} {
		for _, d := range []*device{a, b} {
			if got, _ := d.Read(c.file); got != c.want {
				t.Errorf("%s: %s = %q, want %q", d.name, c.file, got, c.want)
			}
		}
	}
	for _, d := range []*device{a, b} {
		for _, gone := range []string{"f2.txt", "f3.txt", "f5.txt"} {
			if d.Exists(gone) {
				t.Errorf("%s: %s should be gone", d.name, gone)
			}
		}
		if !d.Exists("new-dir-on-desktop") {
			t.Errorf("%s: missing the folder created offline", d.name)
		}
	}
	matchesServer(t, 15*time.Second, b, acct, srv.URL)
}

func TestOutageQueuesLocalChangesAndSynchronizationResumes(t *testing.T) {
	srv, acct, a, b, px := viaProxy(t)
	a.Write("base.txt", "base")
	b.Write("also-base.txt", "base2")
	converge(t, 20*time.Second, a, b)

	px.Down()
	b.Write("offline-new.txt", "written with no network")
	b.Write("base.txt", "edited with no network")
	b.Remove("also-base.txt")
	a.Write("from-a-meanwhile.txt", "a")

	waitFor(t, 20*time.Second, "the desktop to notice it is offline", func() bool {
		return b.Engine().Status().State == "offline"
	})

	if got, _ := b.Read("offline-new.txt"); got != "written with no network" {
		t.Fatalf("local file damaged: %q", got)
	}
	if b.Exists("from-a-meanwhile.txt") {
		t.Fatal("cannot have received a file with no network")
	}

	px.Up()
	converge(t, 40*time.Second, a, b)
	for _, d := range []*device{a, b} {
		if got, _ := d.Read("base.txt"); got != "edited with no network" {
			t.Errorf("%s: offline edit lost: %q", d.name, got)
		}
		if d.Exists("also-base.txt") {
			t.Errorf("%s: offline delete not applied", d.name)
		}
	}
	idle(t, b, 20*time.Second)
	matchesServer(t, 15*time.Second, b, acct, srv.URL)
}

func TestClientStartedWithNoNetworkSyncsOnceItAppears(t *testing.T) {
	srv := startServer(t)
	acct := srv.register("alice@example.com", "correct horse battery")
	px := newProxy(t, srv.addr)
	tn := defaultTuning
	tn.proxyServer = px.URL()
	b := newDevice(t, acct, "desktop", tn)
	a := newDevice(t, acct, "laptop", defaultTuning)
	a.Start()
	a.Write("waiting.txt", "for you")
	waitFor(t, 15*time.Second, "upload", func() bool { return acct.serverTree(srv.URL)["waiting.txt"] != "" })

	px.Down()
	b.Write("queued.txt", "created before the first sync")
	b.Start()
	waitFor(t, 20*time.Second, "offline state", func() bool { return b.Engine().Status().State == "offline" })
	px.Up()
	converge(t, 40*time.Second, a, b)
	if got, _ := a.Read("queued.txt"); got != "created before the first sync" {
		t.Errorf("queued file: %q", got)
	}
}

func TestEventsMissedWhileDisconnectedAreRecoveredOnReconnect(t *testing.T) {
	_, _, a, b, px := viaProxy(t)
	a.Write("x.txt", "x")
	converge(t, 20*time.Second, a, b)
	px.Down()
	waitFor(t, 20*time.Second, "the real-time channel to drop", func() bool { return !b.Engine().Status().Connected })
	for i := 0; i < 8; i++ {
		a.Write(fmt.Sprintf("while-away-%d.txt", i), "missed")
	}
	a.Remove("x.txt")
	time.Sleep(500 * time.Millisecond)
	px.Up()
	// The safety-net poll is a minute away; only the reconnect can explain a quick recovery.
	converge(t, 30*time.Second, a, b)
	waitFor(t, 20*time.Second, "the real-time channel to return", func() bool { return b.Engine().Status().Connected })
}

func TestAnUploadCutOffMidwayIsRetriedUntilItSucceeds(t *testing.T) {
	srv, acct, a, b := pair(t)
	_ = b
	px := newProxy(t, srv.addr)
	a.Stop()
	a.url = px.URL()
	a.Start()
	waitFor(t, 15*time.Second, "reconnect", func() bool { return a.Engine().Status().Connected })

	big := randBytes(2 << 20)
	px.CutNext(3, 200<<10, 0)
	px.killAll()
	a.WriteBytes("big.bin", big)
	converge(t, 90*time.Second, a, b)
	matchesServer(t, 15*time.Second, a, acct, srv.URL)
	if px.Cuts.Load() < 1 {
		t.Fatal("the test never interrupted a transfer; it proves nothing")
	}
	if got := a.Tree()["big.bin"]; got != sha(string(big)) {
		t.Error("content differs after the interrupted upload")
	}
	if n := a.Engine().Status().Counters.Uploaded; n != 1 {
		t.Errorf("uploaded %d times; an interrupted upload that never committed must count once", n)
	}
	// A half-sent upload must not have left a half-file on the server.
	for p, h := range acct.serverTree(srv.URL) {
		if strings.Contains(p, "big") && h != sha(string(big)) {
			t.Errorf("server holds a damaged %s", p)
		}
	}
}

func TestADownloadCutOffMidwayResumesInsteadOfRestarting(t *testing.T) {
	srv, acct, a, b, px := viaProxy(t)
	_ = acct
	_ = srv
	waitFor(t, 15*time.Second, "b connected", func() bool { return b.Engine().Status().Connected })
	size := 3 << 20
	big := randBytes(size)
	px.CutNext(3, 0, 600<<10)
	px.killAll()
	before := px.BytesDown.Load()
	a.WriteBytes("big.bin", big)
	converge(t, 90*time.Second, a, b)
	if px.Cuts.Load() < 1 {
		t.Fatal("the test never interrupted a download; it proves nothing")
	}
	moved := px.BytesDown.Load() - before
	// Restarting every time would cost roughly size + cuts*600KB (about 4.8 MB).
	if limit := int64(float64(size) * 1.25); moved > limit {
		t.Errorf("the client received %d bytes for a %d byte file: interrupted downloads are being restarted, not resumed", moved, size)
	}
	if b.Exists(".pcsync/tmp") {
		left := 0
		walk(b.path(".pcsync/tmp"), func(p string) {
			if strings.HasSuffix(p, ".part") {
				left++
			}
		})
		if left != 0 {
			t.Errorf("%d partial download file(s) left behind", left)
		}
	}
}

func TestPeriodicRescanFindsChangesWhenNoEventsArrive(t *testing.T) {
	srv := startServer(t)
	acct := srv.register("alice@example.com", "correct horse battery")
	tn := defaultTuning
	tn.noWatch = true
	tn.rescan = time.Second
	a := newDevice(t, acct, "laptop", tn)
	b := newDevice(t, acct, "desktop", defaultTuning)
	a.Start()
	b.Start()
	a.Write("silent.txt", "no inotify here")
	a.Write("sub/silent2.txt", "nor here")
	converge(t, 20*time.Second, a, b)
	a.Write("silent.txt", "changed, still no events")
	a.Remove("sub")
	converge(t, 20*time.Second, a, b)
	if got, _ := b.Read("silent.txt"); got != "changed, still no events" {
		t.Errorf("%q", got)
	}
	if st := a.Engine().Status(); st.WatchWarning == "" {
		t.Error("the status should say that events are disabled")
	}
}

func TestStaleCursorTriggersAFullResyncThatFindsDeletions(t *testing.T) {
	srv, acct, a, b := pair(t)
	a.Write("keep.txt", "k")
	a.Write("remove-me.txt", "r")
	converge(t, 20*time.Second, a, b)
	b.Stop()
	a.Remove("remove-me.txt")
	waitFor(t, 15*time.Second, "delete on server", func() bool { _, ok := acct.serverTree(srv.URL)["remove-me.txt"]; return !ok })

	db := openDB(t, b)
	if err := db.SetMeta("cursor", "999999999"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	b.Start()
	converge(t, 30*time.Second, a, b)
	if b.Exists("remove-me.txt") {
		t.Error("a deletion made while the history was unavailable was not discovered")
	}
	matchesServer(t, 15*time.Second, b, acct, srv.URL)
}
