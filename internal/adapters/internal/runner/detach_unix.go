//go:build unix

package runner

import (
	"context"
	"os/exec"
	"syscall"
	"time"
)

// Detach makes cmd a child that sitboard alone stops: it runs in a process
// group of its own, so the terminal's Ctrl-C reaches sitboard and not it.
// Its group is signalled only by superviseGroup, while the child is not yet
// reaped; ending its context does nothing more here (Cancel).
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return nil }
	cmd.WaitDelay = StopGrace
}

// superviseGroup returns once cmd's process, the leader of a group of its
// own (Detach), has exited, and before anything reaps it: until then its id
// names this group and no other, so every signal the group gets is sent
// here. When ctx ends first, the group gets SIGTERM, on which git removes
// its lock files; once the leader has exited, or StopGrace later, SIGKILL
// ends what is left of the group (a hook's helper).
func superviseGroup(ctx context.Context, cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid || cmd.Process == nil {
		return
	}
	pgid := cmd.Process.Pid
	exited := make(chan struct{})
	go func() { awaitExit(pgid); close(exited) }()
	select {
	case <-exited:
		return
	case <-ctx.Done():
	}
	_ = groupKill(-pgid, syscall.SIGTERM)
	grace := time.NewTimer(StopGrace)
	defer grace.Stop()
	select {
	case <-exited:
	case <-grace.C:
	}
	_ = groupKill(-pgid, syscall.SIGKILL)
	<-exited
}

// groupKill sends every signal meant for a detached group. A variable for
// the tests only.
var groupKill = syscall.Kill
