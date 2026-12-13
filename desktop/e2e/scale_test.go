package e2e

import (
	"fmt"
	"math/rand"
	"testing"
	"time"
)

func TestLargeDirectoriesSynchronizeCompletely(t *testing.T) {
	srv, acct, a, b := pair(t)
	rng := rand.New(rand.NewSource(7))
	const files, dirs = 1500, 60
	start := time.Now()
	for i := 0; i < files; i++ {
		size := rng.Intn(20_000)
		if i%25 == 0 {
			size = 0
		}
		a.WriteBytes(fmt.Sprintf("tree/d%02d/s%d/file-%04d.dat", i%dirs, i%3, i), randBytes(size))
	}
	a.Write("tree/with space/ünïcode — name.txt", "unicode")
	converge(t, 4*time.Minute, a, b)
	t.Logf("%d files in %d folders synchronized to a second device in %s", files, dirs, time.Since(start).Round(time.Millisecond))
	matchesServer(t, 30*time.Second, b, acct, srv.URL)

	for i := 0; i < 150; i++ {
		b.WriteBytes(fmt.Sprintf("tree/d%02d/s%d/file-%04d.dat", i%dirs, i%3, i), randBytes(500+rng.Intn(5000)))
	}
	b.Remove("tree/d07")
	b.Remove("tree/d08")
	for i := 0; i < 40; i++ {
		b.WriteBytes(fmt.Sprintf("tree/added/n%03d.dat", i), randBytes(1000))
	}
	converge(t, 4*time.Minute, a, b)
	idle(t, a, 30*time.Second)
	idle(t, b, 30*time.Second)
	matchesServer(t, 30*time.Second, a, acct, srv.URL)
	if st := a.Engine().Status(); len(st.Failures) != 0 {
		t.Errorf("failures: %+v", st.Failures)
	}
}

// A restart with a large, unchanged tree must not re-read it: size and modification time are enough to know nothing changed.
func TestRestartingWithALargeUnchangedTreeRereadsNothing(t *testing.T) {
	_, _, a, b := pair(t)
	for i := 0; i < 400; i++ {
		a.WriteBytes(fmt.Sprintf("d%d/f%d.dat", i%20, i), randBytes(2000))
	}
	converge(t, 2*time.Minute, a, b)
	idle(t, b, 30*time.Second)
	b.Stop()
	b.Start()
	idle(t, b, 30*time.Second)
	if n := b.Engine().Scanner().HashedFiles(); n != 0 {
		t.Errorf("a restart read %d unchanged files from disk", n)
	}
	if c := b.Engine().Status().Counters; c.Downloaded != 0 || c.Uploaded != 0 {
		t.Errorf("a restart transferred files: %+v", c)
	}
}
