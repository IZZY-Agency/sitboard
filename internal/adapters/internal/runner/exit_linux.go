//go:build linux

package runner

import "golang.org/x/sys/unix"

// awaitExit returns once process pid, a child, has exited, without reaping
// it (WNOWAIT), or at once when it cannot wait.
func awaitExit(pid int) {
	var info unix.Siginfo
	for unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil) == unix.EINTR {
	}
}
