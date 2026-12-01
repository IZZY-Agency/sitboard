package launch

import "golang.org/x/sys/unix"

const (
	ioctlReadTermios = unix.TCGETS
	ioctlPending     = unix.TIOCINQ // bytes of whole lines waiting to be read
)

// flushInput discards the input waiting on the terminal fd.
func flushInput(fd int) error { return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }
