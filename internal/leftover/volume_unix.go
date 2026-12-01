//go:build unix

package leftover

import (
	"errors"
	"os"
	"syscall"
)

// VolumeOf is the device a path is on; tests replace it.
var VolumeOf = func(p string) (uint64, error) {
	fi, err := os.Stat(p)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, errors.New("no device id")
	}
	return uint64(st.Dev), nil //nolint:unconvert // int32 on darwin
}
