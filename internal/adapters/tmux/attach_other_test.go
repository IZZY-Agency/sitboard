//go:build !linux && !darwin

package tmux

import (
	"context"
	"os/exec"
)

// scriptAttach is nil where no script(1) call is known: the test skips.
func scriptAttach(ctx context.Context, sock, session string) *exec.Cmd { return nil }
