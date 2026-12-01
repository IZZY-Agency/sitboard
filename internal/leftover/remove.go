package leftover

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// workTimeout bounds the steps that change something, together.
const workTimeout = 15 * time.Minute

// Git is what Remove needs from git: gitsrc.Writer. Its reads are the scan's
// own (the same environment and checks), so the removal requires everything
// the scan required, checked the same way.
type Git interface {
	source.RepoInventory
	// Run runs one git command in dir; code is its exit status, err is set
	// only when git did not run or did not finish, or is source.ErrUndrained
	// when git exited 0 but what it printed could not all be read.
	Run(ctx context.Context, dir string, args ...string) (out, stderr []byte, code int, err error)
	// LastStatus is one git process that reads the worktree at dir: its
	// branch (Head), the commit checked out (Tip), and whether anything is
	// changed or untracked (Clean) or ignored (Ignored).
	LastStatus(ctx context.Context, dir string) (model.TreeStatus, error)
}

// Machine is what Remove looks at besides git.
type Machine struct {
	Git    Git
	Procs  source.FolderUse         // this user's processes and their folders
	Mounts func() ([]string, error) // every mount point, absolute
	Cwd    string                   // the folder the command runs in
}

// Removal is what `sitboard leftovers remove` was told, all of it on its
// command line.
type Removal struct {
	Repo     string // the repository's main checkout, absolute
	Worktree string // absolute; "" for a branch alone
	Branch   string
	At       string // the merged pull request's head, as the list recorded it
	DryRun   bool
}

// Refusal is why Remove stopped. What it names was kept, unless the lines
// Remove returned with it say otherwise or it says the worktree may be
// partly removed (git stopped while deleting it).
type Refusal struct{ Why string }

func (r *Refusal) Error() string { return r.Why }

func refuse(format string, a ...any) error { return &Refusal{Why: fmt.Sprintf(format, a...)} }

// Remove deletes a leftover of the safe class, and nothing else: a
// worktree (when named) that is the branch's one checkout, not the main one,
// not locked, on the main checkout's disk, with no submodule, clean and
// holding no git-ignored entry, no ref of its own, no worktree or other
// repository inside it, no mount beneath it and no process working in it
// (by path or as the same folder); and the branch, which must point at At
// (the merged pull request's head the list recorded), not be symbolic,
// have no namesake that differs only in case (a branch or a checkout's), be
// checked out nowhere else, be held by no rebase, bisect or other operation
// and be named by no stash. The repository's branch and checkout names are
// plain ASCII and git runs no reference-transaction hook there. Everything
// git itself would delete, but for its records of earlier states (the
// reflogs), is then in a commit the forge holds as that head.
//
// It checks all of it at run time, then runs `git worktree remove` (no
// --force: git checks for changes again) and `git update-ref -d` at the
// head, git's own steps; nothing remote, nothing else. Stopped between the
// two (the worktree gone, the branch kept), the same line run again
// finishes: a worktree that is neither registered nor on disk is taken as
// removed. ctx is the user's: the reads run on it; once it ends (Ctrl-C),
// the git step under way finishes (it runs in a process group of its own)
// and no other starts.
func Remove(ctx context.Context, m Machine, rm Removal) (done []string, err error) {
	if err := rm.valid(); err != nil {
		return nil, err
	}
	c := &checker{ctx: ctx, m: m, rm: rm}
	wt, branch, err := c.check()
	if err != nil {
		return nil, err
	}
	if rm.Worktree != "" && wt == "" {
		done = append(done, "worktree "+rm.Worktree+" is already gone")
	}
	if !branch {
		return append(done[:0], "nothing left to remove: branch "+rm.Branch+" is already gone"), nil
	}
	if rm.DryRun {
		if wt != "" {
			done = append(done, "would remove worktree "+wt)
		}
		return append(done, "would delete branch "+rm.Branch+" (at "+rm.At+")"), nil
	}
	// Reads run on the user's context; a step that changes something runs
	// on its own, so once started it finishes, and none starts after ctx
	// ended. Both are bounded by workTimeout.
	reads, cancelReads := context.WithTimeout(ctx, workTimeout)
	defer cancelReads()
	work, cancel := context.WithTimeout(context.WithoutCancel(ctx), workTimeout)
	defer cancel()
	c.ctx = reads
	keptBranch := func() error {
		return refuse("stopped: kept branch %s; run the same line again to delete it", rm.Branch)
	}
	if wt != "" {
		// The last reads before git's own: the worktree is still the one
		// checked, with no ref of its own; then, as the last git process,
		// one status says it is on the branch at the head, with nothing
		// changed, untracked or ignored. The instant between that read and
		// git's removal stays.
		err := c.status()
		if err == nil && ctx.Err() == nil {
			err = c.lastLook()
		}
		if err != nil || ctx.Err() != nil {
			if ctx.Err() != nil {
				err = refuse("stopped before anything was removed")
			}
			return nil, err
		}
		if _, stderr, code, err := m.Git.Run(work, rm.Repo, "worktree", "remove", wt); failed(code, err) {
			return done, c.afterFailure(ctx, firstLine(stderr, err))
		}
		done = append(done, "removed worktree "+wt)
		// The worktree is gone: the branch alone is checked again, and it
		// must be checked out nowhere, the named folder included.
		var again string
		if again, branch, err = c.check(); err != nil || !branch || again != "" {
			switch {
			case ctx.Err() != nil:
				return done, keptBranch()
			case err == nil && !branch:
				err = refuse("branch %s went meanwhile", rm.Branch)
			case err == nil:
				err = refuse("it is checked out again in %s", again)
			}
			return done, refuse("kept branch %s: %v", rm.Branch, err)
		}
	}
	if ctx.Err() != nil {
		if len(done) == 0 {
			return nil, refuse("stopped before anything was removed")
		}
		return done, keptBranch()
	}
	// git's own compare-and-delete: it deletes the branch only while it
	// still points at the head, checked under git's lock on the ref.
	if _, stderr, code, err := m.Git.Run(work, rm.Repo, "update-ref", "-d", "refs/heads/"+rm.Branch, rm.At); failed(code, err) {
		return done, refuse("git kept branch %s: %s", rm.Branch, firstLine(stderr, err))
	}
	done = append(done, "deleted branch "+rm.Branch+" (was "+rm.At+")")
	// Its settings, as git branch -D would drop them: none is no error; a
	// write that failed or did not start is said, with the line that does it.
	why := "stopped"
	if ctx.Err() == nil {
		_, stderr, code, err := m.Git.Run(work, rm.Repo, "config", "--remove-section", "branch."+rm.Branch)
		if !failed(code, err) || noSection(code, stderr, err) {
			return done, nil
		}
		why = firstLine(stderr, err)
	}
	line := words("git", "--git-dir") + " " + quote(c.common) + " " + words("config", "--remove-section", "branch."+rm.Branch)
	return append(done, fmt.Sprintf("kept the settings of branch %s, if it has any (%s); drop them with: %s", rm.Branch, why, line)), nil
}

// noSection: git config --remove-section failed only because there is no
// such section (exit 128 and git's own words for it, LC_ALL=C).
func noSection(code int, stderr []byte, err error) bool {
	return err == nil && code == 128 && strings.HasPrefix(strings.TrimSpace(string(stderr)), "fatal: no such section")
}

// failed says a git step that changes something did not succeed. A step
// git ran to exit 0 succeeded even when what it printed could not all be
// read (a helper kept its output open): its output is not used.
func failed(code int, err error) bool {
	return code != 0 || (err != nil && !errors.Is(err, source.ErrUndrained))
}

func (rm Removal) valid() error {
	paths := []string{rm.Repo}
	if rm.Worktree != "" {
		paths = append(paths, rm.Worktree)
	}
	for _, p := range paths {
		if !filepath.IsAbs(p) || p != filepath.Clean(p) || !safe(p) {
			return refuse("%q is not a clean absolute path", p)
		}
	}
	if !refName(rm.Branch) || !plain(rm.Branch) {
		return refuse("%q is not a branch name sitboard removes", rm.Branch)
	}
	if !oidOK(rm.At) {
		return refuse("%q is not a full commit id", rm.At)
	}
	return nil
}

type checker struct {
	ctx context.Context
	m   Machine
	rm  Removal
	// What check found: the worktree as git registered it, the repository's
	// common directory and the branch.
	w      model.Worktree
	common string
	br     model.Branch
	// ignoreCase: the repository's core.ignoreCase (RepoInventory).
	ignoreCase bool
}

// check asks everything Remove requires. wt is the worktree to remove, ""
// when none was named or it is already gone; branch is false when the
// branch is already gone.
func (c *checker) check() (wt string, branch bool, err error) {
	rm := c.rm
	inv, err := c.m.Git.Inventory(c.ctx, rm.Repo)
	if err != nil {
		return "", false, refuse("%s is not the main checkout of a repository git can account for: %v", rm.Repo, err)
	}
	isMain := false
	for _, w := range inv.Worktrees {
		isMain = isMain || (w.Main && w.Path == rm.Repo)
	}
	if !isMain {
		return "", false, refuse("%s is not the main checkout of its repository", rm.Repo)
	}
	c.common = inv.CommonDir
	if oddNames(inv) {
		return "", false, refuse("a branch or checkout of %s has a name that is not plain ASCII, which the file system may take for %s", rm.Repo, rm.Branch)
	}
	if inv.RefHook {
		return "", false, refuse("%s has a reference-transaction hook, which git runs when a branch is deleted, or that cannot be told", rm.Repo)
	}
	var br model.Branch
	for _, b := range inv.Branches {
		switch {
		case b.Name == rm.Branch:
			br, branch = b, true
		case fold(b.Name) == fold(rm.Branch):
			return "", false, refuse("branch %s has a namesake that differs only in case, %s", rm.Branch, b.Name)
		}
	}
	var mine *model.Worktree
	for i, w := range inv.Worktrees {
		name, on := w.Branch.Get()
		for _, b := range w.Busy {
			if fold(b) == fold(rm.Branch) {
				return "", false, refuse("branch %s is held by a rebase, bisect or other operation in %s", rm.Branch, w.Path)
			}
		}
		if on && fold(name) == fold(rm.Branch) && name != rm.Branch {
			return "", false, refuse("%s is checked out as %s, which differs from branch %s only in case", w.Path, name, rm.Branch)
		}
		if rm.Worktree != "" && w.Path == rm.Worktree && !w.Main {
			mine = &inv.Worktrees[i]
			continue
		}
		if on && name == rm.Branch {
			return "", false, refuse("branch %s is checked out in %s", rm.Branch, w.Path)
		}
		if rm.Worktree != "" && (w.Path == rm.Worktree || inside([]string{w.Path}, rm.Worktree)) {
			return "", false, refuse("worktree %s lies inside %s", w.Path, rm.Worktree)
		}
	}
	if err := stashFree(inv.Stashes, rm.Branch); err != nil {
		return "", false, err
	}
	if branch {
		switch {
		case br.Tip != rm.At:
			return "", false, refuse("branch %s is not at %s, the merged head, any more", rm.Branch, rm.At)
		case br.Symbolic:
			return "", false, refuse("branch %s is a symbolic ref, or one points at it", rm.Branch)
		}
	}
	if rm.Worktree == "" {
		return "", branch, nil
	}
	if mine == nil {
		if _, err := os.Lstat(rm.Worktree); !errors.Is(err, os.ErrNotExist) {
			return "", false, refuse("%s is not a worktree of %s", rm.Worktree, rm.Repo)
		}
		return "", branch, nil // gone: a run stopped after removing it
	}
	if !branch {
		return "", false, refuse("branch %s is gone but its worktree %s is not", rm.Branch, rm.Worktree)
	}
	c.w, c.br, c.ignoreCase = *mine, br, inv.IgnoreCase
	if err := c.worktree(); err != nil {
		return "", false, err
	}
	return rm.Worktree, true, nil
}

// worktree checks the worktree itself, as it is on disk.
func (c *checker) worktree() error {
	w := c.w
	wt := w.Path
	switch {
	case w.Locked:
		return refuse("%s is locked", wt)
	case w.Prunable || w.Bare || w.Operation:
		return refuse("%s is not there as git registered it, or an operation is under way in it", wt)
	}
	if !sameVolume(c.rm.Repo, wt) {
		return refuse("%s is on another disk than %s, or that cannot be told", wt, c.rm.Repo)
	}
	if caseBlind(c.ignoreCase, wt) {
		return refuse("%s ignores case (core.ignoreCase) on a file system that tells cases apart, or that cannot be told", c.rm.Repo)
	}
	if n, err := c.submodules(wt); err != nil || n > 0 {
		if err != nil {
			return refuse("cannot tell whether %s has submodules: %v", wt, err)
		}
		return refuse("%s has submodules", wt)
	}
	if err := c.status(); err != nil {
		return err
	}
	points, err := c.m.Mounts()
	if err != nil {
		return refuse("cannot read the mount table: %v", err)
	}
	for _, p := range points {
		if inside([]string{p}, wt) {
			return refuse("a disk is mounted at %s, inside %s", p, wt)
		}
	}
	folders, err := noRepository(wt)
	if err != nil {
		return err
	}
	switch {
	case c.m.Cwd == "":
		return refuse("cannot tell which folder this command runs in")
	case within(c.m.Cwd, wt, folders):
		return refuse("you are inside %s: leave it first", wt)
	}
	procs, err := c.m.Procs.Procs(c.ctx)
	if err != nil {
		return refuse("cannot tell which processes work in %s: %v", wt, err)
	}
	for _, p := range procs {
		if within(p.Cwd, wt, folders) {
			return refuse("%s is in use: process %d works in it", wt, p.PID)
		}
	}
	return nil
}

// within: dir is the worktree or a folder in it, by its path or because dir
// or a folder above it is one of the worktree's folders on disk (folders:
// the worktree's own and every folder in it) under another path (a bind
// mount's alias on Linux, of the worktree or of a folder in it; a symbolic
// link).
func within(dir, wt string, folders []os.FileInfo) bool {
	if inside([]string{dir}, wt) {
		return true
	}
	for d := filepath.Clean(dir); filepath.IsAbs(d); d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil && slices.ContainsFunc(folders, func(f os.FileInfo) bool { return os.SameFile(fi, f) }) {
			return true
		}
		if d == filepath.Dir(d) {
			break
		}
	}
	return false
}

// stashFree: no stash may hold the branch's work, as far as git's own
// subject for it says ("On <branch>: …", "WIP on <branch>: …"): one made on
// the branch, or on a branch it cannot read, refuses; so do more stashes
// than the scan looks at.
func stashFree(stashes []model.Stash, branch string) error {
	if len(stashes) > maxStashes {
		return refuse("the repository has more than %d stashes", maxStashes)
	}
	for _, s := range stashes {
		rest, ok := strings.CutPrefix(s.Subject, "WIP on ")
		if !ok {
			rest, ok = strings.CutPrefix(s.Subject, "On ")
		}
		name, _, colon := strings.Cut(rest, ":")
		switch {
		case !ok || !colon || !refName(name):
			return refuse("a stash names no branch sitboard can read (%q): it may hold work of %s", s.Subject, branch)
		case fold(name) == fold(branch):
			return refuse("a stash was made on branch %s", name)
		}
	}
	return nil
}

// afterFailure says what a `git worktree remove` that failed or ran out of
// time left. It never says git kept the worktree: no exit status shows that
// git deleted nothing (git dies, exit 128, on what it checks before
// deleting, but also when memory runs out while it deletes; a failed
// deletion exits 255). The worktree reads as whole (still registered,
// clean, on the branch at the head), and git may still have removed empty
// folders, which no status shows; or git may have deleted part of it.
func (c *checker) afterFailure(ctx context.Context, why string) error {
	look, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	c.ctx = look
	wt := c.w.Path
	if err := c.status(); err != nil {
		return refuse("git stopped removing worktree %s (%s): it may be partly removed; see `git worktree list` and what is left in the folder (%v)", wt, why, err)
	}
	return refuse("git stopped removing worktree %s (%s): the tracked checkout still verifies, but git may have removed empty folders", wt, why)
}

// noRepository walks the worktree, following no symbolic link: a .git
// entry other than the worktree's own gitfile is another repository, whose
// history is not the merged head's; a folder that cannot be read could hide
// one. folders are the worktree's own and every folder in it, as on disk.
func noRepository(wt string) (folders []os.FileInfo, err error) {
	own := filepath.Join(wt, ".git")
	err = filepath.WalkDir(wt, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return refuse("cannot read all of %s: %v", wt, err)
		case d.Name() == ".git" && p != own:
			return refuse("another repository is inside %s, at %s", wt, p)
		case d.IsDir() && p == own:
			return refuse("%s holds a .git folder, not a worktree's gitfile", wt)
		case d.IsDir():
			fi, err := d.Info()
			if err != nil {
				return refuse("cannot read all of %s: %v", wt, err)
			}
			folders = append(folders, fi)
		}
		return nil
	})
	return folders, err
}

// status reads the worktree's state: still the worktree check found, on
// the branch at the head, clean, with no git-ignored entry and no ref of
// its own.
func (c *checker) status() error {
	wt := c.w.Path
	st, err := c.m.Git.TreeStatus(c.ctx, wt)
	switch {
	case err != nil:
		return refuse("cannot tell whether %s is clean: %v", wt, err)
	case !sameWorktree(st, c.w, c.common, c.br):
		return refuse("%s is no longer that worktree, on branch %s at %s", wt, c.br.Name, c.rm.At)
	case !st.Clean:
		return refuse("%s has changes or untracked files", wt)
	case st.Ignored > 0:
		return refuse("%s holds %s: remove it yourself", wt, ignoredEntries(st.Ignored))
	}
	// Its own refs (a checkpoint, a bisect, a rebase's rewritten commits)
	// go with it and can name commits the merged head does not hold.
	out, stderr, code, err := c.m.Git.Run(c.ctx, wt, "for-each-ref", "--format=%(refname)", "refs/worktree/", "refs/bisect/", "refs/rewritten/")
	switch {
	case err != nil || code != 0:
		return refuse("cannot list the refs of %s: %s", wt, firstLine(stderr, err))
	case len(bytes.TrimSpace(out)) > 0:
		ref, _, _ := strings.Cut(string(out), "\n")
		return refuse("%s has a ref of its own, %s", wt, ref)
	}
	return nil
}

// lastLook is the last read before git removes the worktree, one git
// process: the worktree is on the branch at the head, with nothing changed,
// untracked or ignored. No other probe comes between it and the removal.
func (c *checker) lastLook() error {
	wt := c.w.Path
	st, err := c.m.Git.LastStatus(c.ctx, wt)
	switch {
	case err != nil:
		return refuse("cannot tell whether %s is clean: %v", wt, err)
	case st.Head != "refs/heads/"+c.br.Name || st.Tip != c.rm.At:
		return refuse("%s is no longer that worktree, on branch %s at %s", wt, c.br.Name, c.rm.At)
	case !st.Clean:
		return refuse("%s has changes or untracked files", wt)
	case st.Ignored > 0:
		return refuse("%s holds %s: remove it yourself", wt, ignoredEntries(st.Ignored))
	}
	return nil
}

// submodules counts the gitlinks (submodule entries) in the worktree's
// index, and a .gitmodules file as one more.
func (c *checker) submodules(wt string) (int, error) {
	n := 0
	if _, err := os.Lstat(filepath.Join(wt, ".gitmodules")); !errors.Is(err, os.ErrNotExist) {
		n++
	}
	out, stderr, code, err := c.m.Git.Run(c.ctx, wt, "ls-files", "--stage", "-z")
	if err != nil || code != 0 {
		return 0, errors.New(firstLine(stderr, err))
	}
	for e := range bytes.SplitSeq(out, []byte{0}) {
		if bytes.HasPrefix(e, []byte("160000 ")) {
			n++
		}
	}
	return n, nil
}

func ignoredEntries(n int) string {
	if n == 1 {
		return "1 git-ignored entry"
	}
	return strconv.Itoa(n) + " git-ignored entries"
}

// firstLine is git's first line on stderr, or what kept it from running.
func firstLine(stderr []byte, err error) string {
	if err != nil {
		return err.Error()
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(stderr)), "\n")
	if line == "" {
		return "git failed"
	}
	return line
}
