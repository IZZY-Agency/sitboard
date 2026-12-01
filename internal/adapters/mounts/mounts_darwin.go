//go:build darwin

package mounts

import "golang.org/x/sys/unix"

// Points returns every mount point, absolute, as the kernel lists them.
func Points() ([]string, error) {
	for range 3 { // a mount made between the two calls: ask again
		n, err := unix.Getfsstat(nil, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		buf := make([]unix.Statfs_t, n+8)
		got, err := unix.Getfsstat(buf, unix.MNT_NOWAIT)
		if err != nil {
			return nil, err
		}
		if got == len(buf) {
			continue // possibly cut short
		}
		points := make([]string, 0, got)
		for _, s := range buf[:got] {
			points = append(points, unix.ByteSliceToString(s.Mntonname[:]))
		}
		return points, nil
	}
	return nil, ErrUnknown
}
