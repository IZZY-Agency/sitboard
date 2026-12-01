// Package cpucost measures what a piece of work costs this process in CPU
// time, for tests that compare the cost of the same work at two sizes (is it
// linear? see Linear). Unlike wall time, CPU time does not grow while the
// process waits for a core, so a loaded machine does not fail such a test.
// sitboard runs on macOS and Linux only.
package cpucost

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sync"
	"time"
)

// Of returns the least CPU time, user and system, that fn cost this process
// over runs clean runs. The least run is the one the rest of the process
// (other goroutines, the race detector's own work) disturbed least.
//
// The garbage collector is paused during a run: it starts a cycle each time
// the heap passes a size, so a small input pays for none and one 4 times
// larger for several, and linear work would look superlinear (#201). The heap
// is still allocated and touched, so work that allocates more costs more.
// Past memoryLimit the collector runs anyway, so that work allocating far too
// much cannot exhaust the machine. A run in which a cycle ran is not clean: it
// is run again, up to retries times in all, and Of says so with an error when
// no run was clean.
func Of(runs int, fn func()) (time.Duration, error) {
	runs = max(runs, 1)
	best, clean := time.Duration(-1), 0
	for range runs * retries {
		d, ok := measure(fn)
		if !ok {
			continue
		}
		if best < 0 || d < best {
			best = d
		}
		if clean++; clean == runs {
			break
		}
	}
	if clean == 0 {
		return 0, fmt.Errorf("no clean measure: the garbage collector ran during each of %d runs (the work's heap passes %d MiB, or it collects by itself)", runs*retries, memoryLimit>>20)
	}
	return best, nil
}

// retries is how many times as many runs as asked Of tries for clean ones.
const retries = 3

// memoryLimit is the heap at which the collector runs again during a run.
// The largest of the measured works allocates under a tenth of it. A
// variable so that a test can make a work pass it.
var memoryLimit int64 = 1 << 30

// measuring is held during each run: the collector's settings are the
// process's, as is the CPU time measured, so two runs never overlap.
var measuring sync.Mutex

// measure is the CPU time of one run of fn with the collector paused; clean
// is false when a collection ran during it all the same.
func measure(fn func()) (d time.Duration, clean bool) {
	measuring.Lock()
	defer measuring.Unlock()
	runtime.GC() // the run starts on a clean heap and pays for its own garbage only
	percent := debug.SetGCPercent(-1)
	limit := debug.SetMemoryLimit(memoryLimit)
	defer func() { // also when fn panics
		debug.SetMemoryLimit(limit)
		debug.SetGCPercent(percent)
	}()
	cycles := gcCycles()
	start := used()
	fn()
	d = used() - start
	return d, gcCycles() == cycles
}

// gcCycles is the number of collections this process has completed.
func gcCycles() uint64 {
	s := []metrics.Sample{{Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(s)
	return s[0].Value.Uint64()
}
