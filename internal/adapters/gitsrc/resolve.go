// Package gitsrc answers git questions about folders. It never changes a repo.
//
// Every call runs git with an argument list and a 5 s timeout. Folder paths
// and branch names come from session records and repos and are untrusted: they
// are passed as single arguments, never through a shell.
package gitsrc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/adapters/gitlab"
	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/gitenv"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// Options configure the resolver.
type Options struct {
	Bin string // git binary; "" means look it up on PATH
}

const callTimeout = 5 * time.Second

type resolver struct {
	bin     string
	timeout time.Duration
	run     runner.Func // nil: real processes
}

// NewInventory returns the git resolver as a source.RepoInventory.
func NewInventory(opts Options) source.RepoInventory { return New(opts).(*resolver) }

// New returns the git resolver.
func New(opts Options) source.RepoResolver {
	bin := opts.Bin
	if bin == "" {
		bin = "git"
	}
	return &resolver{bin: bin, timeout: callTimeout}
}

// git runs one read-only git command in dir. Optional locks are off so a
// read never writes to the repo, fsmonitor is off so a repo's own config
// cannot make git start a program, and lazy fetching is off so a partial
// clone never fetches a missing object (git 2.44 and later; Inventory also
// refuses partial clones). TreeStatus refuses worktrees whose files a
// filter applies to, which status would run.
func (r *resolver) git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return r.gitWith(ctx, false, dir, args...)
}

// gitQuiet is git for an answer that is incomplete when git warns: a
// warning on stderr is an error.
func (r *resolver) gitQuiet(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return r.gitWith(ctx, true, dir, args...)
}

func (r *resolver) gitWith(ctx context.Context, quiet bool, dir string, args ...string) ([]byte, error) {
	if !validDir(dir) {
		return nil, errBadFolder
	}
	run := r.run
	if run == nil {
		run = runner.ExecWithout(r.timeout, quiet, parentGitVar, gitVars...)
	}
	// log.showSignature off: no listing (the stash list among them) runs a
	// signature verifier, which could be set up to look keys up online.
	full := append([]string{"-c", "core.fsmonitor=false", "-c", "log.showSignature=false", "-C", dir}, args...)
	return run(ctx, r.bin, full...)
}

// gitVars are set for every git call the Leftovers scan and the board make.
var gitVars = []string{"GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "LC_ALL=C"}

// parentGitVar: the variables a parent git sets for the hooks and aliases it
// runs, and the ones that pick another config file (gitenv): sitboard's git
// reads the folder it is given, with the user's own config, as the user's own
// git in that folder would.
func parentGitVar(name string) bool { return gitenv.Redirects(name) }

func (r *resolver) Probe(ctx context.Context) source.Status {
	st := source.Status{Kind: source.KindGit}
	if runner.Found(r.bin) == "" {
		st.State = source.StateMissing
		st.Detail = "git not found"
		return st
	}
	run := r.run
	if run == nil {
		run = runner.Exec(r.timeout, "LC_ALL=C")
	}
	out, err := run(ctx, r.bin, "--version")
	if err != nil {
		st.State = source.StateFailing
		st.Detail = "git does not answer"
		return st
	}
	st.State = source.StateOK
	// "git version 2.47.1" or "git version 2.39.5 (Apple Git-154)"
	if f := strings.Fields(string(out)); len(f) >= 3 && f[0] == "git" && f[1] == "version" {
		st.Version = f[2]
		st.Tested = true // git's porcelain output used here is stable across versions
	}
	return st
}

// notARepo: git answered that the folder is in no repository, the message
// it gives when its search for a .git found none (LC_ALL=C). Any other
// failure (a broken .git pointer, a repo it refuses to read, no answer) is
// no such answer.
func notARepo(err error) bool {
	var ee *runner.ExitError
	return errors.As(err, &ee) && ee.Code == 128 && bytes.HasPrefix(ee.Stderr, []byte("fatal: not a git repository (or any "))
}

// exitCode returns the exit code of a git that ran and failed, or -1.
func exitCode(err error) int {
	var ee *runner.ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	return -1
}

var errBadFolder = errors.New("gitsrc: not an absolute folder path")

// validDir accepts only a clean absolute path, so a folder taken from a
// record can never be read by git as an option.
func validDir(dir string) bool {
	return filepath.IsAbs(dir) && !strings.ContainsAny(dir, "\x00\n\r")
}

func (r *resolver) Resolve(ctx context.Context, folder string) (model.Repo, error) {
	if !validDir(folder) {
		return model.Repo{}, errBadFolder
	}
	fi, err := os.Stat(folder)
	if err != nil {
		return model.Repo{}, err
	}
	if !fi.IsDir() {
		return model.Repo{}, fmt.Errorf("not a folder")
	}
	return r.resolve(ctx, folder)
}

// ResolveTouch is Resolve for a folder only an issue command named: it makes
// no filesystem call of its own (an os.Stat cannot be cancelled, and on a
// stalled mount would hold one of the shared resolver slots past the
// deadline). The bounded git call finds out: a folder that is missing or not
// a folder is an error, one outside git is its own root, as in Resolve.
func (r *resolver) ResolveTouch(ctx context.Context, folder string) (model.Repo, error) {
	if !validDir(folder) {
		return model.Repo{}, errBadFolder
	}
	return r.resolve(ctx, folder)
}

func (r *resolver) resolve(ctx context.Context, folder string) (model.Repo, error) {
	outside := model.Repo{Root: folder, MainRoot: folder}

	out, err := r.git(ctx, folder, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		if notARepo(err) {
			return outside, nil
		}
		return model.Repo{}, err // any other failure: git cannot tell
	}
	lines := splitLines(out)
	if len(lines) != 3 || !filepath.IsAbs(lines[0]) || !filepath.IsAbs(lines[1]) || !filepath.IsAbs(lines[2]) {
		return model.Repo{}, errors.New("gitsrc: an unexpected rev-parse answer")
	}
	repo := model.Repo{Root: lines[0], MainRoot: lines[0], Linked: filepath.Clean(lines[1]) != filepath.Clean(lines[2])}
	if common := lines[2]; filepath.Base(common) == ".git" {
		repo.MainRoot = filepath.Dir(common)
	}

	out, err = r.git(ctx, repo.Root, "symbolic-ref", "--quiet", "HEAD")
	switch {
	case err == nil:
		if b, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "refs/heads/"); ok && b != "" {
			repo.Branch = model.Of(b)
		}
	case exitCode(err) == 1: // detached HEAD: branch unknown
	default:
		return model.Repo{}, err
	}

	// No origin is an answer (git says there is none); an origin git cannot
	// read is not: the folder's repo is not known.
	repo.Remote, repo.RemoteBare, repo.RemotePlain, repo.OriginUnclear, err = r.origin(ctx, repo.Root)
	if err != nil {
		return model.Repo{}, err
	}
	repo.Remotes, repo.RemotesUnclear = r.secondaryRemotes(ctx, repo.Root)
	repo.GHResolved = r.ghResolved(ctx, repo.Root)
	return repo, nil
}

// refHook: git may run a reference-transaction hook in root's repository,
// from its hooks folder as git resolves it (core.hooksPath included) or set
// in the config for that event; true also when that cannot be told. It is
// asked apart from the inventory, which it never fails: a hooks path that is
// no folder (core.hooksPath=/dev/null) holds no hook files.
func (r *resolver) refHook(ctx context.Context, root string) bool {
	out, err := r.git(ctx, root, "rev-parse", "--path-format=absolute", "--git-path", "hooks")
	l := splitLines(out)
	if err != nil || len(l) != 1 || !filepath.IsAbs(l[0]) {
		return true
	}
	switch fi, err := os.Stat(l[0]); {
	case err == nil && fi.IsDir():
		fi, err := os.Stat(filepath.Join(l[0], "reference-transaction"))
		switch {
		case err == nil && !fi.IsDir() && fi.Mode()&0o111 != 0:
			return true
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return true
		}
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return true
	}
	out, err = r.git(ctx, root, "config", "--null", "--get-regexp", `^hook\..*\.event$`)
	if exitCode(err) == 1 {
		return false // no hook set in the config
	}
	return err != nil || bytes.Contains(out, []byte("reference-transaction"))
}

// ignoreCase: root's repository has core.ignoreCase true, or it cannot be
// read.
func (r *resolver) ignoreCase(ctx context.Context, root string) bool {
	out, err := r.git(ctx, root, "config", "--type=bool", "--get", "core.ignorecase")
	if exitCode(err) == 1 {
		return false // not set
	}
	return err != nil || strings.TrimSpace(string(out)) != "false"
}

// oidRe is a full commit id: SHA-1 or SHA-256.
var oidRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Inventory reads a repo's worktrees, local and origin branches and stashes.
func (r *resolver) Inventory(ctx context.Context, root string) (model.RepoInventory, error) {
	var inv model.RepoInventory
	// The main checkout's own git folder is the shared one; a linked
	// worktree's is under it.
	out, err := r.git(ctx, root, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		// Whatever failed (git's "not a work tree" too: the folder may be
		// a known repository's, unreadable for now), its checkouts are not
		// known: the core holds what they could sit in (#160 review 3: 17).
		return inv, err
	}
	lines := splitLines(out)
	if len(lines) != 3 || lines[0] != root || !filepath.IsAbs(lines[2]) || filepath.Clean(lines[1]) != filepath.Clean(lines[2]) {
		return inv, errors.New("gitsrc: not the main checkout of a repo")
	}
	inv.CommonDir = filepath.Clean(lines[2])
	inv.RefHook = r.refHook(ctx, root)
	inv.IgnoreCase = r.ignoreCase(ctx, root)
	// The worktrees first (listing them reads no object): a caller keeps
	// them when the rest fails, since one may sit inside another checkout.
	out, err = r.git(ctx, root, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return inv, err
	}
	if inv.Worktrees, err = parseWorktrees(out); err != nil {
		return inv, err
	}
	// Every worktree git has registered must be one the listing gave, on
	// what the listing says: git leaves out one whose gitdir file it cannot
	// read, and that one may have any branch checked out.
	if err := accountFor(inv.CommonDir, inv.Worktrees); err != nil {
		return inv, err
	}
	// Every checkout is known now, whatever fails below. One on a path git
	// could only be given as another one (a newline in it) is listed as it
	// is, read from the -z listing: it still counts where it sits, and no
	// git call is made in it (TreeStatus refuses it), so it is never offered.
	inv.WorktreesListed = true
	// A partial clone fetches what it lacks when asked about it: not one to
	// read.
	out, err = r.git(ctx, root, "config", "--get-regexp", `^remote\..*\.promisor$|^extensions\.partialclone$`)
	switch {
	case err == nil && len(bytes.TrimSpace(out)) > 0:
		return inv, errors.New("gitsrc: a partial clone")
	case err != nil && exitCode(err) != 1: // 1: none set
		return inv, err
	}
	for i := range inv.Worktrees {
		w := &inv.Worktrees[i]
		// A merge, rebase, bisect... under way: the worktree holds it, and
		// a rebase or bisect goes back to its branch at the end (a rebase
		// with --update-refs to the branches it queued, too).
		if w.Busy, w.Operation, err = operation(w.GitDir); err != nil {
			return inv, err
		}
	}

	// A ref under refs/heads that names no commit is no branch (git itself
	// writes none); one that names a missing object fails the whole call.
	out, err = r.git(ctx, root, "for-each-ref", "--format=%(objectname) %(objecttype) %(refname) %(symref)", "refs/heads/", "refs/remotes/origin/")
	if err != nil {
		return inv, err
	}
	targets := map[string]bool{} // branches a symbolic ref under refs/heads points at
	for _, l := range splitLines(out) {
		f := strings.SplitN(l, " ", 4)
		if len(f) != 4 || !oidRe.MatchString(f[0]) {
			continue
		}
		oid, typ, ref, sym := f[0], f[1], f[2], f[3]
		if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok && b != "" {
			if t, ok := strings.CutPrefix(sym, "refs/heads/"); ok {
				targets[t] = true
			}
			if typ != "commit" {
				continue
			}
			inv.Branches = append(inv.Branches, model.Branch{Name: b, Tip: oid, Symbolic: sym != ""})
		} else if b, ok := strings.CutPrefix(ref, "refs/remotes/origin/"); ok && b != "" && b != "HEAD" {
			inv.Remote = append(inv.Remote, model.Branch{Name: b, Tip: oid})
		}
	}
	for i := range inv.Branches {
		if targets[inv.Branches[i].Name] {
			inv.Branches[i].Symbolic = true
		}
	}
	origin, bare, plain, unclear, err := r.origin(ctx, root)
	if err != nil {
		return inv, err
	}
	inv.Origin, inv.OriginBare, inv.OriginPlain, inv.OriginUnclear = origin, bare, plain, unclear
	inv.OriginRead = true

	// %P is the stash commit's parents: the first is the commit it was made on.
	out, err = r.git(ctx, root, "stash", "list", "--format=%P%x00%gs")
	if err != nil {
		return inv, err
	}
	for _, l := range splitLines(out) {
		parents, subject, ok := strings.Cut(l, "\x00")
		base, _, _ := strings.Cut(parents, " ")
		if !ok || !oidRe.MatchString(base) {
			// A stash this cannot read still counts, with no base: the
			// scan cannot tell whose it is, so it holds merged work back.
			base = ""
		}
		inv.Stashes = append(inv.Stashes, model.Stash{Base: base, Subject: subject})
	}
	return inv, nil
}

// origin returns the repository of origin's one effective fetch address
// (url.<base>.insteadOf applied, as git fetch would): a GitHub one for
// github.com; for any other host a project path can be read from
// (gitlab.ParseRemote), a GitLab one that the core keeps only when the host
// is gitlab.com or one glab is logged in to (gitsrc runs no glab); zero when
// there is no origin, more than one address, or none of these. bare: the
// GitLab address is an ssh, git or scp-like one. plain: it is a plain http
// one (gitlab.PlainRemote), or an ssh or git one on a port of its own
// (gitlab.PortedRemote), whose project may be another instance's than the
// one GitLab answers for over https: Leftovers never asks about it.
// unclear: more than one address, one of them on GitHub or GitLab (a
// repository whose name is unknown), or one address naming a project past
// GitLab's limits (gitlab.OverDeepRemote).
func (r *resolver) origin(ctx context.Context, root string) (remote model.ForgeRepo, bare, plain, unclear bool, err error) {
	out, err := r.git(ctx, root, "remote", "get-url", "--all", "origin")
	if err != nil {
		if exitCode(err) == 2 { // 2: no such remote
			return model.ForgeRepo{}, false, false, false, nil
		}
		return model.ForgeRepo{}, false, false, false, err
	}
	urls := splitLines(out)
	remote, bare, unclear = forgeOfURLs(urls)
	plain = remote.Forge == model.ForgeGitLab && (gitlab.PlainRemote(urls[0]) || gitlab.PortedRemote(urls[0]))
	return remote, bare, plain, unclear, nil
}

// forgeOfURLs is the repository one remote's fetch addresses name, as origin
// reads it: zero for none or several addresses; unclear when several and one
// is on GitHub or GitLab, or one names a GitLab project past its limits.
func forgeOfURLs(urls []string) (remote model.ForgeRepo, bare, unclear bool) {
	if len(urls) != 1 {
		// Several addresses, one of them on a forge: which repository it is
		// cannot be told, and the board says so instead of leaving it out.
		return model.ForgeRepo{}, false, slices.ContainsFunc(urls, onAForge)
	}
	if slug := slugFromURL(urls[0]); slug != "" {
		return model.GitHubRepo(slug), false, false
	}
	// github.com keeps its stricter two-part rule above.
	host, path, bare, ok := gitlab.ParseRemote(urls[0])
	switch {
	case ok && model.GitLabHostname(host) == model.GitHubHost:
		return model.ForgeRepo{}, false, false
	case ok:
		return model.GitLabRepo(host, path), bare, false
	}
	// A project named past GitLab's limits: no name, but unclear, so
	// Leftovers says the clone was not checked instead of leaving it out.
	host, deep := gitlab.OverDeepRemote(urls[0])
	return model.ForgeRepo{}, false, deep && model.GitLabHostname(host) != model.GitHubHost
}

// secondaryRemotes reads the remotes besides origin: each one's one fetch
// address as origin's is read. A remote with several addresses or one git
// cannot read, a name that could be taken for an option, more than
// model.MaxSecondaryRemotes remotes, or a remote (origin too) whose push
// address names another repository than its fetch address (a tool may use
// the push one) make the folder unclear: which repository a command run
// there is about is then not told by origin. The core compares the addresses
// with its own, mount-aware, rule. One `git remote -v` gives the names and
// both addresses.
func (r *resolver) secondaryRemotes(ctx context.Context, root string) (addrs []model.RemoteAddr, unclear bool) {
	out, err := r.git(ctx, root, "remote", "-v")
	if err != nil {
		return nil, true
	}
	type pair struct{ fetch, push []string }
	byName := map[string]*pair{}
	var names []string
	for _, line := range splitLines(out) {
		name, rest, ok := strings.Cut(line, "\t")
		if !ok {
			return nil, true
		}
		var kind string
		switch {
		case strings.HasSuffix(rest, " (fetch)"):
			kind, rest = "fetch", strings.TrimSuffix(rest, " (fetch)")
		case strings.HasSuffix(rest, " (push)"):
			kind, rest = "push", strings.TrimSuffix(rest, " (push)")
		default:
			return nil, true
		}
		p := byName[name]
		if p == nil {
			p = &pair{}
			byName[name] = p
			names = append(names, name)
		}
		if kind == "fetch" {
			p.fetch = append(p.fetch, rest)
		} else {
			p.push = append(p.push, rest)
		}
	}
	for _, name := range names { // origin too: its push address counts
		p := byName[name]
		if len(p.fetch) != 1 {
			return nil, true
		}
		for _, push := range p.push {
			if !samePlace(p.fetch[0], push) {
				return nil, true
			}
		}
	}
	var others []string
	for _, name := range names {
		if name != "origin" {
			others = append(others, name)
		}
	}
	if len(others) > model.MaxSecondaryRemotes {
		return nil, true
	}
	for _, name := range others {
		if strings.HasPrefix(name, "-") {
			return nil, true
		}
		urls, err := r.git(ctx, root, "remote", "get-url", "--all", name)
		if err != nil {
			return nil, true
		}
		list := splitLines(urls)
		if len(list) != 1 {
			return nil, true
		}
		got, bare, _ := forgeOfURLs(list)
		addrs = append(addrs, model.RemoteAddr{Repo: got, Bare: bare})
	}
	return addrs, false
}

// samePlace: a push address that is the fetch address, or names the same
// forge repository by its path (GitHub ignores case; a GitLab path is kept as
// it is). Any other push address is another repository.
func samePlace(fetch, push string) bool {
	if fetch == push {
		return true
	}
	f, _, _ := forgeOfURLs([]string{fetch})
	p, _, _ := forgeOfURLs([]string{push})
	if f.IsZero() || p.IsZero() || f.Forge != p.Forge {
		return false
	}
	if f.Forge == model.ForgeGitHub {
		return strings.EqualFold(f.Path, p.Path)
	}
	return f == p
}

// ghResolved says whether the checkout has any remote.<name>.gh-resolved
// setting, which `gh repo set-default` writes and gh reads before the
// remotes: the repository gh picks is then not told by the remotes. A git
// that cannot say counts as set.
func (r *resolver) ghResolved(ctx context.Context, root string) bool {
	out, err := r.git(ctx, root, "config", "--get-regexp", `^remote\..*\.gh-resolved$`)
	if err != nil {
		return exitCode(err) != 1 // 1: no such key
	}
	return len(splitLines(out)) > 0
}

// onAForge: u names a GitHub repository or a GitLab project, one past
// GitLab's limits too.
func onAForge(u string) bool {
	if slugFromURL(u) != "" {
		return true
	}
	if _, _, _, ok := gitlab.ParseRemote(u); ok {
		return true
	}
	_, deep := gitlab.OverDeepRemote(u)
	return deep
}

// operation reads the files git keeps in a worktree's own git folder for an
// operation under way: whether one is (a merge, cherry-pick, revert,
// sequence, rebase or bisect), and the branches it holds: the one a rebase
// or bisect started from and goes back to, and those a rebase --update-refs
// queued. A marker that is there must be a readable regular file; anything
// else is an error.
func operation(gitDir string) (branches []string, busy bool, err error) {
	if !filepath.IsAbs(gitDir) {
		return nil, false, errors.New("gitsrc: no git folder")
	}
	for _, f := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "sequencer", "rebase-merge", "rebase-apply", "BISECT_LOG", "BISECT_START"} {
		_, err := os.Lstat(filepath.Join(gitDir, f))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		busy = true
	}
	for _, f := range []string{"rebase-merge/head-name", "rebase-apply/head-name", "BISECT_START", "rebase-merge/update-refs"} {
		b, err := marker(filepath.Join(gitDir, f))
		if err != nil {
			return nil, false, err
		}
		for _, name := range splitLines(b) {
			name = strings.TrimSpace(name)
			if br, ok := strings.CutPrefix(name, "refs/heads/"); ok {
				name = br
			} else if f == "rebase-merge/update-refs" {
				continue // its other lines are commit ids
			}
			if name == "" || name == "detached HEAD" {
				continue // a rebase or bisect that started detached holds no branch
			}
			// BISECT_START holds a branch name or a commit id: either way,
			// hold whatever branch has that name.
			branches = append(branches, name)
		}
	}
	return branches, busy, nil
}

// marker reads a file git keeps for an operation: nil when it is not there;
// one that is there must be a regular file (not a link, not a folder) it can
// read.
func marker(p string) ([]byte, error) {
	fi, err := os.Lstat(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("gitsrc: %s is not a regular file", p)
	}
	return os.ReadFile(p)
}

// errUnaccounted: git has registered a worktree the listing does not show
// as it is.
var errUnaccounted = errors.New("gitsrc: a registered worktree is not accounted for")

// accountFor ties every worktree git registered (a folder under
// <common>/worktrees) to a linked worktree of the listing, both ways: its
// gitdir file names that worktree's folder and its HEAD what the listing says
// is checked out there. It sets each worktree's own git folder (the common
// folder for the main checkout). Anything it cannot read or tie is an error.
func accountFor(common string, wts []model.Worktree) error {
	entries, err := os.ReadDir(filepath.Join(common, "worktrees"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	wts[0].GitDir = common
	if len(entries) != len(wts)-1 {
		return errUnaccounted
	}
	for _, e := range entries {
		admin := filepath.Join(common, "worktrees", e.Name())
		gitdir, err := marker(filepath.Join(admin, "gitdir"))
		if err != nil || len(gitdir) == 0 {
			return errUnaccounted
		}
		p := strings.TrimSuffix(string(gitdir), "\n")
		if !filepath.IsAbs(p) {
			p = filepath.Join(admin, p) // worktree.useRelativePaths
		}
		folder := filepath.Dir(filepath.Clean(p))
		w := findWorktree(wts[1:], folder)
		if w == nil || w.GitDir != "" {
			return errUnaccounted
		}
		head, err := marker(filepath.Join(admin, "HEAD"))
		if err != nil {
			return errUnaccounted
		}
		h := strings.TrimSuffix(string(head), "\n")
		b, onBranch := w.Branch.Get()
		switch ref, sym := strings.CutPrefix(h, "ref: "); {
		case sym && (!onBranch || ref != "refs/heads/"+b):
			return errUnaccounted
		case !sym && (onBranch || !oidRe.MatchString(h)):
			return errUnaccounted
		}
		w.GitDir = admin
	}
	return nil
}

// findWorktree returns the worktree of wts at folder, the same folder
// through links too.
func findWorktree(wts []model.Worktree, folder string) *model.Worktree {
	for i := range wts {
		if wts[i].Path == folder {
			return &wts[i]
		}
	}
	real, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return nil
	}
	for i := range wts {
		if r, err := filepath.EvalSymlinks(wts[i].Path); err == nil && r == real {
			return &wts[i]
		}
	}
	return nil
}

// errWorktreeList: the worktree listing is not whole: cut short, or a record
// that does not start with an absolute path.
var errWorktreeList = errors.New("gitsrc: the worktree list is incomplete")

// parseWorktrees reads `git worktree list --porcelain -z`: records of
// NUL-ended fields, each record ended by an empty field and started by
// "worktree <path>" (a path may hold a newline). The first record is the main
// checkout. A listing that does not end a record, or a record that does not
// start with an absolute path, is an error: a cut answer could hide a
// checkout.
func parseWorktrees(out []byte) ([]model.Worktree, error) {
	if !bytes.HasSuffix(out, []byte{0, 0}) {
		return nil, errWorktreeList
	}
	var wts []model.Worktree
	open := false // a record started, its end not yet seen
	for _, f := range bytes.Split(out[:len(out)-1], []byte{0}) {
		field := string(f)
		if !open {
			p, ok := strings.CutPrefix(field, "worktree ")
			if !ok || !filepath.IsAbs(p) {
				return nil, errWorktreeList
			}
			wts = append(wts, model.Worktree{Path: p, Main: len(wts) == 0})
			open = true
			continue
		}
		w := &wts[len(wts)-1]
		switch {
		case field == "":
			open = false
		case strings.HasPrefix(field, "branch "):
			if b, ok := strings.CutPrefix(strings.TrimPrefix(field, "branch "), "refs/heads/"); ok && b != "" {
				w.Branch = model.Of(b)
			}
		case field == "locked" || strings.HasPrefix(field, "locked "):
			w.Locked = true
		case field == "prunable" || strings.HasPrefix(field, "prunable "):
			w.Prunable = true
		case field == "bare":
			w.Bare = true
		}
	}
	if len(wts) == 0 {
		return nil, errWorktreeList
	}
	return wts, nil // the last field, empty, ended the last record
}

// IsAncestor runs `git merge-base --is-ancestor a b`: exit 0 yes, 1 no,
// anything else (a missing commit) an error.
func (r *resolver) IsAncestor(ctx context.Context, root, a, b string) (bool, error) {
	if !oidRe.MatchString(a) || !oidRe.MatchString(b) {
		return false, errors.New("gitsrc: not a commit id")
	}
	_, err := r.git(ctx, root, "merge-base", "--is-ancestor", a, b)
	switch {
	case err == nil:
		return true, nil
	case exitCode(err) == 1:
		return false, nil
	default:
		return false, err
	}
}

// errCannotTell: git's answer about a worktree's files is incomplete.
var errCannotTell = errors.New("gitsrc: cannot tell whether the worktree is clean")

// TreeStatus reads one worktree: where git finds it from dir, what is
// checked out, and `git status`: untracked files one by one, ignored ones by
// matching folder, so a wholly ignored folder counts once. It is an error
// when status cannot see everything: git warned (a folder it cannot read),
// the index holds entries git was told to overlook (assume-unchanged,
// skip-worktree) or submodules, whose own changes status may not show.
func (r *resolver) TreeStatus(ctx context.Context, dir string) (model.TreeStatus, error) {
	var st model.TreeStatus
	out, err := r.git(ctx, dir, "rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir", "--verify", "HEAD^{commit}")
	if err != nil {
		return st, err
	}
	l := splitLines(out)
	if len(l) != 4 || !oidRe.MatchString(l[3]) {
		return st, errCannotTell
	}
	st.Top, st.GitDir, st.CommonDir, st.Tip = l[0], filepath.Clean(l[1]), filepath.Clean(l[2]), l[3]
	out, err = r.git(ctx, dir, "symbolic-ref", "--quiet", "HEAD")
	switch {
	case err == nil:
		st.Head = strings.TrimSpace(string(out))
	case exitCode(err) == 1: // detached
	default:
		return st, err
	}

	out, err = r.gitQuiet(ctx, dir, "ls-files", "-v", "-s", "-z")
	if err != nil {
		return st, err
	}
	for e := range bytes.SplitSeq(out, []byte{0}) {
		// "<tag> <mode> <oid> <stage>\t<path>": a lower-case tag is
		// assume-unchanged, S skip-worktree; mode 160000 a submodule.
		if len(e) == 0 {
			continue
		}
		if len(e) < 9 || e[1] != ' ' || e[0] == 'S' || e[0] >= 'a' && e[0] <= 'z' || string(e[2:8]) == "160000" {
			return st, errCannotTell
		}
	}

	// status runs a file's clean filter, a program the config names, when
	// the file's stat changed: a worktree where a filter attribute applies
	// to any tracked file is not one to read. The same listing limited to
	// files with no filter attribute must be the whole listing.
	plain, err := r.gitQuiet(ctx, dir, "ls-files", "-v", "-s", "-z", "--", ":(attr:!filter)")
	if err != nil {
		return st, err
	}
	if !bytes.Equal(plain, out) {
		return st, errCannotTell
	}

	out, err = r.gitQuiet(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignored=matching")
	if err != nil {
		return st, err
	}
	st.Clean = true
	for e := range bytes.SplitSeq(out, []byte{0}) {
		switch {
		case len(e) == 0:
		case bytes.HasPrefix(e, []byte("!! ")):
			st.Ignored++
		case len(e) >= 3 && e[2] == ' ':
			st.Clean = false
		}
		// a bare entry is the old name of a rename; its own entry said "not clean"
	}
	return st, nil
}

// LastStatus reads the worktree at dir in one git process, `git status
// --porcelain=v2 --branch`: the branch (Head, "" when detached), the commit
// checked out (Tip), whether anything is changed or untracked (Clean), and
// the ignored entries by matching folder (Ignored). It leaves out
// TreeStatus's other reads, which the caller makes before it: it is the last
// read before git removes a worktree.
func (r *resolver) LastStatus(ctx context.Context, dir string) (model.TreeStatus, error) {
	var st model.TreeStatus
	out, err := r.gitQuiet(ctx, dir, "status", "--porcelain=v2", "--branch", "-z", "--untracked-files=all", "--ignored=matching")
	if err != nil {
		return st, err
	}
	st.Clean = true
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		e := fields[i]
		switch {
		case e == "":
		case strings.HasPrefix(e, "# branch.oid "):
			st.Tip = strings.TrimPrefix(e, "# branch.oid ")
		case strings.HasPrefix(e, "# branch.head "):
			if h := strings.TrimPrefix(e, "# branch.head "); h != "(detached)" {
				st.Head = "refs/heads/" + h
			}
		case strings.HasPrefix(e, "# "): // the other headers
		case strings.HasPrefix(e, "! "):
			st.Ignored++
		case strings.HasPrefix(e, "2 "): // a rename: its old path follows
			st.Clean = false
			i++
		default: // changed, unmerged or untracked
			st.Clean = false
		}
	}
	if !oidRe.MatchString(st.Tip) {
		return st, errCannotTell
	}
	return st, nil
}

func splitLines(b []byte) []string {
	var out []string
	for l := range strings.SplitSeq(strings.TrimRight(string(b), "\n"), "\n") {
		if l = strings.TrimRight(l, "\r"); l != "" {
			out = append(out, l)
		}
	}
	return out
}

var slugPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// slugFromURL returns "owner/name" for a github.com remote URL, "" otherwise.
func slugFromURL(raw string) string {
	var path string
	switch {
	case strings.HasPrefix(raw, "git@github.com:"):
		path = strings.TrimPrefix(raw, "git@github.com:")
	default:
		u, err := url.Parse(raw)
		if err != nil || !strings.EqualFold(u.Hostname(), "github.com") {
			return ""
		}
		switch u.Scheme {
		case "https", "http", "ssh", "git":
		default:
			return ""
		}
		path = strings.TrimPrefix(u.Path, "/")
	}
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	owner, name, ok := strings.Cut(path, "/")
	if !ok || strings.Contains(name, "/") || !slugPart.MatchString(owner) || !slugPart.MatchString(name) ||
		strings.Trim(owner, ".") == "" || strings.Trim(name, ".") == "" {
		return ""
	}
	return owner + "/" + name
}
