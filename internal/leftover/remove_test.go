package leftover

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/adapters/gitsrc"
	"github.com/IZZY-Agency/sitboard/internal/model"
)

type fakeProcs struct {
	procs []model.Proc
	err   error
}

func (f fakeProcs) Procs(context.Context) ([]model.Proc, error) { return f.procs, f.err }

// rm is the removal of the lab's branch name (and its worktree, when it has
// one), at its merged pull request's head, on a machine with no other
// process and only the root mounted.
type rmCase struct {
	l      *lab
	m      Machine
	rm     Removal
	branch string
}

func (l *lab) removal(branch string, withWorktree bool) *rmCase {
	l.t.Helper()
	at := ""
	for _, pr := range l.prs {
		if pr.HeadBranch == branch {
			at = pr.HeadOID
		}
	}
	rm := Removal{Repo: l.repo, Branch: branch, At: at}
	if withWorktree {
		rm.Worktree = l.wt(branch)
	}
	return &rmCase{l: l, branch: branch, rm: rm, m: Machine{
		Git:    gitsrc.NewWriter(gitsrc.Options{}),
		Procs:  fakeProcs{},
		Mounts: func() ([]string, error) { return []string{"/"}, nil },
		Cwd:    l.dir,
	}}
}

func (c *rmCase) run() ([]string, error) {
	return Remove(context.Background(), c.m, c.rm)
}

func (c *rmCase) branchThere() bool {
	return run(c.l.t, c.l.repo, "branch", "--list", c.branch) != ""
}

// refused runs the removal and wants a refusal whose reason holds why, with
// the worktree and the branch kept.
func (c *rmCase) refused(why string) {
	c.l.t.Helper()
	done, err := c.run()
	var r *Refusal
	if !errors.As(err, &r) || !strings.Contains(r.Why, why) || len(done) != 0 {
		c.l.t.Fatalf("got %q, %v; want a refusal naming %q", done, err, why)
	}
	c.l.t.Logf("refused: %s", r.Why)
	if !c.branchThere() {
		c.l.t.Fatalf("branch %s deleted on a refusal", c.branch)
	}
	if c.rm.Worktree != "" {
		if _, err := os.Stat(c.rm.Worktree); err != nil {
			c.l.t.Fatalf("worktree gone on a refusal: %v", err)
		}
	}
}

func mergedLab(t *testing.T, names ...string) *lab {
	l := newLab(t)
	for _, n := range names {
		l.branch(n)
		l.pr(n, "squash")
	}
	return l
}

// The safe class: a clean worktree with no ignored entry, on the branch at
// the merged head, nothing else holding either. Both go, the git way.
func TestRemoveTheSafeClass(t *testing.T) {
	l := mergedLab(t, "done", "alone")
	run(t, l.repo, "worktree", "remove", l.wt("alone"))
	c := l.removal("done", true)
	c.rm.DryRun = true
	done, err := c.run()
	if err != nil || len(done) != 2 || !strings.HasPrefix(done[0], "would remove worktree ") || !strings.HasPrefix(done[1], "would delete branch done") {
		t.Fatalf("dry run: %q, %v", done, err)
	}
	if _, err := os.Stat(c.rm.Worktree); err != nil || !c.branchThere() {
		t.Fatalf("the dry run changed something: %v", err)
	}
	c.rm.DryRun = false
	done, err = c.run()
	if err != nil || len(done) != 2 {
		t.Fatalf("got %q, %v", done, err)
	}
	if _, err := os.Stat(c.rm.Worktree); !os.IsNotExist(err) || c.branchThere() {
		t.Fatalf("still there: %v, branch %v", err, c.branchThere())
	}
	if out := run(t, l.repo, "worktree", "list", "--porcelain"); strings.Contains(out, "wt-done") {
		t.Fatalf("still registered: %s", out)
	}
	// A branch alone.
	a := l.removal("alone", false)
	if done, err := a.run(); err != nil || len(done) != 1 || a.branchThere() {
		t.Fatalf("branch alone: %q, %v", done, err)
	}
}

// Stopped between the two steps (the worktree gone, the branch kept): the
// same line, run again, deletes the branch. Run once more, it has nothing
// left to do.
func TestRemoveFinishesAnInterruptedRun(t *testing.T) {
	l := mergedLab(t, "half")
	c := l.removal("half", true)
	run(t, l.repo, "worktree", "remove", c.rm.Worktree)
	done, err := c.run()
	if err != nil || c.branchThere() || len(done) != 2 || !strings.Contains(done[0], "already gone") {
		t.Fatalf("got %q, %v", done, err)
	}
	done, err = c.run()
	if err != nil || len(done) != 1 || !strings.Contains(done[0], "nothing left") {
		t.Fatalf("again: %q, %v", done, err)
	}
}

// Everything outside the safe class is refused, naming why; nothing changes.
func TestRemoveRefusesOutsideTheSafeClass(t *testing.T) {
	l := mergedLab(t, "ign", "dirty", "locked", "moved", "busy", "inside", "mounted", "sub", "mods", "twice", "case", "nested")
	other := run(t, l.repo, "rev-parse", "origin/main")

	common := filepath.Join(l.repo, ".git")
	l.write(common, "info/exclude", "*.log\n")
	l.write(l.wt("ign"), "debug.log", "x\n")
	l.removal("ign", true).refused("holds 1 git-ignored entry")

	l.write(l.wt("dirty"), "new.txt", "x\n")
	l.removal("dirty", true).refused("changes or untracked files")

	run(t, l.repo, "worktree", "lock", l.wt("locked"))
	l.removal("locked", true).refused("is locked")

	c := l.removal("moved", true)
	c.rm.At = other
	c.refused("is not at " + other)

	c = l.removal("busy", true)
	c.m.Procs = fakeProcs{procs: []model.Proc{{PID: 4242, Cwd: filepath.Join(l.wt("busy"), "sub")}}}
	c.refused("process 4242 works in it")
	c.m.Procs = fakeProcs{err: errors.New("lsof failed")}
	c.refused("cannot tell which processes")

	c = l.removal("inside", true)
	c.m.Cwd = l.wt("inside")
	c.refused("you are inside")

	c = l.removal("mounted", true)
	c.m.Mounts = func() ([]string, error) { return []string{"/", filepath.Join(l.wt("mounted"), "disk")}, nil }
	c.refused("mounted at")
	c.m.Mounts = func() ([]string, error) { return nil, errors.New("no table") }
	c.refused("mount table")

	// A submodule entry, committed on the branch after the merge would move
	// the tip: the head itself carries it.
	run(t, l.wt("sub"), "update-index", "--add", "--cacheinfo", "160000,"+other+",lib")
	run(t, l.wt("sub"), "commit", "-q", "-m", "submodule")
	c = l.removal("sub", true)
	c.rm.At = run(t, l.repo, "rev-parse", "sub")
	c.refused("has submodules")

	// A .gitmodules file alone, with no gitlink in the index: git's
	// worktree remove refuses submodules by that file too.
	l.write(l.wt("mods"), ".gitmodules", "[submodule \"lib\"]\n\tpath = lib\n\turl = ../lib\n")
	run(t, l.wt("mods"), "add", ".gitmodules")
	run(t, l.wt("mods"), "commit", "-q", "-m", "gitmodules")
	c = l.removal("mods", true)
	c.rm.At = run(t, l.repo, "rev-parse", "mods")
	c.refused("has submodules")

	// A branch alone that a worktree has checked out.
	l.removal("twice", false).refused("checked out in")

	// A namesake differing only in case (packed refs keep both apart, on
	// any volume).
	run(t, l.repo, "pack-refs", "--all")
	packed := filepath.Join(common, "packed-refs")
	b, err := os.ReadFile(packed)
	if err != nil {
		t.Fatal(err)
	}
	// git reads packed-refs as sorted: the new line goes in its place.
	head, refs, _ := strings.Cut(string(b), "\n")
	lines := append(strings.Split(strings.TrimSpace(refs), "\n"), other+" refs/heads/CASE")
	slices.SortFunc(lines, func(x, y string) int { return strings.Compare(x[41:], y[41:]) })
	if err := os.WriteFile(packed, []byte(head+"\n"+strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.removal("case", true).refused("only in case")

	// Not the main checkout; a folder that is not the worktree git
	// registered; a worktree inside it.
	c = l.removal("nested", true)
	c.rm.Repo = l.wt("dirty")
	c.refused("not the main checkout")
	c = l.removal("nested", true)
	c.rm.Worktree = l.wt("ign")
	c.refused("checked out in")
	run(t, l.repo, "worktree", "add", "-q", "--detach", filepath.Join(l.wt("nested"), "deeper"), "origin/main")
	l.removal("nested", true).refused("lies inside")
}

// A command line that names no branch at a full commit, or folders that are
// not clean absolute paths, is refused before git is asked anything.
func TestRemoveRefusesABadLine(t *testing.T) {
	for _, rm := range []Removal{
		{Repo: "rel/repo", Branch: "x", At: tip},
		{Repo: "/r", Worktree: "/r/../w", Branch: "x", At: tip},
		{Repo: "/r", Branch: "-x", At: tip},
		{Repo: "/r", Branch: "x", At: "HEAD"},
	} {
		var r *Refusal
		if _, err := Remove(context.Background(), Machine{}, rm); !errors.As(err, &r) {
			t.Errorf("%+v: %v", rm, err)
		}
	}
}
