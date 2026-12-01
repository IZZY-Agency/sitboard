package launch

import "golang.org/x/sys/unix"

const (
	ioctlReadTermios = unix.TIOCGETA
	ioctlPending     = 0x4004667f // FIONREAD: bytes of whole lines waiting to be read
)

// flushInput discards the input waiting on the terminal fd.
func flushInput(fd int) error { return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, unix.TCIFLUSH) }
