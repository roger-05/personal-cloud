package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func start(t *testing.T, ignore func(string) bool) (string, *Watcher) {
	t.Helper()
	root := t.TempDir()
	w, err := New(root, ignore, 80*time.Millisecond, time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	return root, w
}

func collect(t *testing.T, w *Watcher, want ...string) map[string]bool {
	t.Helper()
	got := map[string]bool{}
	deadline := time.After(5 * time.Second)
	for {
		missing := false
		for _, p := range want {
			if !got[p] {
				missing = true
			}
		}
		if !missing {
			return got
		}
		select {
		case b := <-w.Events():
			for _, p := range b {
				got[p] = true
			}
		case <-deadline:
			t.Fatalf("timed out; wanted %v, saw %v", want, keys(got))
		}
	}
}

func keys(m map[string]bool) []string {
	var k []string
	for p := range m {
		k = append(k, p)
	}
	return k
}

func TestReportsCreateModifyAndDelete(t *testing.T) {
	root, w := start(t, nil)
	p := filepath.Join(root, "a.txt")
	os.WriteFile(p, []byte("1"), 0o644)
	collect(t, w, "a.txt")
	os.WriteFile(p, []byte("22"), 0o644)
	collect(t, w, "a.txt")
	os.Remove(p)
	collect(t, w, "a.txt")
}

func TestFilesCreatedInstantlyInsideNewDirectoriesAreNotMissed(t *testing.T) {
	// The directory is created and filled before the watcher can possibly have added a watch to it.
	for i := 0; i < 25; i++ {
		root, w := start(t, nil)
		deep := filepath.Join(root, "a", "b", "c")
		if err := os.MkdirAll(deep, 0o755); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(deep, "early.txt"), []byte("x"), 0o644)
		collect(t, w, "a/b/c/early.txt")

		os.WriteFile(filepath.Join(deep, "late.txt"), []byte("y"), 0o644)
		collect(t, w, "a/b/c/late.txt")
	}
}

func TestRenamedDirectoriesStayWatchedUnderTheirNewName(t *testing.T) {
	root, w := start(t, nil)
	os.MkdirAll(filepath.Join(root, "old", "inner"), 0o755)
	os.WriteFile(filepath.Join(root, "old", "inner", "f.txt"), []byte("1"), 0o644)
	collect(t, w, "old/inner/f.txt")

	if err := os.Rename(filepath.Join(root, "old"), filepath.Join(root, "new")); err != nil {
		t.Fatal(err)
	}
	got := collect(t, w, "old", "new")
	_ = got
	// A change deep inside the moved tree must still be noticed.
	os.WriteFile(filepath.Join(root, "new", "inner", "g.txt"), []byte("2"), 0o644)
	collect(t, w, "new/inner/g.txt")
}

func TestBurstsAreMergedIntoFewBatches(t *testing.T) {
	root, w := start(t, nil)
	p := filepath.Join(root, "busy.log")
	f, _ := os.Create(p)
	for i := 0; i < 200; i++ {
		fmt.Fprintf(f, "line %d\n", i)
		time.Sleep(time.Millisecond)
	}
	f.Close()
	batches, paths := 0, map[string]bool{}
	timeout := time.After(2 * time.Second)
loop:
	for {
		select {
		case b := <-w.Events():
			batches++
			for _, x := range b {
				paths[x] = true
			}
		case <-timeout:
			break loop
		}
	}
	if !paths["busy.log"] {
		t.Fatalf("change not reported: %v", keys(paths))
	}
	if batches > 5 {
		t.Errorf("200 rapid writes produced %d batches; debouncing is not working", batches)
	}
}

func TestIgnoredPathsAreNeverReportedOrWatched(t *testing.T) {
	ignore := func(rel string) bool {
		return rel == ".pcsync" || strings.HasPrefix(rel, ".pcsync/") || strings.HasSuffix(rel, ".tmp")
	}
	root, w := start(t, ignore)
	os.MkdirAll(filepath.Join(root, ".pcsync", "tmp"), 0o755)
	os.WriteFile(filepath.Join(root, ".pcsync", "tmp", "x.part"), []byte("1"), 0o644)
	os.WriteFile(filepath.Join(root, "scratch.tmp"), []byte("1"), 0o644)
	os.WriteFile(filepath.Join(root, "real.txt"), []byte("1"), 0o644)
	got := collect(t, w, "real.txt")
	time.Sleep(300 * time.Millisecond)
	for {
		select {
		case b := <-w.Events():
			for _, p := range b {
				got[p] = true
			}
			continue
		default:
		}
		break
	}
	for p := range got {
		if ignore(p) {
			t.Errorf("ignored path %q was reported", p)
		}
	}
}

func TestStopsWhenTheContextEnds(t *testing.T) {
	root := t.TempDir()
	w, _ := New(root, nil, 20*time.Millisecond, 100*time.Millisecond, nil)
	ctx, cancel := context.WithCancel(context.Background())
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	time.Sleep(100 * time.Millisecond)
	os.WriteFile(filepath.Join(root, "after.txt"), []byte("1"), 0o644)
	select {
	case b := <-w.Events():
		t.Errorf("event after shutdown: %v", b)
	case <-time.After(300 * time.Millisecond):
	}
}

func TestMissingRootIsAnError(t *testing.T) {
	w, _ := New(filepath.Join(t.TempDir(), "nope"), nil, time.Millisecond, time.Millisecond, nil)
	if err := w.Start(context.Background()); err == nil {
		t.Error("watching a directory that does not exist must fail loudly")
	}
}
