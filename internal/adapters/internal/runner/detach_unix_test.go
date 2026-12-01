//go:build unix

package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A detached command runs in a process group of its own: the terminal's
// Ctrl-C (sent to sitboard's group) does not reach it.
func TestDetachedRunsInItsOwnGroup(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	out, err := ExecDetached(10*time.Second, nil)(context.Background(), "sh", "-c", "ps -o pgid= -p $$")
	if err != nil {
		t.Fatal(err)
	}
	pgid, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("pgid %q: %v", out, err)
	}
	if pgid == syscall.Getpgrp() {
		t.Fatalf("the command shares sitboard's process group %d", pgid)
	}
}

// Review finding 21: when a detached command's time is up, every process of
// its group is stopped, not only the one sitboard started: a hook's helper
// that ignores SIGTERM is killed once the grace is over.
func TestDetachedTimeoutStopsTheWholeGroup(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	old := StopGrace
	StopGrace = 200 * time.Millisecond
	t.Cleanup(func() { StopGrace = old })
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	// The helper ignores SIGTERM and keeps no pipe of the command's open, so
	// only the group kill can end it.
	script := `(trap '' TERM; exec sleep 60) </dev/null >/dev/null 2>&1 & echo $! > "$1"; wait`
	_, err := ExecDetached(300*time.Millisecond, nil)(context.Background(), "sh", "-c", script, "sh", pidFile)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the deadline", err)
	}
	b, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
	// A killed process lingers until it is reaped; give that a moment.
	for range 100 {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("helper %d still runs after the command timed out", pid)
}

// Review round 1, T19: a detached git that exited 0 while something it
// started keeps its output open succeeded; it says so with ErrUndrained,
// which a step that changes something takes as done, and never as a
// failure of its own.
func TestDetachedSuccessWithAnOpenPipeIsUndrained(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	old := StopGrace
	StopGrace = 200 * time.Millisecond
	t.Cleanup(func() { StopGrace = old })
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	// The helper keeps the command's stdout open after it exits 0.
	script := `sleep 60 & echo $! > "$1"; echo done`
	out, err := ExecDetached(10*time.Second, nil)(context.Background(), "sh", "-c", script, "sh", pidFile)
	if b, rerr := os.ReadFile(pidFile); rerr == nil {
		if pid, aerr := strconv.Atoi(strings.TrimSpace(string(b))); aerr == nil {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		}
	}
	if !errors.Is(err, ErrUndrained) || string(out) != "done\n" {
		t.Fatalf("got %q, %v; want the output and ErrUndrained", out, err)
	}
	if _, err := ExecDetached(10*time.Second, nil)(context.Background(), "sh", "-c", "sleep 1 & exit 3"); errors.Is(err, ErrUndrained) {
		t.Fatalf("a failed exit is not undrained: %v", err)
	}
}

// Final check, U13: a detached git that exited 0 is classified by that exit,
// even when a helper holds its output past the deadline: the deadline does
// not turn a finished change into a failure. A read in the same state still
// fails.
func TestDetachedSuccessOutlastingItsDeadlineIsUndrained(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	old := StopGrace
	StopGrace = time.Second // the pipe is closed a second after the deadline
	t.Cleanup(func() { StopGrace = old })
	script := `sleep 60 & echo $! > "$1"; echo done`
	try := func(f Func) ([]byte, error) {
		pidFile := filepath.Join(t.TempDir(), "helper.pid")
		out, err := f(context.Background(), "sh", "-c", script, "sh", pidFile)
		if b, rerr := os.ReadFile(pidFile); rerr == nil {
			if pid, aerr := strconv.Atoi(strings.TrimSpace(string(b))); aerr == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		return out, err
	}
	out, err := try(ExecDetached(200*time.Millisecond, nil))
	if !errors.Is(err, ErrUndrained) || errors.Is(err, context.DeadlineExceeded) || string(out) != "done\n" {
		t.Fatalf("got %q, %v; want the output and ErrUndrained", out, err)
	}
	if _, err := try(Exec(200 * time.Millisecond)); err == nil || errors.Is(err, ErrUndrained) {
		t.Fatalf("a read whose output was cut short by its deadline: %v", err)
	}
	// more output than is kept: still done, its output not all read
	over := strconv.Itoa(maxOutput + 1<<20)
	if _, err := ExecDetached(10*time.Second, nil)(context.Background(), "sh", "-c", "head -c "+over+" /dev/zero"); !errors.Is(err, ErrUndrained) {
		t.Fatalf("a change that printed too much: %v; want ErrUndrained", err)
	}
	if _, err := ExecDetached(200*time.Millisecond, nil)(context.Background(), "sh", "-c", "sleep 5; exit 0"); err == nil || errors.Is(err, ErrUndrained) {
		t.Fatalf("a process stopped at its deadline did not succeed: %v", err)
	}
}

// Review round 1, T19: the group is signalled only while its leader is not
// yet reaped, so its number cannot have been given to another group.
func TestDetachedGroupIsNeverSignalledAfterItsLeaderWasReaped(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	old, oldKill := StopGrace, groupKill
	StopGrace = 200 * time.Millisecond
	var late []string
	groupKill = func(pid int, sig syscall.Signal) error {
		if pid < 0 && syscall.Kill(-pid, 0) == syscall.ESRCH {
			late = append(late, sig.String())
		}
		return syscall.Kill(pid, sig)
	}
	t.Cleanup(func() { StopGrace, groupKill = old, oldKill })
	pidFile := filepath.Join(t.TempDir(), "helper.pid")
	script := `(trap '' TERM; exec sleep 60) </dev/null >/dev/null 2>&1 & echo $! > "$1"; wait`
	_, err := ExecDetached(300*time.Millisecond, nil)(context.Background(), "sh", "-c", script, "sh", pidFile)
	if b, rerr := os.ReadFile(pidFile); rerr == nil {
		if pid, aerr := strconv.Atoi(strings.TrimSpace(string(b))); aerr == nil {
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		}
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err %v, want the deadline", err)
	}
	if len(late) > 0 {
		t.Fatalf("group signalled after its leader was reaped: %v", late)
	}
}

// awaitExit returns for a child that exited before it looked, and leaves
// the child to be reaped by Wait.
func TestAwaitExitSeesAChildThatAlreadyExited(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Skip("no true")
	}
	time.Sleep(200 * time.Millisecond) // a zombie by now
	done := make(chan struct{})
	go func() { awaitExit(cmd.Process.Pid); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("awaitExit did not return for an exited child")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the child was reaped before Wait: %v", err)
	}
}
