package leftover

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// procsThen runs then while the command looks at processes: the slow probe
// after the first status read, where a change can slip in.
type procsThen func()

func (f procsThen) Procs(context.Context) ([]model.Proc, error) {
	f()
	return nil, nil
}

// A file git ignores saved, or the worktree switched to another branch,
// after the first checks: the last reads before the removal see it, and
// nothing is removed.
func TestRemoveReadsTheWorktreeLastBeforeRemovingIt(t *testing.T) {
	l := mergedLab(t, "late-ign", "late-switch")
	l.write(filepath.Join(l.repo, ".git"), "info/exclude", ".env\n")

	c := l.removal("late-ign", true)
	c.m.Procs = procsThen(func() { l.write(l.wt("late-ign"), ".env", "secret\n") })
	c.refused("git-ignored")

	c = l.removal("late-switch", true)
	c.m.Procs = procsThen(func() { run(t, l.wt("late-switch"), "switch", "-q", "-c", "elsewhere") })
	c.refused("no longer that worktree")
}

// moveFirst moves the branch elsewhere just before the command's step that
// deletes it: the deletion is git's own compare-and-delete, so it fails.
type moveFirst struct {
	Git
	t          *testing.T
	repo, name string
	to         string
}

func (g moveFirst) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 0 && (args[0] == "update-ref" || args[0] == "branch") {
		run(g.t, g.repo, "update-ref", "refs/heads/"+g.name, g.to)
	}
	return g.Git.Run(ctx, dir, args...)
}

// The branch is deleted only while it still points at the merged head, as
// git checks it under its ref lock; its settings go with it.
func TestRemoveDeletesTheBranchOnlyAtTheHead(t *testing.T) {
	l := mergedLab(t, "racy", "tidy")
	other := run(t, l.repo, "rev-parse", "origin/main")
	run(t, l.repo, "worktree", "remove", l.wt("racy"))
	run(t, l.repo, "worktree", "remove", l.wt("tidy"))

	c := l.removal("racy", false)
	c.m.Git = moveFirst{Git: c.m.Git, t: t, repo: l.repo, name: "racy", to: other}
	c.refused("kept branch racy")
	if got := run(t, l.repo, "rev-parse", "racy"); got != other {
		t.Fatalf("branch at %s, want %s", got, other)
	}

	run(t, l.repo, "config", "branch.tidy.description", "notes")
	c = l.removal("tidy", false)
	if done, err := c.run(); err != nil || c.branchThere() {
		t.Fatalf("got %q, %v", done, err)
	}
	if out, err := exec.Command("git", "-C", l.repo, "config", "--get", "branch.tidy.description").Output(); err == nil {
		t.Fatalf("settings left: %q", out)
	}
}

// A repository of its own inside the worktree, in a folder git tracks: its
// history is not the merged head's, so nothing is removed.
func TestRemoveRefusesAnotherRepositoryInside(t *testing.T) {
	l := mergedLab(t, "nest", "nestfile")
	for _, n := range []string{"nest", "nestfile"} {
		l.write(l.wt(n), "lib/a.txt", "x\n")
		run(t, l.wt(n), "add", "lib/a.txt")
		run(t, l.wt(n), "commit", "-q", "-m", "lib")
	}
	run(t, filepath.Join(l.wt("nest"), "lib"), "init", "-q")
	c := l.removal("nest", true)
	c.rm.At = run(t, l.repo, "rev-parse", "nest")
	c.refused("another repository")

	// a gitfile pointing elsewhere counts as one too
	l.write(l.wt("nestfile"), "lib/.git", "gitdir: /elsewhere\n")
	c = l.removal("nestfile", true)
	c.rm.At = run(t, l.repo, "rev-parse", "nestfile")
	c.refused("another repository")
}

// A worktree on another disk than its repository may differ in how names
// are compared: the list does not vouch for it, and the command refuses.
func TestAWorktreeOnAnotherDiskIsNotInTheSafeClass(t *testing.T) {
	l := mergedLab(t, "far", "near")
	was := VolumeOf
	t.Cleanup(func() { VolumeOf = was })
	VolumeOf = func(p string) (uint64, error) {
		if strings.HasPrefix(filepath.Base(p), "wt-far") {
			return 2, nil
		}
		return 1, nil
	}
	items, _ := l.scan(nil, nil)
	if !items["far"].OtherDisk || items["near"].OtherDisk {
		t.Fatalf("far %+v, near %+v", items["far"], items["near"])
	}
	l.removal("far", true).refused("another disk")

	VolumeOf = func(string) (uint64, error) { return 0, errors.New("no stat") }
	items, _ = l.scan(nil, nil)
	if !items["near"].OtherDisk {
		t.Fatalf("near %+v: a disk it cannot tell counts as another", items["near"])
	}
	l.removal("near", true).refused("another disk")
}

// Names the file system may take for one another beyond ASCII case (ſ and
// s on APFS): only plain ASCII names are folded, and a repository with any
// other branch or checkout name gets no remove command.
func TestANameBeyondASCIIIsNotInTheSafeClass(t *testing.T) {
	if fold("FIX") != "fix" || fold("fix-ſ") != "fix-ſ" || fold("FIX-É") != "FIX-É" {
		t.Fatalf("fold: %q %q %q", fold("FIX"), fold("fix-ſ"), fold("FIX-É"))
	}
	l := mergedLab(t, "fix-s")
	items, _ := l.scan(nil, nil)
	if items["fix-s"].OddName {
		t.Fatalf("plain repository: %+v", items["fix-s"])
	}
	run(t, l.repo, "branch", "zé", "origin/main")
	items, _ = l.scan(nil, nil)
	if !items["fix-s"].OddName {
		t.Fatalf("a repository with a name beyond ASCII: %+v", items["fix-s"])
	}
	l.removal("fix-s", true).refused("not plain ASCII")

	c := l.removal("fix-s", true)
	c.rm.Branch = "fix-ſ"
	if _, err := c.run(); err == nil || !strings.Contains(err.Error(), "not a branch name sitboard removes") {
		t.Fatalf("got %v", err)
	}
}

// A process, or the command itself, working in the worktree through another
// path to the same folder (a bind mount on Linux; here a symbolic link
// stands in for it): the folder is compared by identity, not by its path.
func TestRemoveSeesTheWorktreeThroughAnotherPath(t *testing.T) {
	l := mergedLab(t, "alias")
	if err := os.Symlink(l.wt("alias"), filepath.Join(l.dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	l.write(l.wt("alias"), "sub/a.txt", "x\n")
	run(t, l.wt("alias"), "add", "sub/a.txt")
	run(t, l.wt("alias"), "commit", "-q", "-m", "sub")
	at := run(t, l.repo, "rev-parse", "alias")

	c := l.removal("alias", true)
	c.rm.At = at
	c.m.Procs = fakeProcs{procs: []model.Proc{{PID: 7, Cwd: filepath.Join(l.dir, "elsewhere", "sub")}}}
	c.refused("in use")

	c = l.removal("alias", true)
	c.rm.At = at
	c.m.Cwd = filepath.Join(l.dir, "elsewhere")
	c.refused("inside")
}

// Final check, U5: a process, or the command, working through another path
// to a folder INSIDE the worktree (a bind mount of a subfolder; here a
// symbolic link stands in for it) is seen by that folder's identity too.
func TestRemoveSeesASubfolderOfTheWorktreeThroughAnotherPath(t *testing.T) {
	l := mergedLab(t, "deep")
	l.write(l.wt("deep"), "sub/inner/a.txt", "x\n")
	run(t, l.wt("deep"), "add", "sub/inner/a.txt")
	run(t, l.wt("deep"), "commit", "-q", "-m", "sub")
	at := run(t, l.repo, "rev-parse", "deep")
	if err := os.Symlink(filepath.Join(l.wt("deep"), "sub"), filepath.Join(l.dir, "subalias")); err != nil {
		t.Fatal(err)
	}

	c := l.removal("deep", true)
	c.rm.At = at
	c.m.Procs = fakeProcs{procs: []model.Proc{{PID: 7, Cwd: filepath.Join(l.dir, "subalias", "inner")}}}
	c.refused("in use")

	c = l.removal("deep", true)
	c.rm.At = at
	c.m.Cwd = filepath.Join(l.dir, "subalias")
	c.refused("inside")
}

// A ref of the worktree's own (refs/worktree, refs/bisect, refs/rewritten)
// can be the last name of a commit the merged head does not hold, and goes
// with the worktree: nothing is removed.
func TestRemoveRefusesAWorktreeWithRefsOfItsOwn(t *testing.T) {
	refs := map[string]string{"cp": "refs/worktree/cp", "bis": "refs/bisect/bad", "rew": "refs/rewritten/onto"}
	l := mergedLab(t, "cp", "bis", "rew")
	for name, ref := range refs {
		run(t, l.wt(name), "update-ref", ref, "HEAD~1")
		l.removal(name, true).refused("ref of its own")
	}
}

// The plain git lines name the repository by its git folder: an exported
// GIT_DIR does not send them to another repository, and with the clone's
// .git gone they fail instead of reaching a repository around it.
func TestGitLinesActOnTheirOwnRepositoryOnly(t *testing.T) {
	l := mergedLab(t, "fx")
	other := filepath.Join(l.dir, "other")
	run(t, l.dir, "init", "-q", "-b", "main", "other")
	run(t, other, "commit", "-q", "--allow-empty", "-m", "i")
	run(t, other, "branch", "fx")
	paste := func(line string, env ...string) error {
		cmd := exec.Command("sh", "-c", line)
		cmd.Dir = l.dir
		cmd.Env = append(append(labEnv(), "HOME="+l.dir), env...)
		out, err := cmd.CombinedOutput()
		t.Logf("%s: %v %s", line, err, out)
		return err
	}
	items, _ := l.scan(nil, nil)
	if want := filepath.Join(l.repo, ".git"); items["fx"].GitDir != want {
		t.Fatalf("the scan recorded git folder %q, want %q", items["fx"].GitDir, want)
	}
	gl := GitLines(l.dir, items["fx"].GitDir, l.wt("fx"), "fx")
	for _, line := range gl {
		if err := paste(line, "GIT_DIR="+filepath.Join(other, ".git")); err != nil {
			t.Fatal(err)
		}
	}
	if run(t, other, "branch", "--list", "fx") == "" || run(t, l.repo, "branch", "--list", "fx") != "" {
		t.Fatalf("the lines acted on the wrong repository: %q", gl)
	}

	// a clone inside another repository, its .git gone
	inner := filepath.Join(other, "inner")
	run(t, other, "init", "-q", "-b", "main", "inner")
	run(t, inner, "commit", "-q", "--allow-empty", "-m", "i")
	run(t, inner, "branch", "fx")
	if err := os.Rename(filepath.Join(inner, ".git"), filepath.Join(l.dir, "inner.git")); err != nil {
		t.Fatal(err)
	}
	line := GitLines(l.dir, filepath.Join(inner, ".git"), "", "fx")[0]
	if err := paste(line); err == nil || run(t, other, "branch", "--list", "fx") == "" {
		t.Fatalf("%s ran on the repository around the clone", line)
	}
}

// A reference-transaction hook can mirror the branch's deletion elsewhere
// or veto it after the worktree went: the row gets no remove command, and
// the command refuses.
func TestARepositoryWithARefHookIsNotInTheSafeClass(t *testing.T) {
	l := mergedLab(t, "hooked")
	items, _ := l.scan(nil, nil)
	if items["hooked"].RefHook {
		t.Fatalf("no hook yet: %+v", items["hooked"])
	}
	l.write(filepath.Join(l.repo, ".git", "hooks"), "reference-transaction", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(l.repo, ".git", "hooks", "reference-transaction"), 0o755); err != nil {
		t.Fatal(err)
	}
	items, _ = l.scan(nil, nil)
	if !items["hooked"].RefHook {
		t.Fatalf("hook: %+v", items["hooked"])
	}
	l.removal("hooked", true).refused("reference-transaction hook")
}

// Work stashed on the branch after the line was copied leaves the worktree
// clean: the command refuses while a stash names the branch, or names no
// branch it can read; a stash on another branch does not hold it.
func TestRemoveRefusesWhileAStashMayBeTheBranchs(t *testing.T) {
	l := mergedLab(t, "stashed", "odd", "free")
	l.write(l.wt("stashed"), "work.txt", "x\n")
	run(t, l.wt("stashed"), "stash", "-q", "-u")
	l.removal("stashed", true).refused("stash")

	kept := run(t, l.repo, "rev-parse", "stash@{0}")
	run(t, l.wt("stashed"), "stash", "drop", "-q")
	l.write(l.repo, "elsewhere.txt", "x\n")
	run(t, l.repo, "stash", "-q", "-u")
	if done, err := l.removal("free", true).run(); err != nil {
		t.Fatalf("a stash on main held it: %q, %v", done, err)
	}

	run(t, l.repo, "stash", "store", "-q", "-m", "kept by hand", kept)
	l.removal("odd", true).refused("stash")
	// more stashes than the scan reads: refused, whatever they say
	many := slices.Repeat([]model.Stash{{Subject: "On main: x"}}, maxStashes+1)
	if stashFree(many[:maxStashes], "odd") != nil || stashFree(many, "odd") == nil {
		t.Fatal("the stash count")
	}
	for _, subject := range []string{"kept: by hand", "On main", "WIP on (no branch): x", "On ODD: x"} {
		if stashFree([]model.Stash{{Subject: subject}}, "odd") == nil {
			t.Errorf("a stash %q let it through", subject)
		}
	}
}

// Two local branches whose names differ only in case: the command refuses
// to delete either, so the list offers it for neither; a checkout's name
// counts the same.
func TestACaseNamesakeIsNotInTheSafeClass(t *testing.T) {
	l := mergedLab(t, "topic", "plain")
	other := run(t, l.repo, "rev-parse", "origin/main")
	run(t, l.repo, "pack-refs", "--all")
	packed := filepath.Join(l.repo, ".git", "packed-refs")
	b, err := os.ReadFile(packed)
	if err != nil {
		t.Fatal(err)
	}
	head, refs, _ := strings.Cut(string(b), "\n")
	lines := append(strings.Split(strings.TrimSpace(refs), "\n"), other+" refs/heads/TOPIC")
	slices.SortFunc(lines, func(x, y string) int { return strings.Compare(x[41:], y[41:]) })
	if err := os.WriteFile(packed, []byte(head+"\n"+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	items, _ := l.scan(nil, nil)
	if !items["topic"].Namesake || items["plain"].Namesake {
		t.Fatalf("topic %+v, plain %+v", items["topic"], items["plain"])
	}
	l.removal("topic", true).refused("only in case")

	inv := model.RepoInventory{Worktrees: []model.Worktree{{Path: "/x", Branch: model.Of("Plain")}}}
	if !namesake(inv, "plain") || namesake(inv, "Plain") || namesake(inv, "other") {
		t.Fatal("a checkout's name")
	}
}

// stopAt is Ctrl-C pressed just as the command's nth read of a kind
// returns (Inventory, or a git call it runs by name: for-each-ref is the
// worktree's own refs, its last read before git removes it); ended
// records whether that read's context ended with the user's.
type stopAt struct {
	Git
	stop  context.CancelFunc
	kind  string
	n     int
	seen  map[string]int
	ended *bool
}

func (g stopAt) after(ctx context.Context, kind string) {
	if g.seen[kind]++; kind == g.kind && g.seen[kind] == g.n {
		g.stop()
		*g.ended = ctx.Err() != nil
	}
}

func (g stopAt) Inventory(ctx context.Context, root string) (model.RepoInventory, error) {
	defer g.after(ctx, "inventory")
	return g.Git.Inventory(ctx, root)
}

func (g stopAt) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	defer g.after(ctx, args[0])
	return g.Git.Run(ctx, dir, args...)
}

// Ctrl-C during the last read before a step that changes something: that
// step does not start, and the read was the user's to stop. Stopped while
// the branch is checked again after the worktree went, the branch is kept.
func TestRemoveStartsNothingOnceStopped(t *testing.T) {
	l := mergedLab(t, "late", "after", "cfg")
	try := func(name, kind string, n int) ([]string, error) {
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		c := l.removal(name, true)
		ended := false
		c.m.Git = stopAt{Git: c.m.Git, stop: stop, kind: kind, n: n, seen: map[string]int{}, ended: &ended}
		done, err := Remove(ctx, c.m, c.rm)
		if !ended && kind != "update-ref" { // a step that changes something finishes
			t.Errorf("%s: the read ran on a context Ctrl-C does not end", name)
		}
		return done, err
	}
	// the second listing of its refs is the last read before git worktree
	// remove
	if done, err := try("late", "for-each-ref", 2); err == nil || len(done) != 0 {
		t.Fatalf("got %q, %v", done, err)
	}
	if _, err := os.Stat(l.wt("late")); err != nil {
		t.Fatalf("worktree removed after Ctrl-C: %v", err)
	}
	// the second Inventory checks the branch after the worktree went
	done, err := try("after", "inventory", 2)
	if err == nil || len(done) != 1 || !strings.HasPrefix(done[0], "removed worktree") {
		t.Fatalf("got %q, %v", done, err)
	}
	if run(t, l.repo, "branch", "--list", "after") == "" {
		t.Fatal("branch deleted after Ctrl-C")
	}
	// stopped as the branch went: its settings are not touched after
	run(t, l.repo, "config", "branch.cfg.description", "notes")
	if done, err := try("cfg", "update-ref", 1); err != nil || len(done) != 3 || !strings.HasPrefix(done[2], "kept the settings of branch cfg, if it has any (stopped)") {
		t.Fatalf("got %q, %v", done, err)
	}
	if run(t, l.repo, "config", "--get", "branch.cfg.description") != "notes" {
		t.Fatal("settings removed after Ctrl-C")
	}
}

// failRemove is a git worktree remove that fails, after doing what first
// does: exit 255, as when git's deletion failed part way; 128 (fatal), as
// when it refuses before deleting, or dies for want of memory while
// deleting; timeout is the run's own end.
type failRemove struct {
	Git
	first   func()
	fatal   bool
	timeout bool
}

func (g failRemove) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	if len(args) > 1 && args[0] == "worktree" && args[1] == "remove" {
		g.first()
		switch {
		case g.fatal:
			return nil, []byte("fatal: cannot remove a locked working tree;\n"), 128, nil
		case g.timeout:
			return nil, nil, 0, context.DeadlineExceeded
		}
		return nil, []byte("error: failed to delete\n"), 255, nil
	}
	return g.Git.Run(ctx, dir, args...)
}

// A removal git gave up on never says the worktree was kept: no exit status
// shows that git deleted nothing (it can die, exit 128, after it began
// deleting). Read as whole, the tracked checkout still verifies but git may
// have removed empty folders; otherwise it may be partly removed, and the
// message says what to look at (final check, U12).
func TestRemoveSaysWhenAFailedRemovalMayHaveLeftPart(t *testing.T) {
	l := mergedLab(t, "whole", "part")
	for _, n := range []string{"whole", "part"} {
		l.write(l.wt(n), "a.txt", "x\n")
		run(t, l.wt(n), "add", "a.txt")
		run(t, l.wt(n), "commit", "-q", "-m", "a")
	}
	try := func(name string, first func(), fatal, timeout bool) error {
		c := l.removal(name, true)
		c.rm.At = run(t, l.repo, "rev-parse", name)
		c.m.Git = failRemove{Git: c.m.Git, first: first, fatal: fatal, timeout: timeout}
		_, err := c.run()
		return err
	}
	for _, how := range []struct{ fatal, timeout bool }{{true, false}, {false, false}, {false, true}} {
		err := try("whole", func() {}, how.fatal, how.timeout)
		if err == nil || !strings.Contains(err.Error(), "the tracked checkout still verifies, but git may have removed empty folders") || strings.Contains(err.Error(), "kept worktree") {
			t.Fatalf("whole, %+v: %v", how, err)
		}
	}
	err := try("part", func() {
		if err := os.Remove(filepath.Join(l.wt("part"), "a.txt")); err != nil {
			t.Fatal(err)
		}
	}, false, false)
	if err == nil || !strings.Contains(err.Error(), "may be partly removed") || strings.Contains(err.Error(), "kept worktree") {
		t.Fatalf("part: %v", err)
	}
	// Ctrl-C while git removed it: what is left is still read
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	c := l.removal("whole", true)
	c.rm.At = run(t, l.repo, "rev-parse", "whole")
	c.m.Git = failRemove{Git: c.m.Git, first: stop, fatal: true}
	if _, err := Remove(ctx, c.m, c.rm); err == nil || !strings.Contains(err.Error(), "the tracked checkout still verifies") {
		t.Fatalf("stopped: %v", err)
	}
}

// undrained is git whose steps that change something exit 0 while a helper
// keeps their output open (source.ErrUndrained).
type undrained struct{ Git }

func (g undrained) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	out, stderr, code, err := g.Git.Run(ctx, dir, args...)
	if err == nil && code == 0 && (args[0] == "worktree" || args[0] == "update-ref") {
		return out, stderr, 0, source.ErrUndrained
	}
	return out, stderr, code, err
}

// Review round 1, T19: a step git finished with exit 0 is done, even when
// what it printed could not all be read.
func TestRemoveTakesAnUndrainedSuccessAsDone(t *testing.T) {
	l := mergedLab(t, "drain")
	c := l.removal("drain", true)
	c.m.Git = undrained{c.m.Git}
	done, err := c.run()
	if err != nil || len(done) != 2 {
		t.Fatalf("got %q, %v; want the worktree and the branch removed", done, err)
	}
}

// lastRead records the git reads and steps Remove makes, and runs then
// right after the second probe for the worktree's own refs, the one before
// the last status.
type lastRead struct {
	Git
	calls *[]string
	then  func()
}

func (g lastRead) TreeStatus(ctx context.Context, dir string) (model.TreeStatus, error) {
	*g.calls = append(*g.calls, "TreeStatus")
	return g.Git.TreeStatus(ctx, dir)
}

func (g lastRead) LastStatus(ctx context.Context, dir string) (model.TreeStatus, error) {
	*g.calls = append(*g.calls, "LastStatus")
	return g.Git.LastStatus(ctx, dir)
}

func (g lastRead) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	*g.calls = append(*g.calls, args[0])
	out, stderr, code, err := g.Git.Run(ctx, dir, args...)
	if args[0] == "for-each-ref" && slices.Index(*g.calls, "for-each-ref") < len(*g.calls)-1 {
		g.then() // the second probe: the one in the status read before the last
	}
	return out, stderr, code, err
}

// Final check, U1: the last git process before `git worktree remove` is one
// status read of the branch, the head and every untracked and ignored
// entry; a file saved after any earlier probe is seen.
func TestRemoveMakesOneStatusTheLastRead(t *testing.T) {
	l := mergedLab(t, "order", "late")
	l.write(filepath.Join(l.repo, ".git"), "info/exclude", ".env\n")
	var calls []string
	c := l.removal("order", true)
	c.m.Git = lastRead{Git: c.m.Git, calls: &calls, then: func() {}}
	if _, err := c.run(); err != nil {
		t.Fatal(err)
	}
	i := slices.Index(calls, "worktree")
	if i < 1 || calls[i-1] != "LastStatus" || slices.Contains(calls[:i-1], "LastStatus") {
		t.Fatalf("calls %q: want one LastStatus right before the removal", calls)
	}
	calls = nil
	c = l.removal("late", true)
	c.m.Git = lastRead{Git: c.m.Git, calls: &calls, then: func() { l.write(l.wt("late"), ".env", "secret\n") }}
	c.refused("git-ignored")
}

// comeBack is git whose worktree removal is followed at once by the same
// worktree checked out again, on the same branch.
type comeBack struct {
	Git
	t        *testing.T
	repo, wt string
	branch   string
}

func (g comeBack) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	out, stderr, code, err := g.Git.Run(ctx, dir, args...)
	if args[0] == "worktree" && args[1] == "remove" && code == 0 && err == nil {
		run(g.t, g.repo, "worktree", "add", "-q", g.wt, g.branch)
	}
	return out, stderr, code, err
}

// Final check, U2: a branch checked out again between the two steps is
// kept: update-ref would delete it from under that checkout.
func TestRemoveKeepsABranchCheckedOutAgain(t *testing.T) {
	l := mergedLab(t, "again")
	c := l.removal("again", true)
	c.m.Git = comeBack{Git: c.m.Git, t: t, repo: l.repo, wt: l.wt("again"), branch: "again"}
	done, err := c.run()
	if err == nil || !strings.Contains(err.Error(), "kept branch again: it is checked out again") || len(done) != 1 {
		t.Fatalf("got %q, %v; want the worktree removed and the branch kept", done, err)
	}
	if got := run(t, l.repo, "rev-parse", "again"); got != c.rm.At {
		t.Fatalf("branch again is at %q, want it kept at %s", got, c.rm.At)
	}
}

// Final check, U4: a repository that ignores case (core.ignoreCase) on a
// file system that tells cases apart can overlook an untracked file whose
// name differs from a tracked one only in case: the list does not vouch for
// its worktree, and the command refuses it.
func TestAWorktreeThatIgnoresCaseOnACaseSensitiveDiskIsNotSafe(t *testing.T) {
	l := mergedLab(t, "blind", "seeing")
	was := TellsCase
	t.Cleanup(func() { TellsCase = was })
	TellsCase = func(dir string) (bool, error) { return strings.HasPrefix(filepath.Base(dir), "wt-blind"), nil }
	run(t, l.repo, "config", "core.ignorecase", "true")
	items, _ := l.scan(nil, nil)
	if !items["blind"].IgnoreCase || items["seeing"].IgnoreCase {
		t.Fatalf("blind %+v, seeing %+v", items["blind"], items["seeing"])
	}
	l.removal("blind", true).refused("ignores case")

	TellsCase = func(string) (bool, error) { return false, errors.New("no stat") }
	if items, _ = l.scan(nil, nil); !items["seeing"].IgnoreCase {
		t.Fatalf("seeing %+v: a file system it cannot tell counts as telling cases apart", items["seeing"])
	}
	l.removal("seeing", true).refused("ignores case")

	TellsCase = func(string) (bool, error) { return true, nil }
	run(t, l.repo, "config", "core.ignorecase", "false")
	if items, _ = l.scan(nil, nil); items["seeing"].IgnoreCase {
		t.Fatalf("seeing %+v: a repository that tells cases apart is safe", items["seeing"])
	}
}

// TellsCase answers for the file system it is asked about: a case-flipped
// spelling of the worktree's own gitfile is the same file only where case
// is not told apart.
func TestTellsCaseLooksAtTheFileSystem(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".git"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Lstat(filepath.Join(dir, ".GIT"))
	tells, terr := TellsCase(dir)
	if terr != nil || tells != errors.Is(err, os.ErrNotExist) {
		t.Fatalf("TellsCase %v, %v; .GIT %v", tells, terr, err)
	}
	if _, err := TellsCase(filepath.Join(dir, "none")); err == nil {
		t.Fatal("a folder with no gitfile has no answer")
	}
}

// lockConfig is git whose config file another git holds locked when the
// command drops the branch's settings.
type lockConfig struct {
	Git
	t      *testing.T
	common string
}

func (g lockConfig) Run(ctx context.Context, dir string, args ...string) ([]byte, []byte, int, error) {
	if args[0] == "config" {
		if err := os.WriteFile(filepath.Join(g.common, "config.lock"), nil, 0o644); err != nil {
			g.t.Fatal(err)
		}
		defer func() { _ = os.Remove(filepath.Join(g.common, "config.lock")) }()
	}
	return g.Git.Run(ctx, dir, args...)
}

// Final check, U3: the branch's settings that could not be dropped (the
// config file locked, or Ctrl-C before that step) are reported with the one
// git line that drops them; a branch with none has nothing to report.
func TestRemoveSaysWhenTheBranchsSettingsRemain(t *testing.T) {
	l := mergedLab(t, "locked", "plain")
	run(t, l.repo, "config", "--remove-section", "branch.plain")
	if done, err := l.removal("plain", true).run(); err != nil || len(done) != 2 {
		t.Fatalf("got %q, %v; a branch with no settings has nothing to report", done, err)
	}
	run(t, l.repo, "config", "branch.locked.description", "notes")
	common := filepath.Join(l.repo, ".git")
	c := l.removal("locked", true)
	c.m.Git = lockConfig{Git: c.m.Git, t: t, common: common}
	done, err := c.run()
	if err != nil || c.branchThere() || len(done) != 3 {
		t.Fatalf("got %q, %v; want the branch deleted and its settings reported", done, err)
	}
	want := "'git' '--git-dir' '" + common + "' 'config' '--remove-section' 'branch.locked'"
	if !strings.HasPrefix(done[2], "kept the settings of branch locked, if it has any (") || !strings.HasSuffix(done[2], "drop them with: "+want) {
		t.Fatalf("got %q, want the settings kept and %s", done[2], want)
	}
	if run(t, l.repo, "config", "--get", "branch.locked.description") != "notes" {
		t.Fatal("settings gone although the config file was locked")
	}
	// the line drops them
	if out, err := exec.Command("sh", "-c", want).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v %s", want, err, out)
	}
	if out, err := exec.Command("git", "-C", l.repo, "config", "--get", "branch.locked.description").Output(); err == nil {
		t.Fatalf("settings left: %q", out)
	}
}
