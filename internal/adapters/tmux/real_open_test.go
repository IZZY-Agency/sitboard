package tmux

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/source"
)

// writeProbe writes, in dir, a script standing in for the launcher: it
// writes its folder and arguments to the file out, then waits a moment.
func writeProbe(t *testing.T, dir string) (probe, out string) {
	t.Helper()
	probe, out = filepath.Join(dir, "probe"), filepath.Join(dir, "out")
	script := "#!/bin/sh\nprintf '%s|%s|%s' \"$PWD\" \"$1\" \"$2\" > " + out + "\nsleep 2\n"
	if err := os.WriteFile(probe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return probe, out
}

// TestRealTmuxWindowRunsTheCommandNotDefaultCommand sends the creating call
// Open sends to a private tmux server of its own (its own socket in a
// temporary folder, no config file), with a default-command set: the
// window runs the command's words in the folder, and default-command does
// not run. It never touches another tmux server.
func TestRealTmuxWindowRunsTheCommandNotDefaultCommand(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	dir, err := os.MkdirTemp("/tmp", "sbtmux") // short: a socket path is limited to about 100 bytes
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	tm := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("tmux", append([]string{"-f", "/dev/null", "-S", sock}, args...)...)
		cmd.Env = outsideTmux()
		got, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("tmux %q: %v %s", args, err, got)
		}
		return strings.TrimSpace(string(got))
	}
	tm("new-session", "-d", "-s", "one", "-x", "80", "-y", "24")
	t.Cleanup(func() {
		kill := exec.Command("tmux", "-S", sock, "kill-server")
		kill.Env = outsideTmux()
		_ = kill.Run()
	})
	probe, out := writeProbe(t, dir)
	tm("set", "-g", "default-command", "printf default-ran > "+out+".default")
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	o := source.OpenRequest{Folder: folder, Name: "issue-7", Command: []string{probe, "start", "0123456789abcdef0123456789abcdef"}}
	if err := o.Check(); err != nil {
		t.Fatal(err)
	}
	if id := tm(newWindowArgs(tm("display-message", "-p", "-t", "one", "#{session_id}"), o)...); !windowIDRe.MatchString(id) {
		t.Fatalf("new-window answered %q", id)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if b, _ := os.ReadFile(out); len(b) > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if b, _ := os.ReadFile(out); string(b) != folder+"|start|0123456789abcdef0123456789abcdef" {
		t.Fatalf("the window ran %q", b)
	}
	if _, err := os.Stat(out + ".default"); err == nil {
		t.Fatal("tmux's default-command ran")
	}
}
