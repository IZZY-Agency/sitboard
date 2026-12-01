//go:build linux

package tmux

import (
	"context"
	"os/exec"
)

// scriptAttach starts, on a terminal of its own, a tmux client attached to the
// session on the socket: util-linux script(1) runs the command given with -c.
// -N: a client never starts a server (a fixture server that is gone is an
// error, not a new server with the owner's configuration).
func scriptAttach(ctx context.Context, sock, session string) *exec.Cmd {
	return exec.CommandContext(ctx, "script", "-qfc", "tmux -N -f /dev/null -S "+sock+" attach -t "+session, "/dev/null")
}
