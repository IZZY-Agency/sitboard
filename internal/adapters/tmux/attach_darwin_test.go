//go:build darwin

package tmux

import (
	"context"
	"os/exec"
)

// scriptAttach starts, on a terminal of its own, a tmux client attached to the
// session on the socket: BSD script(1) takes the command after the file.
// -N: a client never starts a server (a fixture server that is gone is an
// error, not a new server with the owner's configuration).
func scriptAttach(ctx context.Context, sock, session string) *exec.Cmd {
	return exec.CommandContext(ctx, "script", "-q", "/dev/null", "tmux", "-N", "-f", "/dev/null", "-S", sock, "attach", "-t", session)
}
