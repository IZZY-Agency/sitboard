package cpucost

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
)

// collector is the collector's settings: its percent and memory limit.
type collector struct {
	percent int
	limit   int64
}

// settings reads the collector's settings without changing them.
func settings() collector {
	c := collector{percent: debug.SetGCPercent(-1), limit: debug.SetMemoryLimit(-1)}
	debug.SetGCPercent(c.percent)
	return c
}

// The garbage collector does not run while a work is measured. A cycle
// starts once the heap passes a size, so it costs a small input nothing and a
// larger one a few cycles: counted, it would make linear work look
// superlinear (#201).
func TestCollectorDoesNotRunWhileMeasured(t *testing.T) {
	type node struct {
		next *node
		pad  [6]int
	}
	was := settings()
	var cycles uint32
	if _, err := Of(3, func() {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		var live *node // 1,000,000 live nodes, 64 MB: past the first cycle's start
		for i := range 1_000_000 {
			live = &node{next: live, pad: [6]int{i}}
		}
		runtime.ReadMemStats(&after)
		cycles += after.NumGC - before.NumGC
		runtime.KeepAlive(live)
	}); err != nil {
		t.Fatal(err)
	}
	if cycles != 0 {
		t.Fatalf("the collector ran %d times while work was measured", cycles)
	}
	if now := settings(); now != was {
		t.Fatalf("after measuring, the collector is at %+v, was %+v", now, was)
	}
}

// Runs never overlap, even from concurrent calls, so the collector is off
// for each whole run and set back once all are done.
func TestConcurrentCallsDoNotOverlap(t *testing.T) {
	was := settings()
	var mu sync.Mutex
	inside, overlaps, collecting := 0, 0, 0
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 20 {
				_, _ = Of(2, func() {
					mu.Lock()
					if inside++; inside > 1 {
						overlaps++
					}
					mu.Unlock()
					runtime.Gosched()
					if settings().percent >= 0 {
						mu.Lock()
						collecting++
						mu.Unlock()
					}
					mu.Lock()
					inside--
					mu.Unlock()
				})
			}
		})
	}
	wg.Wait()
	if overlaps != 0 || collecting != 0 {
		t.Errorf("%d runs overlapped another, %d ran with the collector on", overlaps, collecting)
	}
	if now := settings(); now != was {
		t.Fatalf("after measuring, the collector is at %+v, was %+v", now, was)
	}
}

// A work that panics leaves the collector as it was, and the next
// measure is not blocked.
func TestPanicSetsTheCollectorBack(t *testing.T) {
	was := settings()
	func() {
		defer func() { _ = recover() }()
		_, _ = Of(1, func() { panic("work failed") })
	}()
	if now := settings(); now != was {
		t.Fatalf("after a panic, the collector is at %+v, was %+v", now, was)
	}
	if _, err := Of(1, func() {}); err != nil {
		t.Fatal(err)
	}
}

// A run during which a collection ran anyway is not counted: it is run again,
// and when no run is clean, Of says so instead of giving a cost.
func TestRunWithACollectionIsNotCounted(t *testing.T) {
	calls := 0
	if _, err := Of(2, func() {
		if calls++; calls == 1 {
			runtime.GC()
		}
	}); err != nil || calls != 3 {
		t.Errorf("one unclean run of 3: %v after %d calls", err, calls)
	}

	calls = 0
	_, err := Of(2, func() { calls++; runtime.GC() })
	if err == nil || !strings.Contains(err.Error(), "no clean measure") || calls != 2*retries {
		t.Errorf("no clean run: %v after %d calls", err, calls)
	}

	// The memory limit's own collections count as such.
	defer func(l int64) { memoryLimit = l }(memoryLimit)
	memoryLimit = 8 << 20
	var keep [][]byte
	_, err = Of(1, func() {
		for range 64 {
			keep = append(keep, make([]byte, 1<<20)) // live, 64 MiB in all
		}
	})
	runtime.KeepAlive(keep)
	if err == nil {
		t.Error("a work past the memory limit was measured as clean")
	}
}

// Linear judges nothing when a size had no clean run, and says why.
func TestLinearWithoutACleanRun(t *testing.T) {
	ft := &fakeT{TB: t}
	Linear(ft, 2, "collecting", func() {}, func() { runtime.GC() })
	if len(ft.errors) != 1 || !strings.Contains(ft.errors[0], "collecting: no clean measure") {
		t.Fatalf("errors: %q", ft.errors)
	}
}

type fakeT struct {
	testing.TB
	errors []string
}

func (f *fakeT) Helper()                   {}
func (f *fakeT) Logf(string, ...any)       {}
func (f *fakeT) Errorf(s string, a ...any) { f.errors = append(f.errors, fmt.Sprintf(s, a...)) }
