package tmux

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// TestRealTmux drives a real tmux server of its own, on a private socket in a
// temporary folder, with clients attached through script(1). It runs on Linux
// and macOS with tmux and script installed (`make test-tmux-linux` also runs
// it in a container) and skips where either is missing. It never touches another tmux server, and works from inside a
// tmux pane too: TMUX and TMUX_PANE are taken out of its tmux commands'
// environment, or tmux would refuse to attach a nested client.
func TestRealTmux(t *testing.T) {
	if scriptAttach(context.Background(), "", "") == nil {
		t.Skip("no known script(1) call on " + runtime.GOOS)
	}
	for _, bin := range []string{"tmux", "script"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	dir, err := os.MkdirTemp("/tmp", "sbtmux") // short: a socket path is limited to about 100 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	// The server's cleanup comes before the first command that can start it.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		kill := exec.CommandContext(ctx, "tmux", "-N", "-f", "/dev/null", "-S", sock, "kill-server")
		kill.Env, kill.WaitDelay = fixtureEnv(), 2*time.Second
		_ = kill.Run()
	})
	serverUp := false
	tm := func(args ...string) string {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// -N: no command starts a server, but the first one that creates it.
		pre := []string{"-f", "/dev/null", "-S", sock}
		if serverUp {
			pre = append([]string{"-N"}, pre...)
		}
		cmd := exec.CommandContext(ctx, "tmux", append(pre, args...)...)
		cmd.Env, cmd.WaitDelay = fixtureEnv(), 2*time.Second
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %q: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// Every pane runs a plain long-lived command: no login shell, no startup file.
	const idle = "sleep 600"
	tm("new-session", "-d", "-s", "one", "-x", "80", "-y", "24", idle)
	serverUp = true
	tm("new-session", "-d", "-s", "two", "-x", "80", "-y", "24", idle)
	tm("new-window", "-t", "two", idle)
	ttys := map[string]string{"%999": "/dev/pts/999"} // pane id → its terminal
	paneOf := func(where string) string {
		t.Helper()
		id := tm("display", "-p", "-t", where, "#{pane_id}")
		ttys[id] = tm("display", "-p", "-t", where, "#{pane_tty}")
		return id
	}
	paneOne := paneOf("one:0")
	paneTwo1 := paneOf("two:1")

	attach := func(session string) {
		t.Helper()
		before := len(clients(tm))
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute) // the client's lifetime is bounded
		cmd := scriptAttach(ctx, sock, session)
		cmd.Env, cmd.WaitDelay = append(fixtureEnv(), "TERM=xterm-256color"), 2*time.Second
		in, _ := cmd.StdinPipe() // kept open: script ends at end of input
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait(); cancel() })
		waitFor(t, func() bool { return len(clients(tm)) > before })
		time.Sleep(1100 * time.Millisecond) // client_activity has a one-second resolution
	}

	a := newAdapter(t, Options{}, nil) // the real tmux and socket check, as outside tests
	jump := func(pane string) error {
		return a.Jump(context.Background(), model.FocusTarget{Kind: model.FocusTmux, ID: pane, Socket: sock, TTY: ttys[pane], PID: os.Getpid()})
	}

	// The pane shows its own terminal, and no other.
	if !a.Owns(context.Background(), model.TmuxPane{Socket: sock, Pane: paneOne, TTY: ttys[paneOne]}) {
		t.Fatal("the pane showing its terminal not owned")
	}
	if a.Owns(context.Background(), model.TmuxPane{Socket: sock, Pane: paneOne, TTY: ttys[paneTwo1]}) {
		t.Fatal("a pane owned with another pane's terminal")
	}

	if err := jump(paneTwo1); !errors.Is(err, source.ErrNoClient) {
		t.Fatalf("no client attached: %v", err)
	}

	attach("one") // A
	attach("two") // B, the most recently active
	tm("select-window", "-t", "two:0")

	// B already shows session two: only its view changes, A stays on one.
	if err := jump(paneTwo1); err != nil {
		t.Fatal(err)
	}
	if got := clients(tm); !hasView(got, "one", paneOne) || !hasView(got, "two", paneTwo1) {
		t.Fatalf("after the jump to %s: %q", paneTwo1, got)
	}
	// A shows session one: jumping there does not pull B away from two.
	if err := jump(paneOne); err != nil {
		t.Fatal(err)
	}
	if got := clients(tm); !hasView(got, "one", paneOne) || !hasView(got, "two", paneTwo1) {
		t.Fatalf("after the jump to %s: %q", paneOne, got)
	}

	// A session no client shows: the most recently active client moves.
	tm("new-session", "-d", "-s", "three", idle)
	paneThree := paneOf("three:0")
	if err := jump(paneThree); err != nil {
		t.Fatal(err)
	}
	if got := clients(tm); !hasView(got, "three", paneThree) {
		t.Fatalf("after the jump to %s: %q", paneThree, got)
	}

	// Grouped sessions: twin shares two's windows, and its client C is the
	// only client on either. Session two is made the more recently active
	// (B passes through it), so a bare pane target would change two's view,
	// which nobody sees. The pane is listed under both; C must show it,
	// inside twin, and nobody else moves.
	tm("new-session", "-d", "-t", "two", "-s", "twin")
	attach("twin") // C
	tm("select-window", "-t", "twin:0")
	tm("select-window", "-t", "two:0")
	var bTTY string
	for _, l := range strings.Split(tm("list-clients", "-F", "#{client_tty} #{session_name}"), "\n") {
		if tty, ok := strings.CutSuffix(l, " three"); ok {
			bTTY = tty
		}
	}
	tm("switch-client", "-c", bTTY, "-t", "two")
	tm("switch-client", "-c", bTTY, "-t", "three")
	if err := jump(paneTwo1); err != nil {
		t.Fatal(err)
	}
	if got := clients(tm); !hasView(got, "twin", paneTwo1) || !hasView(got, "one", paneOne) || !hasView(got, "three", paneThree) {
		t.Fatalf("grouped: after the jump to %s: %q", paneTwo1, got)
	}

	// A start (#34): a new window, in the session of a client, in the
	// folder, running the command (a probe standing in for the launcher),
	// not tmux's default-command.
	folder := t.TempDir()
	probe, out := writeProbe(t, dir)
	tm("set", "-g", "default-command", "printf default-ran > "+out+".default")
	if !a.Ready(context.Background(), sock) {
		t.Fatal("not ready with clients attached")
	}
	if got, err := a.Open(context.Background(), source.OpenRequest{Folder: folder, Name: "issue-7", Command: []string{probe, "start", "0123456789abcdef0123456789abcdef"}, Socket: sock}); got != source.Opened || err != nil {
		t.Fatalf("Open = %v, %v", got, err)
	}
	waitFor(t, func() bool { b, _ := os.ReadFile(out); return len(b) > 0 })
	if b, _ := os.ReadFile(out); string(b) != folder+"|start|0123456789abcdef0123456789abcdef" {
		t.Fatalf("the window ran %q", b)
	}
	if _, err := os.Stat(out + ".default"); err == nil {
		t.Fatal("tmux's default-command ran")
	}

	if err := jump("%999"); !errors.Is(err, source.ErrUnknownTerminal) {
		t.Fatalf("unknown pane: %v", err)
	}
	tm("kill-server")
	if err := jump(paneOne); !errors.Is(err, source.ErrUnknownTerminal) {
		t.Fatalf("no server: %v", err)
	}
	// That -N is passed is checked by the fake runner of the unit tests: none
	// of these commands would start a server without it either.
}

// outsideTmux is this process's environment without TMUX and TMUX_PANE.
func outsideTmux() []string {
	return slices.DeleteFunc(os.Environ(), func(e string) bool {
		return strings.HasPrefix(e, "TMUX=") || strings.HasPrefix(e, "TMUX_PANE=")
	})
}

// clients lists "session pane" for each attached client.
func clients(tm func(...string) string) []string {
	out := tm("list-clients", "-F", "#{session_name} #{pane_id}")
	if out == "" {
		return nil
	}
	return strings.Split(out, "\n")
}

func hasView(views []string, session, pane string) bool {
	return slices.Contains(views, session+" "+pane)
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for range 100 {
		if ok() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("timed out")
}

// fixtureEnv is outsideTmux with SHELL set to /bin/sh: the tmux server takes
// its default shell from it, and the owner's own shell would read its startup
// files for every pane.
func fixtureEnv() []string {
	return append(slices.DeleteFunc(outsideTmux(), func(e string) bool { return strings.HasPrefix(e, "SHELL=") }), "SHELL=/bin/sh")
}
