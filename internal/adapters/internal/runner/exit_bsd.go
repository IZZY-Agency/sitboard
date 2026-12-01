//go:build darwin || dragonfly || freebsd || netbsd || openbsd

package runner

import "golang.org/x/sys/unix"

// awaitExit returns once process pid, a child, has exited, without reaping
// it (kqueue's NOTE_EXIT), or at once when it cannot wait. A child that
// already exited cannot be watched (ESRCH): it is not reaped either, since
// only Wait reaps it.
func awaitExit(pid int) {
	kq, err := unix.Kqueue()
	if err != nil {
		return
	}
	defer func() { _ = unix.Close(kq) }()
	ev := make([]unix.Kevent_t, 1)
	unix.SetKevent(&ev[0], pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ONESHOT)
	ev[0].Fflags = unix.NOTE_EXIT
	for {
		_, err := unix.Kevent(kq, ev, ev, nil)
		if err != unix.EINTR {
			return
		}
	}
}
