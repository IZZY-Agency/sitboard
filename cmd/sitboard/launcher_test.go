package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/launch"
)

func TestStartSubcommandIsTheLauncher(t *testing.T) {
	id := strings.Repeat("ab", 16)
	cases := []struct {
		args   []string
		id     string
		isLaun bool
	}{
		{[]string{"start", id}, id, true},
		{[]string{"start"}, "", true},
		{[]string{"start", id, "more"}, "", true},
		{[]string{"--port", "1"}, "", false},
		{nil, "", false},
		{[]string{"--no-open", "start"}, "", false},
	}
	for _, c := range cases {
		got, ok := launcherArgs(c.args)
		if got != c.id || ok != c.isLaun {
			t.Errorf("launcherArgs(%q) = %q, %v; want %q, %v", c.args, got, ok, c.id, c.isLaun)
		}
	}
}

func TestLauncherFindsTicketsInTheStateFolder(t *testing.T) {
	home := t.TempDir()
	var out bytes.Buffer
	var execs [][]string
	env := launch.Env{
		Out:    &out,
		Getenv: func(k string) string { return map[string]string{"SHELL": "/bin/zsh"}[k] },
		Exec: func(shell string, args []string) error {
			execs = append(execs, append([]string{shell}, args...))
			return nil
		},
	}
	s := launch.Store{Dir: launch.Dir(home, "linux"), Home: home, Now: time.Now}
	id, err := s.Write(launch.Ticket{Folder: home, Tool: contract.StartCodex, Mode: contract.StartDefault, Repo: "acme/widgets", Number: 34})
	if err != nil {
		t.Fatal(err)
	}
	// Standard input is no terminal here: the launcher found the ticket,
	// took it, and refuses for that reason, with no shell (L1).
	if code := launcherCode(id, home, "linux", env); code == 0 {
		t.Fatal("not a terminal: want a refusal")
	}
	if !strings.Contains(out.String(), "not a terminal") || len(execs) != 0 {
		t.Fatalf("out %q, execs %q", out.String(), execs)
	}
	if _, err := s.Take(id); err == nil {
		t.Fatal("the ticket is still there")
	}
}

const offPathNote = "sitboard's own path cannot go on a new session's command line"

func TestServerGetsTheLauncher(t *testing.T) {
	const exe, account = "/opt/sitboard/bin/sitboard", "/home/dev"
	for _, c := range []struct {
		env runEnv
		why string
	}{
		{runEnv{account: account, goos: "linux"}, "sitboard cannot find its own path"},
		{runEnv{exe: exe, goos: "linux"}, "sitboard cannot find this account's home folder"},
		// L19: a path the session's command line cannot carry: copy only.
		{runEnv{exe: "/opt/it's/sitboard", account: account, goos: "linux"}, offPathNote},
		{runEnv{exe: "/opt/sitböard/sitboard", account: account, goos: "linux"}, offPathNote},
		{runEnv{exe: "/opt/sitboard/../bin/sitboard", account: account, goos: "linux"}, offPathNote},
	} {
		if l, why := launcherFor(c.env, false); l != nil || why != c.why {
			t.Errorf("launcherFor(%+v) = %+v, %q; want none, %q", c.env, l, why, c.why)
		}
	}
	// The tickets are under the account's home folder, whatever HOME says.
	l, why := launcherFor(runEnv{home: "/elsewhere", account: account, goos: "linux", exe: exe}, false)
	if l == nil || why != "" || l.Bin != exe || l.Tickets.Dir != "/home/dev/.local/state/sitboard/starts" || l.Tickets.Home != account || l.Tickets.Now == nil {
		t.Fatalf("launcher %+v, %q", l, why)
	}
}

// --no-state promises a run that writes nothing: no start ticket either, so
// every start answers the command to copy, and says why.
func TestNoStateHasNoLauncher(t *testing.T) {
	l, why := launcherFor(runEnv{account: "/home/dev", goos: "linux", exe: "/opt/sitboard/bin/sitboard"}, true)
	if l != nil || why != "sitboard runs with --no-state: it writes no start ticket" {
		t.Fatalf("launcherFor under --no-state = %+v, %q", l, why)
	}
}

// L7: the account's home folder comes from the user database, absolute,
// never from HOME: the server and the launcher a terminal runs (with that
// terminal's HOME) find the same tickets.
func TestAccountHomeIgnoresHOME(t *testing.T) {
	want := accountHome()
	if !filepath.IsAbs(want) {
		t.Fatalf("accountHome() = %q; want an absolute folder", want)
	}
	t.Setenv("HOME", "/nonexistent/sitboard-test")
	if got := accountHome(); got != want {
		t.Fatalf("with HOME changed, accountHome() = %q; want %q", got, want)
	}
}

// L16: the server sweeps the tickets folder when it starts: a ticket left
// from an earlier run, older than a ticket lives, is gone once it listens;
// nothing of another name is touched.
func TestServerSweepsOldTicketsWhenItStarts(t *testing.T) {
	account, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := launch.Dir(account, "linux")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, strings.Repeat("ab", 16))
	other := filepath.Join(dir, "notes")
	at := time.Now().Add(-launch.MaxAge - time.Minute)
	for _, p := range []string{old, other} {
		if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	startIn(t, cfgWith(0, false), t.TempDir(), func(e *runEnv) { e.account, e.exe = account, "/opt/sitboard/bin/sitboard" })
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old ticket not swept: %v", err)
	}
	if _, err := os.Lstat(other); err != nil {
		t.Fatalf("a file of another name was swept: %v", err)
	}
}

// Under --no-state the tickets folder is not touched either.
func TestNoStateSweepsNothing(t *testing.T) {
	account, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := launch.Dir(account, "linux")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, strings.Repeat("ab", 16))
	at := time.Now().Add(-launch.MaxAge - time.Minute)
	if err := os.WriteFile(old, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(old, at, at); err != nil {
		t.Fatal(err)
	}
	cfg := cfgWith(0, false)
	cfg.noState = true
	startIn(t, cfg, t.TempDir(), func(e *runEnv) { e.account, e.exe = account, "/opt/sitboard/bin/sitboard" })
	if _, err := os.Lstat(old); err != nil {
		t.Fatalf("--no-state touched the tickets folder: %v", err)
	}
}
