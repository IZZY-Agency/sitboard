package launch

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/contract"
)

// fakeEnv records what the launcher asks of the outside world.
type fakeEnv struct {
	out      bytes.Buffer
	env      map[string]string
	terminal bool
	enter    bool
	asked    int
	runs     [][]string // shell, args...
	execs    [][]string
	chdirs   []string
	chdirErr error
	log      []string         // ask, flush, run, exec in order
	execErr  map[string]error // what Exec of a shell returns
	held     int              // times the message was held on screen
	flushes  int
	flushErr map[int]error // what the nth Flush (from 1) returns
}

func (f *fakeEnv) Env() Env {
	return Env{
		Out:      &f.out,
		Getenv:   func(k string) string { return f.env[k] },
		Terminal: f.terminal,
		Ask: func(prompt string) bool {
			f.asked++
			f.log = append(f.log, "ask")
			f.out.WriteString(prompt)
			return f.enter
		},
		Flush: func() error {
			f.flushes++
			f.log = append(f.log, "flush")
			return f.flushErr[f.flushes]
		},
		Chdir: func(dir string) error {
			f.chdirs = append(f.chdirs, dir)
			return f.chdirErr
		},
		Run: func(shell string, args []string) error {
			f.log = append(f.log, "run")
			f.runs = append(f.runs, append([]string{shell}, args...))
			return nil
		},
		Exec: func(shell string, args []string) error {
			f.log = append(f.log, "exec")
			f.execs = append(f.execs, append([]string{shell}, args...))
			return f.execErr[shell]
		},
		Hold: func() { f.held++ },
	}
}

const exLine = `'claude' '--permission-mode' 'plan' '--worktree' 'issue-34' 'Work on issue #34 of acme/widgets.'`

func launchCase(t *testing.T, tk Ticket) (Store, string, *fakeEnv) {
	t.Helper()
	s, _ := newStore(t)
	if tk.Folder == "" {
		tk.Folder = t.TempDir()
	}
	id, err := s.Write(tk)
	if err != nil {
		t.Fatal(err)
	}
	return s, id, &fakeEnv{env: map[string]string{"SHELL": "/bin/zsh"}, terminal: true, enter: true}
}

func withFolder(tk Ticket, folder string) Ticket { tk.Folder = folder; return tk }

func TestLauncherShowsTheCommandAndRunsItOnEnter(t *testing.T) {
	folder := t.TempDir()
	s, id, f := launchCase(t, withFolder(exTicket, folder))
	if code := Main(s, id, f.Env()); code != 0 {
		t.Fatalf("Main = %d; want 0\n%s", code, f.out.String())
	}
	out := f.out.String()
	for _, want := range []string{"start an agent on #34 of acme/widgets", exLine, folder, "Enter runs it, Ctrl-C cancels"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if f.asked != 1 {
		t.Fatalf("asked %d times; want once", f.asked)
	}
	// The session is not made in the folder (agterm gets no --cwd): the
	// launcher changes into it itself, once; the command and the shell
	// inherit that working directory (L15).
	if !slices.Equal(f.chdirs, []string{folder}) {
		t.Fatalf("changed into %q; want %q", f.chdirs, folder)
	}
	want := [][]string{{"/bin/zsh", "-l", "-i", "-c", exLine}}
	if !slices.EqualFunc(f.runs, want, slices.Equal) {
		t.Fatalf("runs = %q; want %q", f.runs, want)
	}
	// Then the session is the owner's login shell in that folder.
	if wantExec := [][]string{{"/bin/zsh", "-l"}}; !slices.EqualFunc(f.execs, wantExec, slices.Equal) {
		t.Fatalf("execs = %q; want %q", f.execs, wantExec)
	}
	// Input waiting is discarded before the command and before the shell
	// get the terminal (L2).
	if want := []string{"ask", "flush", "run", "flush", "exec"}; !slices.Equal(f.log, want) {
		t.Fatalf("order = %q; want %q", f.log, want)
	}
}

func TestLauncherRunsNothingWithoutAPlainEnter(t *testing.T) {
	folder := t.TempDir()
	s, id, f := launchCase(t, withFolder(exTicket, folder))
	f.enter = false
	Main(s, id, f.Env())
	if len(f.runs) != 0 {
		t.Fatalf("ran %q without Enter", f.runs)
	}
	if !strings.Contains(f.out.String(), "cancelled") {
		t.Errorf("output does not say it was cancelled:\n%s", f.out.String())
	}
	if want := [][]string{{"/bin/zsh", "-l"}}; !slices.EqualFunc(f.execs, want, slices.Equal) {
		t.Fatalf("execs = %q; want the login shell in the folder", f.execs)
	}
	if want := []string{"ask", "flush", "exec"}; !slices.Equal(f.log, want) {
		t.Fatalf("order = %q; want %q", f.log, want)
	}
}

func TestPlainEnterOnly(t *testing.T) {
	cases := []struct {
		line string
		want bool
	}{{"\n", true}, {"\r\n", false}, {"\r", false}, {"", false}, {"y\n", false}, {" \n", false}, {"\x1b\n", false}, {"\n\n", false}}
	for _, c := range cases {
		if got := PlainEnter(c.line); got != c.want {
			t.Errorf("PlainEnter(%q) = %v; want %v", c.line, got, c.want)
		}
	}
}

// A folder the launcher cannot change into: refused before anything is
// shown, and the session is his shell where it is.
func TestLauncherRefusesAFolderItCannotEnter(t *testing.T) {
	s, id, f := launchCase(t, withFolder(exTicket, ""))
	f.chdirErr = os.ErrPermission
	if code := Main(s, id, f.Env()); code == 0 {
		t.Fatal("Main = 0; want a refusal")
	}
	if f.asked != 0 || len(f.runs) != 0 || strings.Contains(f.out.String(), "Work on issue") {
		t.Fatalf("asked %d, ran %q, showed:\n%s", f.asked, f.runs, f.out.String())
	}
	if want := [][]string{{"/bin/zsh", "-l"}}; !slices.EqualFunc(f.execs, want, slices.Equal) {
		t.Fatalf("execs = %q; want %q", f.execs, want)
	}
}

func TestLauncherRefusesASecondRun(t *testing.T) {
	s, id, f := launchCase(t, exTicket)
	Main(s, id, f.Env())
	g := &fakeEnv{env: f.env, terminal: true, enter: true}
	if code := Main(s, id, g.Env()); code == 0 {
		t.Fatal("second run of the same ticket: want a refusal code")
	}
	if len(g.runs) != 0 || g.asked != 0 {
		t.Fatalf("second run asked %d, ran %q", g.asked, g.runs)
	}
	if want := [][]string{{"/bin/zsh", "-l"}}; !slices.EqualFunc(g.execs, want, slices.Equal) {
		t.Fatalf("execs = %q; want the login shell where it is", g.execs)
	}
}

func TestLauncherRefuses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		tk    Ticket
		spoil func(f *fakeEnv)
	}{
		"a tool not listed": {Ticket{Tool: "sh", Mode: contract.StartDefault, Repo: "acme/widgets", Number: 34}, nil},
		"a mode not listed": {Ticket{Tool: contract.StartCodex, Mode: contract.StartPlan, Repo: "acme/widgets", Number: 34}, nil},
		"a bad repository":  {withFolder(Ticket{Tool: contract.StartCodex, Mode: contract.StartDefault, Repo: "acme/w;x", Number: 34}, ""), nil},
		"a folder gone":     {withFolder(exTicket, "/nonexistent/sitboard-test"), nil},
		"a file":            {withFolder(exTicket, file), nil},
		"a relative folder": {withFolder(exTicket, "."), nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, id, f := launchCase(t, c.tk)
			if c.spoil != nil {
				c.spoil(f)
			}
			if code := Main(s, id, f.Env()); code == 0 {
				t.Fatalf("Main = 0; want a refusal\n%s", f.out.String())
			}
			if len(f.runs) != 0 || f.asked != 0 {
				t.Fatalf("asked %d, ran %q", f.asked, f.runs)
			}
			if len(f.execs) != 1 || f.execs[0][0] != "/bin/zsh" {
				t.Fatalf("execs = %q; want the login shell", f.execs)
			}
			if _, err := s.Take(id); err == nil {
				t.Fatal("ticket still there after a refusal")
			}
		})
	}
}

// L1: with standard input not a terminal, the launcher spends the ticket,
// says why and exits with a failure: no command and no shell, which could
// read commands from whatever standard input is (a pipe, a file). The same
// for a ticket that is not valid.
func TestLauncherNotATerminalExitsWithoutAShell(t *testing.T) {
	for _, valid := range []bool{true, false} {
		s, id, f := launchCase(t, exTicket)
		if !valid {
			s.Remove(id)
		}
		f.terminal = false
		if code := Main(s, id, f.Env()); code == 0 {
			t.Errorf("valid=%v: Main = 0; want a failure", valid)
		}
		if len(f.runs) != 0 || len(f.execs) != 0 || f.asked != 0 {
			t.Errorf("valid=%v: ran %q, exec'd %q, asked %d; want none", valid, f.runs, f.execs, f.asked)
		}
		if !strings.Contains(f.out.String(), "not a terminal") {
			t.Errorf("valid=%v: output does not say why:\n%s", valid, f.out.String())
		}
		if _, err := s.Take(id); err == nil {
			t.Errorf("valid=%v: the ticket was not spent", valid)
		}
	}
}

// L14: a $SHELL that cannot be started: /bin/sh -l is tried; when that
// fails too, the message stays on screen until a key, so the session does
// not close with it.
func TestLauncherShellThatCannotStart(t *testing.T) {
	gone := errors.New("no such file or directory")
	for name, c := range map[string]struct {
		failing []string
		held    int
	}{
		"$SHELL cannot start": {[]string{"/nonexistent/zsh"}, 0},
		"no shell can start":  {[]string{"/nonexistent/zsh", "/bin/sh"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			folder := t.TempDir()
			s, id, f := launchCase(t, withFolder(exTicket, folder))
			f.env["SHELL"], f.enter = "/nonexistent/zsh", false
			f.execErr = map[string]error{}
			for _, sh := range c.failing {
				f.execErr[sh] = gone
			}
			Main(s, id, f.Env())
			var shells []string
			for _, e := range f.execs {
				shells = append(shells, e[0])
			}
			if !slices.Equal(shells, []string{"/nonexistent/zsh", "/bin/sh"}) || f.held != c.held {
				t.Fatalf("exec'd %q, held %d; want $SHELL then /bin/sh, held %d\n%s", shells, f.held, c.held, f.out.String())
			}
			if !strings.Contains(f.out.String(), "could not start") {
				t.Fatalf("output does not say the shell could not start:\n%s", f.out.String())
			}
		})
	}
}

// L15: the launcher goes into the folder once; the command inherits that
// working directory instead of finding the folder by its path again: a
// folder renamed and replaced while the question waits does not move it.
func TestShellRunnerInheritsTheFolder(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	entered, moved := filepath.Join(base, "a"), filepath.Join(base, "b")
	if err := os.Mkdir(entered, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(entered)
	if err := os.Rename(entered, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(entered, 0o700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := ShellRunner(nil, &out, &out)("/bin/sh", []string{"-c", "pwd -P"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != moved {
		t.Fatalf("the command ran in %q; want the folder entered, now %q", got, moved)
	}
}

func TestLauncherRunsOnlyThroughAShellItKnows(t *testing.T) {
	for shell, runs := range map[string]bool{
		"/bin/sh": true, "/bin/bash": true, "/bin/zsh": true, "/opt/homebrew/bin/fish": true,
		"": false, "zsh": false, "/bin/tcsh": false, "/usr/bin/nu": false,
	} {
		t.Run(shell, func(t *testing.T) {
			folder := t.TempDir()
			s, id, f := launchCase(t, withFolder(exTicket, folder))
			f.env["SHELL"] = shell
			Main(s, id, f.Env())
			if got := len(f.runs) == 1; got != runs {
				t.Fatalf("ran = %v; want %v (runs %q)", got, runs, f.runs)
			}
			if !runs {
				out := f.out.String()
				if f.asked != 0 || !strings.Contains(out, exLine) || !strings.Contains(out, "run it yourself") {
					t.Fatalf("asked %d; want the command shown to run himself:\n%s", f.asked, out)
				}
			}
			login := shell
			if !filepath.IsAbs(shell) {
				login = "/bin/sh"
			}
			if want := [][]string{{login, "-l"}}; !slices.EqualFunc(f.execs, want, slices.Equal) {
				t.Fatalf("execs = %q; want %q", f.execs, want)
			}
		})
	}
}

func TestLauncherRefusesAnIDOfAnotherShape(t *testing.T) {
	s, _ := newStore(t)
	f := &fakeEnv{env: map[string]string{"SHELL": "/bin/zsh"}, terminal: true, enter: true}
	if code := Main(s, "../x", f.Env()); code == 0 || len(f.runs) != 0 || f.asked != 0 {
		t.Fatalf("Main = %d, asked %d, ran %q", code, f.asked, f.runs)
	}
}

// TestLauncherThroughRealShells runs the command through each real shell
// there is, with a throwaway home, and shows how each resolves the tool's
// quoted name: the owner's function is used in every shell; an alias only in
// fish (where an alias is a function), never in sh, bash or zsh, as the
// name is quoted: there the name is looked up on PATH. A stub put first on
// PATH by the rc file stands in for the tool, so the real one never runs.
func TestLauncherThroughRealShells(t *testing.T) {
	type rc struct{ file, path, function, alias string }
	posixPath := `PATH="$HOME/bin:$PATH"` + "\n"
	posixFn := `claude() { printf 'fn:%s|' "$@" > "$HOME/out"; }` + "\n"
	posixAlias := `alias claude='printf alias > "$HOME/out"; true'` + "\n"
	shells := map[string]rc{
		"sh":   {".profile", posixPath, posixFn, posixAlias},
		"bash": {".bash_profile", posixPath, posixFn, posixAlias},
		"zsh":  {".zshrc", posixPath, posixFn, posixAlias},
		"fish": {".config/fish/config.fish", "set -gx PATH $HOME/bin $PATH\n", "function claude; printf 'fn:%s|' $argv > $HOME/out; end\n", "alias claude 'printf alias > $HOME/out'\n"},
	}
	wantFn := "fn:--permission-mode|fn:plan|fn:--worktree|fn:issue-34|fn:Work on issue #34 of acme/widgets.|"
	for name, r := range shells {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Logf("%s not installed", name)
			continue
		}
		for _, kind := range []string{"function", "alias"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				for _, k := range []string{"ZDOTDIR", "XDG_CONFIG_HOME", "ENV", "BASH_ENV"} {
					t.Setenv(k, "")
					_ = os.Unsetenv(k)
				}
				body := r.path + r.function
				if kind == "alias" {
					body = r.path + r.alias
				}
				p := filepath.Join(home, r.file)
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				stub := filepath.Join(home, "bin", "claude")
				if err := os.MkdirAll(filepath.Dir(stub), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf path > \"$HOME/out\"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				// Guard: the stub must be the claude this shell finds, or the
				// real tool could run. Asked with the PATH line alone.
				if err := os.WriteFile(p, []byte(r.path), 0o600); err != nil {
					t.Fatal(err)
				}
				var found bytes.Buffer
				find := exec.Command(path, "-l", "-i", "-c", "command -v claude")
				find.Dir, find.Stdout = home, &found
				_ = find.Run()
				lines := strings.Split(strings.TrimSpace(found.String()), "\n")
				if lines[len(lines)-1] != stub {
					t.Fatalf("%s finds claude at %q, not the stub %q: stopping before the real tool can run", name, found.String(), stub)
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				folder := t.TempDir()
				s, id, f := launchCase(t, withFolder(exTicket, folder))
				f.env["SHELL"] = path
				var shellOut bytes.Buffer
				env := f.Env()
				env.Run = ShellRunner(nil, &shellOut, &shellOut)
				Main(s, id, env)
				got, _ := os.ReadFile(filepath.Join(home, "out"))
				want := wantFn
				if kind == "alias" {
					want = "path"
					if name == "fish" {
						want = "alias"
					}
				}
				if string(got) != want {
					t.Fatalf("%s %s: the tool ran as %q; want %q\nshell said: %s", name, kind, got, want, shellOut.String())
				}
			})
		}
	}
}

// plant writes tk as a ticket the way Write does, without Write's checks:
// a ticket changed after it was written.
func plant(t *testing.T, s Store, tk Ticket) string {
	t.Helper()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(tk)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("cd", 16)
	if err := os.WriteFile(filepath.Join(s.Dir, id), data, 0o600); err != nil {
		t.Fatal(err)
	}
	setAge(t, s, id, 0)
	return id
}

// L18: a ticket whose folder cannot be shown as it is (it is there, and
// can be entered) is refused, and the folder is not printed.
func TestLauncherRefusesAFolderThatCannotBeShown(t *testing.T) {
	for _, name := range []string{"gnp\u202eexe.sh", "a\x1b[2Jb", "a\u2066b"} {
		folder := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(folder, 0o700); err != nil {
			t.Fatal(err)
		}
		s, _ := newStore(t)
		id := plant(t, s, withFolder(exTicket, folder))
		f := &fakeEnv{env: map[string]string{"SHELL": "/bin/zsh"}, terminal: true, enter: true}
		if code := Main(s, id, f.Env()); code != 1 {
			t.Fatalf("%q: Main = %d; want a refusal", name, code)
		}
		if f.asked != 0 || len(f.runs) != 0 || len(f.chdirs) != 0 || strings.Contains(f.out.String(), name) {
			t.Fatalf("%q: asked %d, ran %q, entered %q, said %q", name, f.asked, f.runs, f.chdirs, f.out.String())
		}
		if !strings.Contains(f.out.String(), "the folder's name cannot be shown safely") {
			t.Fatalf("%q: said %q", name, f.out.String())
		}
	}
}

// N3: the agent starts only on a terminal whose queued input was cleared:
// a failed clear cancels, and the command stays shown.
func TestLauncherRunsNothingWhenTheQueueCannotBeCleared(t *testing.T) {
	s, id, f := launchCase(t, withFolder(exTicket, ""))
	f.flushErr = map[int]error{1: errors.New("flush failed")}
	if code := Main(s, id, f.Env()); code != 0 {
		t.Fatalf("Main = %d; want 0 (cancelled)", code)
	}
	if len(f.runs) != 0 || !strings.Contains(f.out.String(), exLine) || !strings.Contains(f.out.String(), "could not clear") {
		t.Fatalf("ran %q; said\n%s", f.runs, f.out.String())
	}
	if want := []string{"ask", "flush", "flush", "exec"}; !slices.Equal(f.log, want) {
		t.Fatalf("log %q; want %q", f.log, want)
	}
}

// N3: no shell, the owner's or the /bin/sh fallback, gets a terminal whose
// queued input sitboard could not clear: it says so, holds and exits.
func TestNoShellGetsAQueueThatCouldNotBeCleared(t *testing.T) {
	for name, c := range map[string]struct {
		failingShell bool
		flushErrAt   int
		execs        int
	}{
		"before the owner's shell":    {false, 2, 0},
		"before the /bin/sh fallback": {true, 3, 1},
	} {
		t.Run(name, func(t *testing.T) {
			s, id, f := launchCase(t, withFolder(exTicket, ""))
			if c.failingShell {
				f.execErr = map[string]error{"/bin/zsh": errors.New("no such file or directory")}
			}
			f.flushErr = map[int]error{c.flushErrAt: errors.New("flush failed")}
			if code := Main(s, id, f.Env()); code != 1 {
				t.Fatalf("Main = %d; want 1", code)
			}
			if len(f.execs) != c.execs || f.held != 1 || !strings.Contains(f.out.String(), "could not clear") {
				t.Fatalf("exec'd %q, held %d; want %d execs and a hold\n%s", f.execs, f.held, c.execs, f.out.String())
			}
		})
	}
	// The fallback gets a cleared queue too.
	s, id, f := launchCase(t, withFolder(exTicket, ""))
	f.execErr = map[string]error{"/bin/zsh": errors.New("no such file or directory")}
	Main(s, id, f.Env())
	if want := []string{"ask", "flush", "run", "flush", "exec", "flush", "exec"}; !slices.Equal(f.log, want) {
		t.Fatalf("log %q; want %q", f.log, want)
	}
}
