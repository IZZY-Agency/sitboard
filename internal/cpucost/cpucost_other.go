//go:build !unix

package cpucost

import "time"

var started = time.Now()

// used, where getrusage does not exist, is wall time instead: a loaded
// machine can then fail a linearity test. sitboard runs on macOS and Linux
// only; this keeps the tests building elsewhere (go vet).
func used() time.Duration { return time.Since(started) }
