//go:build !unix

package leftover

import "errors"

// VolumeOf cannot tell the device here: every worktree counts as on
// another disk.
var VolumeOf = func(string) (uint64, error) { return 0, errors.New("no device id on this system") }
