package e2e

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/personal-cloud/personal-cloud/desktop/internal/api"
)

func pair(t *testing.T) (*server, *account, *device, *device) {
	t.Helper()
	srv := startServer(t)
	acct := srv.register("alice@example.com", "correct horse battery")
	a := newDevice(t, acct, "laptop", defaultTuning)
	b := newDevice(t, acct, "desktop", defaultTuning)
	a.Start()
	b.Start()
	return srv, acct, a, b
}

func TestTwoClientsSynchronizeThroughOneServer(t *testing.T) {
	srv, acct, a, b := pair(t)

	// Everything below must arrive within seconds although the safety-net poll is a minute away: the WebSocket is what wakes the other device.
	a.Write("readme.txt", "hello from the laptop")
	a.Write("projects/alpha/notes.md", "# alpha")
	a.Write("projects/alpha/deep/er/file.bin", string(randBytes(50_000)))
	a.Mkdir("empty-folder")
	converge(t, 15*time.Second, a, b)
	if got, _ := b.Read("projects/alpha/notes.md"); got != "# alpha" {
		t.Fatalf("content on the second device: %q", got)
	}
	if !b.Exists("empty-folder") {
		t.Error("empty folders must be synchronized too")
	}

	b.Write("readme.txt", "edited on the desktop")
	b.Write("from-b.txt", "new on b")
	b.Remove("projects/alpha/deep")
	converge(t, 15*time.Second, a, b)
	if got, _ := a.Read("readme.txt"); got != "edited on the desktop" {
		t.Errorf("edit did not propagate: %q", got)
	}
	if a.Exists("projects/alpha/deep") {
		t.Error("deleted folder tree still present on the first device")
	}
	matchesServer(t, 15*time.Second, a, acct, srv.URL)
	matchesServer(t, 15*time.Second, b, acct, srv.URL)
}

func TestChangesMadeInTheWebInterfaceReachDevices(t *testing.T) {
	srv, acct, a, b := pair(t)
	a.Write("report.txt", "v1")
	a.Write("folder/x.txt", "x")
	converge(t, 15*time.Second, a, b)

	var listing struct {
		Files []struct {
			ID, Name string
		} `json:"files"`
	}
	if st, b := acct.webCall("GET", "/folders/root", nil, &listing); st != 200 {
		t.Fatalf("list: %d %s", st, b)
	}
	var id string
	for _, f := range listing.Files {
		if f.Name == "report.txt" {
			id = f.ID
		}
	}
	if id == "" {
		t.Fatalf("report.txt not found in %+v", listing)
	}
	if st, b := acct.webCall("PATCH", "/files/"+id, map[string]any{"name": "final-report.txt"}, nil); st != 200 {
		t.Fatalf("rename: %d %s", st, b)
	}
	waitFor(t, 15*time.Second, "both devices to show the web rename", func() bool {
		return a.Exists("final-report.txt") && b.Exists("final-report.txt") && !a.Exists("report.txt") && !b.Exists("report.txt")
	})
	if got, _ := b.Read("final-report.txt"); got != "v1" {
		t.Errorf("content after rename: %q", got)
	}
	// A rename must not have caused the file to be downloaded again.
	if n := b.Engine().Status().Counters.Downloaded; n != 2 {
		t.Errorf("device downloaded %d files; a rename must not re-download content", n)
	}
	matchesServer(t, 10*time.Second, a, acct, srv.URL)
}

func TestSynchronizationGoesQuietAndStaysQuiet(t *testing.T) {
	srv, acct, a, b := pair(t)
	for i := 0; i < 20; i++ {
		a.Write(fmt.Sprintf("d%d/f%d.txt", i%4, i), strings.Repeat("x", i+1))
	}
	b.Write("b-side.txt", "b")
	converge(t, 20*time.Second, a, b)
	matchesServer(t, 10*time.Second, a, acct, srv.URL)

	head := func() int64 {
		hc, tcfg, _ := api.NewHTTPClient("")
		_, tok, err := api.Login(context.Background(), hc, srv.URL, acct.email, acct.password, "probe", "t", "t")
		if err != nil {
			t.Fatal(err)
		}
		info, err := api.New(srv.URL, tok, hc, tcfg).Info(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return info.Cursor
	}
	time.Sleep(1500 * time.Millisecond)
	cursor := head()
	ca, cb := a.Engine().Status().Counters, b.Engine().Status().Counters
	hashedA, hashedB := a.Engine().Scanner().HashedFiles(), b.Engine().Scanner().HashedFiles()

	for i := 0; i < 3; i++ {
		a.Engine().SyncNow(false)
		b.Engine().SyncNow(false)
		time.Sleep(700 * time.Millisecond)
	}

	if got := head(); got != cursor {
		t.Errorf("server history advanced from %d to %d with nobody editing anything: the devices are feeding each other changes", cursor, got)
	}
	if na, nb := a.Engine().Status().Counters, b.Engine().Status().Counters; na != ca || nb != cb {
		t.Errorf("transfers happened while idle:\n  laptop  %+v -> %+v\n  desktop %+v -> %+v", ca, na, cb, nb)
	}
	if ha, hb := a.Engine().Scanner().HashedFiles(), b.Engine().Scanner().HashedFiles(); ha != hashedA || hb != hashedB {
		t.Errorf("unchanged files were re-read: laptop %d->%d, desktop %d->%d", hashedA, ha, hashedB, hb)
	}
	if st := a.Engine().Status(); st.State != "idle" || len(st.Failures) != 0 {
		t.Errorf("laptop status: %s, failures %+v", st.State, st.Failures)
	}
}
