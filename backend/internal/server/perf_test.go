package server

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"testing"
	"time"
)

// Run with: PC_PERF=1 TEST_DATABASE_URL=... go test -run TestPerformance -v ./internal/server/
func TestPerformance(t *testing.T) {
	if os.Getenv("PC_PERF") == "" {
		t.Skip("set PC_PERF=1 to run")
	}
	env := newEnv(t, 1<<40)
	c := env.newClient("perf@example.com")

	const (
		files   = 300
		size    = 256 << 10
		workers = 16
	)
	data := randBytes(size)
	ids := make([]string, files)

	var mu sync.Mutex
	var up []time.Duration
	start := time.Now()
	var wg sync.WaitGroup
	next := make(chan int)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				t0 := time.Now()
				f := c.mustUpload("", fmt.Sprintf("p%04d.bin", i), append([]byte{byte(i), byte(i >> 8)}, data...))
				d := time.Since(t0)
				mu.Lock()
				ids[i] = f.ID
				up = append(up, d)
				mu.Unlock()
			}
		}()
	}
	for i := 0; i < files; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
	upTotal := time.Since(start)

	start = time.Now()
	var down []time.Duration
	for _, id := range ids[:100] {
		t0 := time.Now()
		if code, b, _ := c.download(id); code != 200 || len(b) != size+2 {
			t.Fatalf("download: %d len=%d", code, len(b))
		}
		down = append(down, time.Since(t0))
	}
	downTotal := time.Since(start)

	var lst []time.Duration
	for i := 0; i < 50; i++ {
		t0 := time.Now()
		if code, l := c.list(""); code != 200 || len(l.Files) < files {
			t.Fatalf("list: %d files=%d", code, len(l.Files))
		}
		lst = append(lst, time.Since(t0))
	}

	p95 := func(d []time.Duration) time.Duration {
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		return d[len(d)*95/100]
	}
	mb := float64(files*size) / (1 << 20)
	t.Logf("upload   %d x %d KiB, %d workers: %.1f MiB/s, p95 %v", files, size>>10, workers, mb/upTotal.Seconds(), p95(up))
	t.Logf("download 100 x %d KiB sequential: %.1f MiB/s, p95 %v", size>>10, float64(100*size)/(1<<20)/downTotal.Seconds(), p95(down))
	t.Logf("list     %d files: p95 %v", files, p95(lst))

	if p95(lst) > 500*time.Millisecond || p95(up) > 5*time.Second || p95(down) > 2*time.Second {
		t.Errorf("latency above limits")
	}
}
