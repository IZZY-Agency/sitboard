//go:build !unix

package runner

import (
	"context"
	"os/exec"
)

// Detach gives cmd StopGrace to end once its context ends (see
// detach_unix.go; here it is killed then).
func Detach(cmd *exec.Cmd) { cmd.WaitDelay = StopGrace }

func superviseGroup(context.Context, *exec.Cmd) {}
