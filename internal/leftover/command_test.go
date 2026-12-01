package leftover

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var tip = strings.Repeat("ab", 20)

const self = "/usr/local/bin/sitboard"

// shells are the shells a copied line is written for, each with what makes
// it read one line and nothing of the user's.
var shells = [][]string{{"sh", "-c"}, {"bash", "--norc", "--noprofile", "-c"}, {"zsh", "-f", "-c"}, {"fish", "--no-config", "-c"}}

func TestCommandShapes(t *testing.T) {
	home := "/home/dev"
	q := func(ws ...string) string { return "'" + strings.Join(ws, "' '") + "'" }
	for _, c := range []struct{ got, want string }{
		{RemoveCommand(self, home, "/home/dev/code/app", "/home/dev/code/app-wt", "fix-x", tip),
			q(self, "leftovers", "remove", "--repo") + " ~/'code/app' '--worktree' ~/'code/app-wt' " + q("--branch", "fix-x", "--at", tip)},
		{RemoveCommand(self, home, "/home/dev/code/app", "", "fix-x", tip),
			q(self, "leftovers", "remove", "--repo") + " ~/'code/app' " + q("--branch", "fix-x", "--at", tip)},
		{RemoveCommand("/home/dev/go/bin/sitboard", home, "/home/dev/my app", "", "br'x", tip),
			"~/'go/bin/sitboard' " + q("leftovers", "remove", "--repo") + " ~/'my app' '--branch' 'br'\"'\"'x' " + q("--at", tip)},
		{strings.Join(GitLines(home, "/home/dev/code/app/.git", "/home/dev/code/app-wt", "fix-x"), "\n"),
			"'git' '--git-dir' ~/'code/app/.git' 'worktree' 'remove' ~/'code/app-wt'\n'git' '--git-dir' ~/'code/app/.git' 'branch' '-D' 'fix-x'"},
		{strings.Join(GitLines(home, "/home/dev/code/app/.git", "", "fix-x"), "\n"),
			"'git' '--git-dir' ~/'code/app/.git' 'branch' '-D' 'fix-x'"},
	} {
		if c.got != c.want {
			t.Errorf("\n got %s\nwant %s", c.got, c.want)
		}
	}
	for _, root := range []string{"/srv/app", "/home/dev", "/home/dev/a/../b"} {
		if got := RemoveCommand(self, home, root, "", "fix-x", tip); got != "" {
			t.Errorf("%s is not a folder under the home folder: %s", root, got)
		}
		if got := GitLines(home, root, "", "fix-x"); got != nil {
			t.Errorf("%s is not a folder under the home folder: %s", root, got)
		}
	}
	// A folder whose name only starts like the home folder is not under it.
	if got := RemoveCommand(self, "/home/dev/u", "/home/dev/ux/app", "", "fix-x", tip); got != "" {
		t.Errorf("a sibling of the home folder: %s", got)
	}
	if got := RemoveCommand(self, home, "/home/dev/app", "/srv/wt", "fix-x", tip); got != "" {
		t.Errorf("worktree outside home: %s", got)
	}
	if got := GitLines(home, "/home/dev/app/.git", "/srv/wt", "fix-x"); got != nil {
		t.Errorf("worktree outside home: %s", got)
	}
	for _, bin := range []string{"", "sitboard", "bin/sitboard", "/usr/local/../bin/sitboard", `/opt/a\b/sitboard`, "/opt/a\nb"} {
		if got := RemoveCommand(bin, home, "/home/dev/app", "", "fix-x", tip); got != "" {
			t.Errorf("binary %q: %s", bin, got)
		}
	}
	for _, at := range []string{"", "HEAD", tip[:39], strings.ToUpper(tip)} {
		if got := RemoveCommand(self, home, "/home/dev/app", "", "fix-x", at); got != "" {
			t.Errorf("commit %q: %s", at, got)
		}
	}
}

func TestNoLineForUnsafeNames(t *testing.T) {
	home := "/home/dev"
	for _, bad := range []string{`a\b`, "a\nb", "a\x00b", "a\u202eb", "a\u200bb", "a\u2028b", "\xff", ""} {
		if c := RemoveCommand(self, home, "/home/dev/"+bad, "", "x", tip); c != "" && bad != "" {
			t.Errorf("root %q: %s", bad, c)
		}
		if c := RemoveCommand(self, home, "/home/dev/r", "/home/dev/"+bad, "x", tip); c != "" && bad != "" {
			t.Errorf("worktree %q: %s", bad, c)
		}
		if c := GitLines(home, "/home/dev/r", "/home/dev/"+bad, "x"); c != nil && bad != "" {
			t.Errorf("worktree %q: %s", bad, c)
		}
		if c := RemoveCommand(self, home, "/home/dev/r", "", bad, tip); c != "" {
			t.Errorf("branch %q: %s", bad, c)
		}
		if c := GitLines(home, "/home/dev/r", "", bad); c != nil {
			t.Errorf("branch %q: %s", bad, c)
		}
	}
	// Names git refuses, or that read as an option, a pattern or a refspec.
	for _, bad := range []string{"-f", "HEAD", "@", "a b", "a~1", "a^", "a:b", "a?", "a*", "a[b", "a..b", "a@{1}",
		"a//b", "/a", "a/", "a.", ".a", "a/.b", "a.lock", "a/b.lock/c"} {
		if c := RemoveCommand(self, home, "/home/dev/r", "", bad, tip); c != "" {
			t.Errorf("branch %q: %s", bad, c)
		}
		if c := GitLines(home, "/home/dev/r", "", bad); c != nil {
			t.Errorf("branch %q: %s", bad, c)
		}
	}
	for _, ok := range []string{"fix-x", "feature/a.b", "user/x@y", `br'"$x`} {
		if c := RemoveCommand(self, home, "/home/dev/r", "", ok, tip); c == "" {
			t.Errorf("branch %q: no command", ok)
		}
	}
}

// echoStub writes an executable named name in dir that prints its arguments,
// one per line.
func echoStub(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The copied lines, pasted into sh, bash, zsh and fish, hand the program
// exactly the arguments they name: stubs of sitboard and git print them, for
// awkward folders and branch names, under the home folder and outside it.
func TestPastedLineArrivesIntact(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	gitDir := filepath.Join(base, "stubs")
	echoStub(t, gitDir, "git")
	odd := `it's a $HOME *dir`
	repo, wt := filepath.Join(home, odd, "re po"), filepath.Join(home, "~wt=1 -x")
	type line struct {
		line string
		want []string
	}
	var lines []line
	for _, bin := range []string{echoStub(t, filepath.Join(home, odd, "bin"), "sitboard"), echoStub(t, filepath.Join(base, "opt tools", "$x"), "sitboard")} {
		lines = append(lines,
			line{RemoveCommand(bin, home, repo, wt, `br'"$x`, tip),
				[]string{"leftovers", "remove", "--repo", repo, "--worktree", wt, "--branch", `br'"$x`, "--at", tip}},
			line{RemoveCommand(bin, home, repo, "", "=feature/a.b@c", tip),
				[]string{"leftovers", "remove", "--repo", repo, "--branch", "=feature/a.b@c", "--at", tip}})
	}
	gl := GitLines(home, filepath.Join(repo, ".git"), wt, `br'"$x`)
	if len(gl) != 2 {
		t.Fatalf("git lines %q", gl)
	}
	lines = append(lines,
		line{gl[0], []string{"--git-dir", filepath.Join(repo, ".git"), "worktree", "remove", wt}},
		line{gl[1], []string{"--git-dir", filepath.Join(repo, ".git"), "branch", "-D", `br'"$x`}})
	ran := 0
	for _, c := range lines {
		if c.line == "" {
			t.Fatalf("no line for %q", c.want)
		}
		want := strings.Join(c.want, "\n") + "\n"
		for _, sh := range shells {
			path, err := exec.LookPath(sh[0])
			if err != nil {
				continue
			}
			cmd := exec.Command(path, append(slices.Clone(sh[1:]), c.line)...)
			cmd.Env = append(os.Environ(), "HOME="+home, "BASH_ENV=", "ENV=", "PATH="+gitDir+":"+os.Getenv("PATH"))
			out, err := cmd.Output()
			if err != nil {
				t.Errorf("%s: %v: %s", sh[0], err, c.line)
				continue
			}
			if string(out) != want {
				t.Errorf("%s read %s\n%s\nwant:\n%s", sh[0], c.line, out, want)
			}
			ran++
		}
	}
	if ran == 0 {
		t.Skip("no shell found")
	}
}

// A zsh global alias expands wherever its name stands as a word, so a word
// written bare could reach the program as another one (parked branch, review
// 5, finding 16): every word of a line is quoted, and an alias of each
// changes nothing.
func TestPastedLineIgnoresZshGlobalAliases(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("zsh not installed")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home, zdot, stubs := filepath.Join(base, "home"), filepath.Join(base, "zdot"), filepath.Join(base, "stubs")
	if err := os.MkdirAll(zdot, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := echoStub(t, filepath.Join(home, "bin"), "sitboard")
	echoStub(t, stubs, "git")
	repo, wt := filepath.Join(home, "repo"), filepath.Join(home, "wt")
	gl := GitLines(home, filepath.Join(repo, ".git"), wt, "fix-x")
	lines := []struct {
		line string
		want []string
	}{
		{RemoveCommand(bin, home, repo, wt, "fix-x", tip),
			[]string{"leftovers", "remove", "--repo", repo, "--worktree", wt, "--branch", "fix-x", "--at", tip}},
		{gl[0], []string{"--git-dir", filepath.Join(repo, ".git"), "worktree", "remove", wt}},
		{gl[1], []string{"--git-dir", filepath.Join(repo, ".git"), "branch", "-D", "fix-x"}},
	}
	aliases := "alias git=other\n"
	for _, w := range []string{"fix-x", tip, "bin/sitboard", "repo", "wt", "leftovers", "remove", "--repo", "--worktree",
		"--branch", "--at", "git", "--git-dir", ".git", "worktree", "branch", "-D"} {
		aliases += "alias -g -- '" + w + "'=other\n"
	}
	if err := os.WriteFile(filepath.Join(zdot, ".zshenv"), []byte(aliases), 0o644); err != nil {
		t.Fatal(err)
	}
	zrun := func(line string) string {
		cmd := exec.Command(zsh, "-c", line)
		cmd.Env = append(os.Environ(), "HOME="+home, "ZDOTDIR="+zdot, "PATH="+stubs+":"+os.Getenv("PATH"))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("zsh: %v: %s", err, line)
		}
		return string(out)
	}
	if got := zrun("print -r -- remove"); got != "other\n" {
		t.Fatalf("the alias is not in force: %q", got)
	}
	for _, c := range lines {
		if got, want := zrun(c.line), strings.Join(c.want, "\n")+"\n"; got != want {
			t.Errorf("zsh read %s\n%s\nwant:\n%s", c.line, got, want)
		}
	}
}

// unshownCases is the table of characters both sides test: what a line to
// copy may hold, and what it may not (blank-looking, invisible, control).
func unshownCases(t *testing.T) (rejected, accepted map[string]string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "unshown.json"))
	if err != nil {
		t.Fatal(err)
	}
	var c struct{ Rejected, Accepted map[string]string }
	if err := json.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.Rejected, c.Accepted
}

// A path or branch name with a character the page would not show as it is
// gets no line: the same table of cases as the page's own test.
func TestNoLineHoldsAnUnshownCharacter(t *testing.T) {
	rejected, accepted := unshownCases(t)
	for cp, name := range rejected {
		r, err := strconv.ParseUint(cp, 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		if s := "a" + string(rune(r)) + "b"; safe(s) {
			t.Errorf("U+%s (%s) passes", cp, name)
		}
	}
	for cp, name := range accepted {
		r, err := strconv.ParseUint(cp, 16, 32)
		if err != nil {
			t.Fatal(err)
		}
		if s := "a" + string(rune(r)) + "b"; !safe(s) {
			t.Errorf("U+%s (%s) is refused", cp, name)
		}
	}
}
