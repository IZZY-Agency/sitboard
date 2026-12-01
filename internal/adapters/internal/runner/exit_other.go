//go:build unix && !linux && !darwin && !dragonfly && !freebsd && !netbsd && !openbsd

package runner

// awaitExit cannot wait here without reaping: it returns at once, and the
// group is never signalled.
func awaitExit(int) {}
