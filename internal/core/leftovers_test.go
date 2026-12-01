package core

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/leftover"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
	"github.com/IZZY-Agency/sitboard/internal/state"
)

// fakeInventory answers from fixed git facts and counts the looks.
type fakeInventory struct {
	mu      sync.Mutex
	inv     map[string]model.RepoInventory // by main root
	trees   map[string]model.TreeStatus    // by worktree
	looks   int
	ancetor map[[2]string]bool
	read    map[string]int  // status reads by folder
	fail    map[string]bool // by main root: inv is returned with an error
	// treeErr: by worktree, the status read fails so; ancErr: every
	// ancestry question fails so; during runs once, at the first look.
	treeErr map[string]error
	ancErr  error
	during  func()
}

func (f *fakeInventory) Inventory(_ context.Context, root string) (model.RepoInventory, error) {
	f.mu.Lock()
	during := f.during
	f.during = nil
	f.mu.Unlock()
	if during != nil {
		during()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.looks++
	inv, ok := f.inv[root]
	if !ok {
		return inv, errors.New("not a work tree")
	}
	if f.fail[root] {
		return inv, errors.New("a partial clone")
	}
	return inv, nil
}

func (f *fakeInventory) IsAncestor(_ context.Context, _, a, b string) (bool, error) {
	if f.ancErr != nil {
		return false, f.ancErr
	}
	return a == b || f.ancetor[[2]string{a, b}], nil
}

func (f *fakeInventory) TreeStatus(_ context.Context, dir string) (model.TreeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.read == nil {
		f.read = map[string]int{}
	}
	f.read[dir]++
	if err := f.treeErr[dir]; err != nil {
		return model.TreeStatus{}, err
	}
	st, ok := f.trees[dir]
	if !ok {
		return st, errors.New("no such worktree")
	}
	return st, nil
}

func (f *fakeInventory) treeLooks(dir string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.read[dir]
}

func (f *fakeInventory) lookCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.looks
}

// fakeFolders: processes working in cwds, one each (pids 1000 on, parent
// 1), and procs as given.
type fakeFolders struct {
	mu    sync.Mutex
	cwds  []string
	procs []model.Proc
}

func (f *fakeFolders) set(procs ...model.Proc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.procs = procs
}

func (f *fakeFolders) Procs(context.Context) ([]model.Proc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := slices.Clone(f.procs)
	for i, d := range f.cwds {
		out = append(out, model.Proc{PID: 1000 + i, PPID: 1, Cwd: d})
	}
	return out, nil
}

var (
	tipFeat  = strings.Repeat("a", 40)
	tipOther = strings.Repeat("b", 40)
	alphaWT  = testHome + "/projects/alpha-wt"
)

type leftoverEnv struct {
	*testEnv
	inv     *fakeInventory
	folders *fakeFolders
}

// newLeftoverEnv: repo alpha on the board through one session, with a
// worktree alpha-wt on branch feat, whose pull request #5 merged two days ago.
func newLeftoverEnv(t *testing.T, cwds []string) *leftoverEnv {
	t.Helper()
	t.Setenv("HOME", testHome)
	// The sample folders are not on disk: all of them are on one disk.
	was := leftover.VolumeOf
	leftover.VolumeOf = func(string) (uint64, error) { return 1, nil }
	t.Cleanup(func() { leftover.VolumeOf = was })
	clock := &fakeClock{t: tNow}
	st, err := state.OpenAt(t.TempDir()+"/state.json", clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{clock: clock, repos: &fakeRepos{repos: map[string]model.Repo{}}, prs: &fakePRs{}, state: st}
	inv := &fakeInventory{
		inv: map[string]model.RepoInventory{alpha: {
			Worktrees: []model.Worktree{{Path: alpha, Main: true, Branch: model.Of("main")}, {Path: alphaWT, Branch: model.Of("feat")}},
			Branches:  []model.Branch{{Name: "main", Tip: tipOther}, {Name: "feat", Tip: tipFeat}},
			Origin:    model.GitHubRepo(exRepo), CommonDir: alpha + "/.git",
		}},
		trees: map[string]model.TreeStatus{alphaWT: {Clean: true, Ignored: 3, Top: alphaWT, GitDir: alpha + "/.git/worktrees/alpha-wt",
			CommonDir: alpha + "/.git", Head: "refs/heads/feat", Tip: tipFeat}},
	}
	folders := &fakeFolders{cwds: cwds}
	e.board = newBoard(t, Options{Repos: e.repos, PRs: e.prs, Inventory: inv, Folders: folders, State: st,
		Now: e.clock.Now, StaleAfter: 20 * time.Minute})
	e.board.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOK}})
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main"), Remote: model.GitHubRepo(exRepo)})
	e.repos.set(alphaWT, model.Repo{Root: alphaWT, MainRoot: alpha, Branch: model.Of("feat"), Remote: model.GitHubRepo(exRepo)})
	e.prs.prs = []model.PullRequest{{Repo: model.GitHubRepo(exRepo), Number: 5, Title: "Sample change", HeadBranch: "feat", State: model.PRStateMerged,
		OpenedAt: tNow.Add(-72 * time.Hour), ClosedAt: tNow.Add(-48 * time.Hour), HeadOID: tipFeat, HeadRefOID: tipFeat,
		BaseBranch: "main", BaseIsDefault: true}}
	return &leftoverEnv{testEnv: e, inv: inv, folders: folders}
}

// workerPID is the process of the worker addWorker adds; workerProcs are it,
// the shell that started it and one it started, all in alpha-wt.
const workerPID = 4100

var workerProcs = []model.Proc{
	{PID: workerPID - 1, PPID: 1, Cwd: alphaWT},
	{PID: workerPID, PPID: workerPID - 1, Cwd: alphaWT},
	{PID: workerPID + 1, PPID: workerPID, Cwd: alphaWT + "/web"},
}

// worker in alpha-wt that created #5, finished an hour ago and was seen.
func (e *leftoverEnv) addWorker(t *testing.T, id string) {
	t.Helper()
	s := session(id, model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder, s.PID = alphaWT, workerPID
	s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
	e.board.applySync(s)
	e.board.tick()
	if err := e.board.MarkSeen(mustCardID(t, "claude", id)); err != nil {
		t.Fatal(err)
	}
}

func list(t *testing.T, b *Board) contract.Leftovers {
	t.Helper()
	l, err := b.Leftovers(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestLeftoverWorktreeWithItsSession(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.folders.set(workerProcs...)
	e.addWorker(t, "s1")
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick() // the count reaches the snapshot after the look

	l := list(t, e.board)
	if l.State != contract.LeftoversReady || len(l.Items) != 1 {
		t.Fatalf("list = %+v", l)
	}
	it := l.Items[0]
	if it.PullRequest.Number != 5 || !it.Waiting || !it.OwnSession {
		t.Fatalf("item = %+v", it)
	}
	kinds := []contract.LeftoverKind{}
	for _, p := range it.Parts {
		kinds = append(kinds, p.Kind)
	}
	want := []contract.LeftoverKind{contract.LeftoverSession, contract.LeftoverWorktree, contract.LeftoverBranch, contract.LeftoverRemoteBranch}
	if len(kinds) != len(want) {
		t.Fatalf("parts = %v", kinds)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("parts = %v, want %v", kinds, want)
		}
	}
	if it.Parts[0].CardID != "claude:s1" || it.Parts[1].Path != "~/projects/alpha-wt" || it.Parts[1].Ignored != 3 {
		t.Fatalf("parts = %+v", it.Parts)
	}
	if n := e.board.Snapshot().Leftovers; n != (contract.LeftoversSummary{Items: 1}) {
		t.Fatalf("snapshot count = %+v", n)
	}
	hasNoAbsolutePath(t, it.Parts[1].Path)
}

// The board's own sessions and terminals count by their folders, whatever
// folder their processes report (none here): an open session or terminal in
// the worktree holds it; the leftover session itself makes it wait.
func TestBoardKnownSessionsHoldTheWorktree(t *testing.T) {
	cases := map[string]struct {
		setup   func(e *leftoverEnv)
		waiting bool
	}{
		"its leftover session": {func(*leftoverEnv) {}, true},
		"its leftover session, in its own terminal": {func(e *leftoverEnv) {
			s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
			s.Folder, s.TerminalID = alphaWT, termUUID
			s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
			e.board.applySync(s)
			e.board.applySync(model.TerminalFact{ID: termUUID, Folder: alphaWT, HasAgent: true})
		}, true},
		"another open session": {func(e *leftoverEnv) {
			o := session("s9", model.StatusBusy, tNow)
			o.Folder = alphaWT + "/sub"
			e.board.applySync(o)
		}, false},
		"a session with unknown liveness": {func(e *leftoverEnv) {
			o := session("s9", model.StatusBusy, tNow)
			o.Folder, o.Live = alphaWT, model.Unknown[bool]()
			e.board.applySync(o)
		}, false},
		"a terminal": {func(e *leftoverEnv) {
			e.board.applySync(model.TerminalFact{ID: termUUID, Folder: alphaWT})
		}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			e.addWorker(t, "s1")
			c.setup(e)
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			l := list(t, e.board)
			if c.waiting {
				if len(l.Items) != 1 || !l.Items[0].Waiting {
					t.Fatalf("list = %+v", l)
				}
				return
			}
			if len(l.Items) != 0 || len(l.Held) != 1 || l.Held[0].Reason != contract.HeldInUse {
				t.Fatalf("list = %+v", l)
			}
		})
	}
}

// A session whose folder is no leftover worktree is offered for closing on
// its own only from its repo's main checkout, on the default branch its pull
// request merged into, with clean files, in a repo looked at in full this
// time. Anything else is counted as held back.
func TestStandaloneSessionNeedsACleanDefaultCheckout(t *testing.T) {
	nested := alpha + "/.claude/worktrees/x"
	cases := map[string]struct {
		folder string
		setup  func(e *leftoverEnv) // before the session, or after it when late
		listed bool
		late   bool
	}{
		"clean default checkout": {alpha, func(*leftoverEnv) {}, true, false},
		"a subfolder of it":      {alpha + "/docs", func(*leftoverEnv) {}, true, false},
		"modified files": {alpha, func(e *leftoverEnv) {
			st := e.inv.trees[alpha]
			st.Clean = false
			e.inv.trees[alpha] = st
		}, false, false},
		"status fails": {alpha, func(e *leftoverEnv) { delete(e.inv.trees, alpha) }, false, false},
		"another branch": {alpha, func(e *leftoverEnv) {
			inv := e.inv.inv[alpha]
			inv.Worktrees[0].Branch = model.Of("other")
			inv.Branches = append(inv.Branches, model.Branch{Name: "other", Tip: tipOther})
			e.inv.inv[alpha] = inv
			st := e.inv.trees[alpha]
			st.Head = "refs/heads/other"
			e.inv.trees[alpha] = st
		}, false, false},
		"detached": {alpha, func(e *leftoverEnv) {
			inv := e.inv.inv[alpha]
			inv.Worktrees[0].Branch = model.Unknown[string]()
			e.inv.inv[alpha] = inv
			st := e.inv.trees[alpha]
			st.Head = ""
			e.inv.trees[alpha] = st
		}, false, false},
		"checkout moved since": {alpha, func(e *leftoverEnv) {
			st := e.inv.trees[alpha]
			st.Tip = tipFeat
			e.inv.trees[alpha] = st
		}, false, false},
		"switched since": {alpha, func(e *leftoverEnv) {
			st := e.inv.trees[alpha]
			st.Head = "refs/heads/other"
			e.inv.trees[alpha] = st
		}, false, false},
		"only the default branch here": {alpha, func(e *leftoverEnv) {
			inv := e.inv.inv[alpha]
			inv.Worktrees, inv.Branches = inv.Worktrees[:1], inv.Branches[:1]
			e.inv.inv[alpha] = inv
		}, true, false},
		"more branches than one look checks": {alpha, func(e *leftoverEnv) {
			inv := e.inv.inv[alpha]
			for i := range leftover.MaxNames {
				inv.Branches = append(inv.Branches, model.Branch{Name: fmt.Sprintf("b%d", i), Tip: tipOther})
			}
			e.inv.inv[alpha] = inv
		}, false, false},
		"a checkout of the default branch that is not the main one": {nested, func(e *leftoverEnv) {
			inv := e.inv.inv[alpha]
			inv.Worktrees = append(inv.Worktrees, model.Worktree{Path: nested, Branch: model.Of("main")})
			e.inv.inv[alpha] = inv
			e.inv.trees[nested] = model.TreeStatus{Clean: true, Top: nested, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
				Head: "refs/heads/main", Tip: tipOther}
		}, false, false},
		"merge under way": {alpha, func(e *leftoverEnv) {
			inv := e.inv.inv[alpha]
			inv.Worktrees[0].Operation = true
			e.inv.inv[alpha] = inv
		}, false, false},
		"base not the default branch": {alpha, func(e *leftoverEnv) { e.prs.prs[0].BaseIsDefault = false }, false, false},
		"a worktree that is no leftover": {nested, func(e *leftoverEnv) {
			inv := e.inv.inv[alpha]
			inv.Worktrees = append(inv.Worktrees, model.Worktree{Path: nested, Branch: model.Of("other")})
			e.inv.inv[alpha] = inv
		}, false, false},
		"git fails": {alpha, func(e *leftoverEnv) { delete(e.inv.inv, alpha) }, false, false},
		"GitHub fails": {alpha, func(e *leftoverEnv) {
			e.prs.mu.Lock()
			e.prs.err = errors.New("rate limited")
			e.prs.mu.Unlock()
		}, false, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			e.inv.trees[alpha] = model.TreeStatus{Clean: true, Ignored: 2, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
				Head: "refs/heads/main", Tip: tipOther}
			e.repos.set(c.folder, model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main"), Remote: model.GitHubRepo(exRepo)})
			if !c.late {
				c.setup(e)
			}
			s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
			s.Folder = c.folder
			s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
			e.board.applySync(s)
			e.board.tick()
			if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
				t.Fatal(err)
			}
			if c.late {
				c.setup(e)
			}
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			l := list(t, e.board)
			listed := false
			for _, it := range l.Items {
				for _, p := range it.Parts {
					if p.Kind == contract.LeftoverSession {
						listed = true // in the item of its pull request (TestSessionsOfOnePullRequestShareItsItem)
					}
				}
			}
			unknown := 0
			for _, h := range l.Held {
				if h.Reason == contract.HeldUnknown {
					unknown = h.Count
				}
			}
			if listed != c.listed || !c.listed && unknown != 1 || c.listed && unknown != 0 {
				t.Fatalf("listed %v, unknown %d: %+v", listed, unknown, l)
			}
		})
	}
}

// Sessions for one pull request in one clone come in one item, with its
// worktree and branch: the list counts the pull request once.
func TestSessionsOfOnePullRequestShareItsItem(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
		Head: "refs/heads/main", Tip: tipOther}
	for _, id := range []string{"s1", "s3"} {
		s := session(id, model.StatusFinished, tNow.Add(-time.Hour))
		s.Folder = alpha
		s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
		e.board.applySync(s)
		e.board.tick()
		if err := e.board.MarkSeen(mustCardID(t, "claude", id)); err != nil {
			t.Fatal(err)
		}
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 1 {
		t.Fatalf("items = %+v", l.Items)
	}
	kinds := []contract.LeftoverKind{}
	for _, p := range l.Items[0].Parts {
		kinds = append(kinds, p.Kind)
	}
	want := []contract.LeftoverKind{contract.LeftoverSession, contract.LeftoverSession, contract.LeftoverWorktree,
		contract.LeftoverBranch, contract.LeftoverRemoteBranch}
	if !slices.Equal(kinds, want) || l.Items[0].Waiting || e.board.Snapshot().Leftovers.Items != 1 {
		t.Fatalf("parts = %v, item %+v", kinds, l.Items[0])
	}
}

// Nothing works in the worktree: it is listed, not waiting, with its branch
// and the branch on GitHub.
func TestLeftoverWorktreeListedWhenFree(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	other := session("s2", model.StatusBusy, tNow)
	e.board.applySync(other) // keeps alpha on the board
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 1 || l.Items[0].Waiting {
		t.Fatalf("list = %+v", l)
	}
	want := []contract.LeftoverPart{
		{Kind: contract.LeftoverWorktree, Path: "~/projects/alpha-wt", Ignored: 3},
		{Kind: contract.LeftoverBranch, Branch: "feat", Path: "~/projects/alpha"},
		{Kind: contract.LeftoverRemoteBranch, Branch: "feat"},
	}
	if !slices.Equal(l.Items[0].Parts, want) {
		t.Fatalf("parts = %+v, want %+v", l.Items[0].Parts, want)
	}
}

// A repo whose origin is no longer the repository the board asked GitHub
// about lists nothing: the evidence would be about another repository.
func TestLeftoversNothingWhenOriginChanged(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	inv := e.inv.inv[alpha]
	inv.Origin = model.GitHubRepo("example-org/other-repo")
	e.inv.inv[alpha] = inv
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversReady || len(l.Items) != 0 || !l.Partial {
		t.Fatalf("list = %+v", l)
	}
}

// The session is no leftover while its pull request merged less than a day
// ago, or while it has a live worker; the worktree it sits in is held back.
func TestSessionLeftoverRules(t *testing.T) {
	cases := map[string]func(e *leftoverEnv){
		"merged an hour ago": func(e *leftoverEnv) {
			e.prs.prs[0].ClosedAt = tNow.Add(-time.Hour)
		},
		"has a live worker": func(e *leftoverEnv) {
			w := session("w1", model.StatusBusy, tNow)
			w.Parent = model.Of(claudeKey("s1"))
			e.board.applySync(w)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, []string{alphaWT})
			setup(e)
			e.addWorker(t, "s1")
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			l := list(t, e.board)
			for _, it := range l.Items {
				for _, p := range it.Parts {
					if p.Kind == contract.LeftoverSession {
						t.Fatalf("session listed: %+v", l)
					}
				}
			}
			if len(l.Held) != 1 || l.Held[0].Reason != contract.HeldInUse {
				t.Fatalf("held = %+v", l.Held)
			}
		})
	}
}

// The one-day rule on its own: an otherwise eligible Idle session is no
// leftover until its last pull request merged a full day ago. (On the board
// such a card sits in Done first, so only this test reaches the rule.)
func TestSessionLeftoverOneDayBoundary(t *testing.T) {
	c := contract.Card{Column: contract.ColumnIdle}
	c.Agent.Status = contract.AgentStatusFinished
	for name, tc := range map[string]struct {
		closed time.Time
		want   bool
	}{
		"a moment before a day": {tNow.Add(-doneWindow + time.Nanosecond), false},
		"exactly a day":         {tNow.Add(-doneWindow), true},
		"merged in the future":  {tNow.Add(time.Hour), false},
	} {
		pr := model.PullRequest{State: model.PRStateMerged, ClosedAt: tc.closed}
		if got := sessionLeftover(c, false, true, false, pr, true, tNow); got != tc.want {
			t.Errorf("%s: leftover = %v, want %v", name, got, tc.want)
		}
	}
	day := model.PullRequest{State: model.PRStateMerged, ClosedAt: tNow.Add(-2 * doneWindow)}
	if !sessionLeftover(c, false, true, false, day, true, tNow) || sessionLeftover(c, false, true, false, day, false, tNow) {
		t.Error("the merged evidence is not what decides")
	}
}

// A session is a leftover only on its own evidence: a known finished status,
// and every pull request it created answered and merged a day ago. A pull
// request GitHub did not answer, an unknown status, or no created pull
// request at all (a branch alone links nothing) leave it an open session,
// which holds its worktree. Claude Code and Codex sessions are alike: both
// report the pull requests they created.
func TestSessionLeftoverNeedsItsOwnEvidence(t *testing.T) {
	cases := map[string]struct {
		session func() model.SessionFact
		waiting bool // listed as a leftover session, its worktree waiting
	}{
		"every created pull request merged": {func() model.SessionFact {
			return createdBy("s1", 5)
		}, true},
		"one created pull request not answered": {func() model.SessionFact {
			return createdBy("s1", 5, 6)
		}, false},
		"status unknown": {func() model.SessionFact {
			s := createdBy("s1", 5)
			s.Status = model.Unknown[model.Status]()
			return s
		}, false},
		"a Codex session whose created pull request merged": {func() model.SessionFact {
			s := createdBy("c1", 5)
			s.Key = model.SessionKey{Tool: model.ToolCodex, ID: "c1"}
			return s
		}, true},
		"no created pull request, the branch's merged": {func() model.SessionFact {
			s := createdBy("c1", 5)
			s.Key, s.CreatedPRs = model.SessionKey{Tool: model.ToolCodex, ID: "c1"}, nil
			return s
		}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			s := c.session()
			e.board.applySync(s)
			e.board.tick()
			if err := e.board.MarkSeen(mustCardID(t, string(s.Key.Tool), s.Key.ID)); err != nil {
				t.Fatal(err)
			}
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			l := list(t, e.board)
			if c.waiting {
				if len(l.Items) != 1 || !l.Items[0].Waiting || l.Items[0].Parts[0].Kind != contract.LeftoverSession {
					t.Fatalf("list = %+v", l)
				}
				return
			}
			if len(l.Items) != 0 || len(l.Held) != 1 || l.Held[0].Reason != contract.HeldInUse {
				t.Fatalf("list = %+v", l)
			}
		})
	}
}

// createdBy: a session in alpha-wt that created the given pull requests of
// the sample repo, finished an hour ago.
func createdBy(id string, numbers ...int) model.SessionFact {
	s := session(id, model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder = alphaWT
	for _, n := range numbers {
		s.CreatedPRs = append(s.CreatedPRs, model.PRRef{Repo: model.GitHubRepo(exRepo), Number: n})
	}
	return s
}

// A branch checked out twice is held back, and a session in either checkout
// is not offered for closing: its folder holds work.
func TestSessionInASecondCheckoutIsNotALeftover(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	second := testHome + "/projects/alpha-wt2"
	inv := e.inv.inv[alpha]
	inv.Worktrees = append(inv.Worktrees, model.Worktree{Path: second, Branch: model.Of("feat")})
	e.inv.inv[alpha] = inv
	e.repos.set(second, model.Repo{Root: second, MainRoot: alpha, Branch: model.Of("feat"), Remote: model.GitHubRepo(exRepo)})
	s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder = second
	s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
	e.board.applySync(s)
	e.board.tick()
	if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
		t.Fatal(err)
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 0 || len(l.Held) != 1 || l.Held[0].Reason != contract.HeldInUse {
		t.Fatalf("list = %+v", l)
	}
}

func TestLeftoversOffWithoutGitHub(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	e.board.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOff}})
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversOff || len(l.Items) != 0 {
		t.Fatalf("list = %+v", l)
	}
	if n := e.inv.lookCount(); n != 0 {
		t.Fatalf("git was asked %d times with GitHub off", n)
	}
	if e.board.Snapshot().Leftovers != (contract.LeftoversSummary{}) {
		t.Fatal("count with GitHub off")
	}
}

// One look per ten minutes, however often the clock ticks.
func TestLeftoversLookEveryTenMinutes(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	for i := range 6 {
		e.clock.Set(tNow.Add(time.Duration(i) * tickEvery))
		e.board.tick()
	}
	if n := e.inv.lookCount(); n != 1 {
		t.Fatalf("%d looks in a minute", n)
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	if n := e.inv.lookCount(); n != 2 {
		t.Fatalf("%d looks after ten minutes", n)
	}
}

func TestLeftoversLoadingBeforeTheFirstLook(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	if l := list(t, e.board); l.State != contract.LeftoversLoading || l.Items == nil || l.Held == nil {
		t.Fatalf("list = %+v", l)
	}
}

// A repo whose git or GitHub could not answer lists nothing, and the list
// says it is partial.
func TestLeftoversPartialWhenARepoCannotAnswer(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 1 || l.Partial {
		t.Fatalf("answered: list = %+v", l)
	}
	e.prs.mu.Lock()
	e.prs.err = errors.New("rate limited")
	e.prs.mu.Unlock()
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversReady || len(l.Items) != 0 || !l.Partial {
		t.Fatalf("GitHub failing: list = %+v", l)
	}
	e.prs.mu.Lock()
	e.prs.err = nil
	e.prs.mu.Unlock()
	delete(e.inv.inv, alpha)
	e.clock.Set(tNow.Add(2 * leftoversEvery))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversReady || len(l.Items) != 0 || !l.Partial {
		t.Fatalf("git failing: list = %+v", l)
	}
}

// A head GitHub may not have answered in full holds its merged work back,
// and the list says it may be incomplete: a head whose only pull requests
// were left out shows nothing at all. The repo was not looked at in full, so
// no session is offered from its main checkout.
func TestLeftoversHoldAnIncompleteHead(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.prs.incomplete = map[string]bool{"feat": true}
	e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
		Head: "refs/heads/main", Tip: tipOther}
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder, s.CreatedPRs = alpha, []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
	e.board.applySync(s)
	e.board.tick()
	if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
		t.Fatal(err)
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 0 || len(l.Held) != 1 || l.Held[0] != (contract.HeldCount{Reason: contract.HeldUnknown, Count: 2}) || !l.Partial {
		t.Fatalf("list = %+v", l)
	}
	if n := e.board.Snapshot().Leftovers; n != (contract.LeftoversSummary{Held: 2, Partial: true}) {
		t.Fatalf("snapshot = %+v", n)
	}
}

// Leftovers asks GitHub through Evidence, never through the board's cached
// lookups: a provider without it turns Leftovers off.
func TestLeftoversNeedFreshEvidence(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	e.board.tick()
	e.board.tick()
	asked := false
	for _, c := range e.prs.calls {
		asked = asked || c.evidence
		if c.numbers == nil && slices.Contains(c.branches, "feat") && !c.evidence {
			t.Fatalf("leftover names asked through Lookup: %+v", c)
		}
	}
	if !asked {
		t.Fatal("Evidence never asked")
	}
	b := newBoard(t, Options{Repos: e.repos, PRs: lookupOnly{e.prs}, Inventory: e.inv, State: e.state, Now: e.clock.Now})
	b.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOK}})
	b.tick()
	if l := list(t, b); l.State != contract.LeftoversOff {
		t.Fatalf("without evidence: %+v", l)
	}
}

// lookupOnly is a PR provider that cannot answer Evidence.
type lookupOnly struct{ f *fakePRs }

func (l lookupOnly) Probe(ctx context.Context) source.Status { return l.f.Probe(ctx) }
func (l lookupOnly) Lookup(ctx context.Context, repo model.ForgeRepo, n []int, b []string) ([]model.PullRequest, error) {
	return l.f.Lookup(ctx, repo, n, b)
}

// A look with no repo on the board yet (they resolve in the background) does
// not use up the ten minutes: the first look with a repo comes at the next
// tick.
func TestNoRepoYetDoesNotDelayTheFirstLook(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversReady || len(l.Items) != 0 {
		t.Fatalf("no repo: %+v", l)
	}
	e.board.applySync(session("s2", model.StatusBusy, tNow)) // alpha joins the board
	e.clock.Set(tNow.Add(leftoversSoonest))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 1 {
		t.Fatalf("a minute after alpha joined: %+v", l)
	}
}

// The only session on the board sits in a folder git gave no answer about:
// no repo to look at, and the list says it is incomplete until git answers.
func TestOnlyAnUnresolvedFolderMakesTheEmptyListPartial(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.repos.fail = map[string]bool{alpha: true}
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversReady || len(l.Items) != 0 || !l.Partial {
		t.Fatalf("no answer: %+v", l)
	}
	if s := e.board.Snapshot(); !s.Leftovers.Partial {
		t.Fatalf("summary = %+v", s.Leftovers)
	}
}

// A pull request the board sees merge brings the next look forward: a minute
// after the last one, not ten.
func TestNewMergeBringsTheLookForward(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.prs.prs[0].State, e.prs.prs[0].ClosedAt = model.PRStateOpen, time.Time{}
	s := session("s2", model.StatusBusy, tNow)
	s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
	e.board.applySync(s)
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 0 {
		t.Fatalf("open: %+v", l)
	}
	looks := e.inv.lookCount()
	e.prs.mu.Lock()
	e.prs.prs[0].State, e.prs.prs[0].ClosedAt = model.PRStateMerged, tNow.Add(-time.Minute)
	e.prs.mu.Unlock()
	step := leftoversSoonest / 3
	for i := 1; i <= 9; i++ {
		e.clock.Set(tNow.Add(time.Duration(i) * step))
		e.board.tick()
		if time.Duration(i)*step < leftoversSoonest && e.inv.lookCount() != looks {
			t.Fatalf("looked again %v after the last look", time.Duration(i)*step)
		}
	}
	if l := list(t, e.board); len(l.Items) != 1 || e.inv.lookCount() != looks+1 {
		t.Fatalf("after the merge: %d looks, %+v", e.inv.lookCount()-looks, l)
	}
	// The board learns of merges once a minute; whenever it does, the look
	// it brings forward still waits a minute after the last one.
	e.board.mu.Lock()
	e.board.prs[model.PRRef{Repo: model.GitHubRepo(exRepo), Number: 77}] = model.PullRequest{Repo: model.GitHubRepo(exRepo), Number: 77, State: model.PRStateMerged}
	soon := e.board.leftoversDueLocked(e.board.leftoverAt.Add(leftoversSoonest / 2))
	later := e.board.leftoversDueLocked(e.board.leftoverAt.Add(leftoversSoonest))
	e.board.mu.Unlock()
	if soon || !later {
		t.Fatalf("due after half a minute %v, after a minute %v", soon, later)
	}
}

// A listed session that closes brings the next look forward: a minute
// later, not ten.
func TestClosedSessionBringsTheLookForward(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.folders.set(workerProcs...)
	e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
	e.addWorker(t, "s1")
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 1 || !l.Items[0].Waiting {
		t.Fatalf("list = %+v", l)
	}
	looks := e.inv.lookCount()
	e.clock.Set(tNow.Add(leftoversEvery + leftoversSoonest))
	e.board.tick()
	if n := e.inv.lookCount(); n != looks {
		t.Fatalf("looked again with nothing changed: %d", n)
	}
	// The next look starts now; the session closes right after it.
	e.clock.Set(tNow.Add(2 * leftoversEvery))
	e.board.tick()
	looks = e.inv.lookCount()
	s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder = alphaWT
	s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
	s.Ended = true
	e.board.applySync(s)
	e.board.tick()
	if n := e.inv.lookCount(); n != looks {
		t.Fatalf("looked again within a minute: %d", n)
	}
	e.clock.Set(tNow.Add(2*leftoversEvery + leftoversSoonest))
	e.board.tick()
	e.board.tick()
	if n := e.inv.lookCount(); n != looks+1 {
		t.Fatalf("%d looks after the session closed, want %d", n, looks+1)
	}
	for _, it := range list(t, e.board).Items {
		for _, p := range it.Parts {
			if p.Kind == contract.LeftoverSession {
				t.Fatalf("closed session still listed: %+v", it)
			}
		}
	}
}

// A leftover session's worktree waits for it only while every process in
// the worktree is the session's own: its process, the shell that started it
// and the ones it started. Any other process holds it as in use, and so does
// any process when the session's own is not running.
func TestWaitingOnlyForTheSessionsOwnProcesses(t *testing.T) {
	cases := map[string]struct {
		procs   []model.Proc
		waiting bool
	}{
		"its own":          {workerProcs, true},
		"and another":      {append(slices.Clone(workerProcs), model.Proc{PID: 5000, PPID: 1, Cwd: alphaWT + "/web"}), false},
		"its process gone": {workerProcs[2:], false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			e.folders.set(c.procs...)
			e.addWorker(t, "s1")
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			l := list(t, e.board)
			if c.waiting {
				if len(l.Items) != 1 || !l.Items[0].Waiting {
					t.Fatalf("list = %+v", l)
				}
				return
			}
			if len(l.Items) != 0 || len(l.Held) != 1 || l.Held[0].Reason != contract.HeldInUse {
				t.Fatalf("list = %+v", l)
			}
		})
	}
}

// A session joins only the row of a pull request it created: one sitting
// in another pull request's worktree makes that worktree wait, and gets a
// row of its own.
func TestSessionJoinsOnlyItsOwnPullRequest(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.prs.prs = append(e.prs.prs, model.PullRequest{Repo: model.GitHubRepo(exRepo), Number: 10, Title: "Another change", HeadBranch: "other",
		State: model.PRStateMerged, OpenedAt: tNow.Add(-80 * time.Hour), ClosedAt: tNow.Add(-50 * time.Hour), HeadOID: tipOther,
		BaseBranch: "main", BaseIsDefault: true})
	s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder, s.PID = alphaWT, workerPID
	s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 10}} // not #5, whose worktree it sits in
	e.folders.set(workerProcs...)
	e.board.applySync(s)
	// The session that did create #5 sits in the clean main checkout: it
	// joins #5's row, but it is not the one the worktree waits for.
	e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
		Head: "refs/heads/main", Tip: tipOther}
	o := session("s2", model.StatusFinished, tNow.Add(-time.Hour))
	o.Folder = alpha
	o.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
	e.board.applySync(o)
	e.board.tick()
	for _, id := range []string{"s1", "s2"} {
		if err := e.board.MarkSeen(mustCardID(t, "claude", id)); err != nil {
			t.Fatal(err)
		}
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 2 {
		t.Fatalf("list = %+v", l)
	}
	for _, it := range l.Items {
		switch it.PullRequest.Number {
		case 5:
			if !it.Waiting || it.OwnSession || it.Parts[0].Kind != contract.LeftoverSession || it.Parts[0].CardID != "claude:s2" ||
				it.Parts[1].Kind != contract.LeftoverWorktree {
				t.Errorf("#5 = %+v", it)
			}
		case 10:
			if len(it.Parts) != 1 || it.Parts[0].Kind != contract.LeftoverSession || it.Parts[0].CardID != "claude:s1" {
				t.Errorf("#10 = %+v", it)
			}
		default:
			t.Errorf("item %+v", it)
		}
	}
}

// A coordinator whose live worker works outside --roots (no card on the
// board) still has work going: it is no leftover.
func TestCoordinatorWithAWorkerOutsideTheRoots(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.board.roots = []string{testHome + "/projects"}
	e.folders.set(workerProcs...)
	w := session("w1", model.StatusBusy, tNow)
	w.Folder, w.Parent = "/srv/elsewhere", model.Of(claudeKey("s1"))
	e.board.applySync(w)
	e.addWorker(t, "s1")
	for _, c := range e.board.Snapshot().Cards {
		if c.ID == "claude:w1" {
			t.Fatalf("the worker has a card: %+v", c)
		}
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 0 || len(l.Held) != 1 || l.Held[0].Reason != contract.HeldInUse {
		t.Fatalf("list = %+v", l)
	}
}

// One look reads each checkout's status once, however many sessions sit in
// it.
func TestOneStatusPerCheckoutPerLook(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
		Head: "refs/heads/main", Tip: tipOther}
	for _, id := range []string{"s1", "s2", "s3"} {
		s := session(id, model.StatusFinished, tNow.Add(-time.Hour))
		s.Folder, s.CreatedPRs = alpha+"/"+id, []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
		e.repos.set(s.Folder, model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main"), Remote: model.GitHubRepo(exRepo)})
		e.board.applySync(s)
		e.board.tick()
		if err := e.board.MarkSeen(mustCardID(t, "claude", id)); err != nil {
			t.Fatal(err)
		}
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 1 || len(l.Items[0].Parts) != 6 {
		t.Fatalf("list = %+v", l)
	}
	if n := e.inv.treeLooks(alpha); n != 1 {
		t.Fatalf("%d status reads of the main checkout, want 1", n)
	}
}

// Paths and branch names are shown exactly as they are: two that differ
// only in spaces or an invisible character stay apart. A worktree outside
// the home folder, which would show by its base name only, or a name that is
// not text, is held back.
func TestLeftoverNamesShownExactly(t *testing.T) {
	odd := testHome + "/projects/alpha  wt\u200b"
	cases := map[string]struct {
		path, branch string
		listed       bool
	}{
		"spaces and invisible": {odd, "feat\u200b ", true},
		"outside home":         {"/srv/alpha-wt", "feat", false},
		"branch not text":      {alphaWT, "feat\xff", false},
		"path not text":        {alphaWT + "\xff", "feat", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			inv := e.inv.inv[alpha]
			inv.Worktrees[1].Path, inv.Worktrees[1].Branch = c.path, model.Of(c.branch)
			inv.Branches[1].Name = c.branch
			e.inv.inv[alpha] = inv
			st := e.inv.trees[alphaWT]
			st.Top, st.Head = c.path, "refs/heads/"+c.branch
			e.inv.trees[c.path] = st
			e.prs.prs[0].HeadBranch = c.branch
			e.board.applySync(session("s2", model.StatusBusy, tNow))
			e.board.tick()
			e.board.tick()
			l := list(t, e.board)
			if !c.listed {
				if len(l.Items) != 0 || len(l.Held) != 1 || l.Held[0].Reason != contract.HeldUnknown {
					t.Fatalf("list = %+v", l)
				}
				return
			}
			if len(l.Items) != 1 {
				t.Fatalf("list = %+v", l)
			}
			p := l.Items[0].Parts
			if p[0].Path != "~/projects/alpha  wt\u200b" || p[1].Branch != c.branch || p[1].Path != "~/projects/alpha" || p[2].Branch != c.branch {
				t.Fatalf("parts = %+v", p)
			}
		})
	}
}

// A checkout of another repo on the board inside a merged worktree holds the
// worktree back, even when that repo cannot be looked at.
// A linked worktree of another repo sits inside the worktree; that repo's
// main clone is elsewhere and the rest of its inventory fails (a partial
// clone): the worktree it lists still holds the outer one back.
func TestWorktreeHoldingAnUnreadableReposCheckout(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	beta, betaWT := testHome+"/projects/beta", alphaWT+"/vendor/beta-wt"
	e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: model.GitHubRepo("example-org/beta")})
	e.inv.inv[beta] = model.RepoInventory{Worktrees: []model.Worktree{{Path: beta, Main: true, Branch: model.Of("main")}, {Path: betaWT, Branch: model.Of("x")}}}
	e.inv.fail = map[string]bool{beta: true}
	o := session("s2", model.StatusBusy, tNow)
	o.Folder = beta
	e.board.applySync(o)
	e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 0 || !slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldNested, Count: 1}) || !l.Partial {
		t.Fatalf("list = %+v", l)
	}
}

// Another repo on the board cannot be read before git lists its worktrees
// (its main checkout is unreadable for a moment): one of them may sit in an
// ignored folder of alpha-wt, where alpha-wt's own status does not show it,
// so alpha-wt is held back and the list says it is incomplete. When the
// listing was whole and only the rest failed, alpha-wt is offered.
func TestUnlistedWorktreesHoldAWorktreeWithIgnoredFiles(t *testing.T) {
	for _, listed := range []bool{false, true} {
		t.Run(fmt.Sprint("listed ", listed), func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			e.folders.set(workerProcs...)
			e.addWorker(t, "s1")
			beta := testHome + "/projects/beta"
			e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: model.GitHubRepo("example-org/beta")})
			e.inv.inv[beta] = model.RepoInventory{WorktreesListed: listed, Worktrees: []model.Worktree{{Path: beta, Main: true, Branch: model.Of("main")}}}
			e.inv.fail = map[string]bool{beta: true}
			o := session("s2", model.StatusBusy, tNow)
			o.Folder = beta
			e.board.applySync(o)
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			e.board.tick()
			l := list(t, e.board)
			if !l.Partial {
				t.Fatalf("list = %+v", l)
			}
			unknown := slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldUnknown, Count: 1})
			if listed && (len(l.Items) != 1 || unknown) || !listed && (len(l.Items) != 0 || !unknown) {
				t.Fatalf("list = %+v", l)
			}
		})
	}
}

// A session's folder whose git lookup failed may be in any repo, a GitHub
// clone too: the list says it is incomplete, and a worktree that could hide
// one of that repo's checkouts in its ignored files is held back. Once git
// answers, the list is looked at again within a minute and is whole.
func TestFailedResolveMakesTheListPartial(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.folders.set(workerProcs...)
	e.addWorker(t, "s1")
	beta := e.betaRepo(model.GitHubRepo("example-org/beta"))
	e.repos.fail = map[string]bool{beta: true}
	o := session("s2", model.StatusBusy, tNow)
	o.Folder = beta
	e.board.applySync(o)
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if !l.Partial || len(l.Items) != 0 || !slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldUnknown, Count: 1}) {
		t.Fatalf("unresolved: list = %+v", l)
	}
	// git answers.
	e.repos.fail = nil
	e.board.mu.Lock()
	e.board.startResolveLocked(beta)
	e.board.mu.Unlock()
	e.board.resolving.Wait()
	e.clock.Set(tNow.Add(leftoversEvery + leftoversSoonest))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.Partial || len(l.Items) != 1 {
		t.Fatalf("answered: list = %+v", l)
	}
}

// betaRepo makes repo beta known to git: its main checkout only, with
// origin remote (zero: none). A session in it puts it on the board.
func (e *leftoverEnv) betaRepo(remote model.ForgeRepo) string {
	beta := testHome + "/projects/beta"
	e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: remote})
	inv := model.RepoInventory{WorktreesListed: true, Worktrees: []model.Worktree{{Path: beta, Main: true, Branch: model.Of("main")}}, CommonDir: beta + "/.git"}
	if remote.Forge == model.ForgeGitHub {
		inv.Origin = remote
	}
	e.inv.inv[beta] = inv
	return beta
}

// A clone whose first git answer has not come yet has no card, and still
// makes the list incomplete: its checkouts could be anywhere. When git
// answers, the next look (a minute on) is whole.
func TestPendingFolderWithNoCardMakesTheListPartial(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.folders.set(workerProcs...)
	e.addWorker(t, "s1")
	beta := e.betaRepo(model.GitHubRepo("example-org/beta"))
	release := make(chan struct{})
	e.repos.mu.Lock()
	e.repos.hold = map[string]chan struct{}{beta: release}
	e.repos.mu.Unlock()
	o := session("s2", model.StatusBusy, tNow)
	o.Folder = beta
	e.board.Apply(o) // git is asked; the answer waits
	if cards := e.board.Snapshot().Cards; len(cards) != 1 {
		t.Fatalf("cards before the answer: %d", len(cards))
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tickCtx(context.Background()) // the look starts with beta pending
	close(release)
	e.board.resolving.Wait()
	l := list(t, e.board)
	if !l.Partial || len(l.Items) != 0 || !slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldUnknown, Count: 1}) {
		t.Fatalf("pending: list = %+v", l)
	}
	e.clock.Set(tNow.Add(leftoversEvery + leftoversSoonest))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.Partial || len(l.Items) != 1 {
		t.Fatalf("answered: list = %+v", l)
	}
}

// A clone that joins the board while a look runs is not in that look: the
// list it gives says it is incomplete, and the next one comes a minute on.
func TestRepoJoiningDuringALookMakesItPartial(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.folders.set(workerProcs...)
	e.addWorker(t, "s1")
	beta := e.betaRepo(model.GitHubRepo("example-org/beta"))
	e.inv.mu.Lock()
	e.inv.during = func() {
		o := session("s2", model.StatusBusy, tNow)
		o.Folder = beta
		e.board.Apply(o)
	}
	e.inv.mu.Unlock()
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); !l.Partial || len(l.Items) != 1 {
		t.Fatalf("joined during the look: list = %+v", l)
	}
	e.clock.Set(tNow.Add(leftoversEvery + leftoversSoonest))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.Partial || len(l.Items) != 1 {
		t.Fatalf("next look: list = %+v", l)
	}
}

// A check cut short (a worktree's status, or an ancestry question, out of
// time) holds that work back and makes the list incomplete; a commit that is
// not in the repo is an answer: held back, the list whole.
func TestCheckWithNoAnswerMakesTheListPartial(t *testing.T) {
	for name, c := range map[string]struct {
		tree, anc error
		partial   bool
	}{
		"status timed out":   {tree: fmt.Errorf("git: %w", context.DeadlineExceeded), partial: true},
		"status unreadable":  {tree: errors.New("cannot tell"), partial: true},
		"ancestry timed out": {anc: fmt.Errorf("git: %w", context.DeadlineExceeded), partial: true},
		"commit missing":     {anc: errors.New("exit status 128")},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			e.folders.set(workerProcs...)
			e.addWorker(t, "s1")
			if c.tree != nil {
				e.inv.treeErr = map[string]error{alphaWT: c.tree}
			}
			if c.anc != nil {
				inv := e.inv.inv[alpha]
				inv.Branches[1].Tip = tipOther // not the head: the scan asks git
				e.inv.inv[alpha] = inv
				e.inv.ancErr = c.anc
			}
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			e.board.tick()
			l := list(t, e.board)
			if l.Partial != c.partial || len(l.Items) != 0 || !slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldUnknown, Count: 1}) {
				t.Fatalf("list = %+v", l)
			}
		})
	}
}

// A repo on the board that is not on GitHub (on GitLab, or with no origin)
// is never looked at for leftovers, but its checkouts are read: one inside
// an ignored folder of alpha-wt holds alpha-wt back. When they cannot be
// listed, the list is incomplete and alpha-wt is held back too.
func TestCheckoutsOfReposNotOnGitHubHoldWorktrees(t *testing.T) {
	for name, remote := range map[string]model.ForgeRepo{
		"gitlab":    model.GitLabRepo("gitlab.example.com", "example-group/beta"),
		"no origin": {},
	} {
		t.Run(name, func(t *testing.T) {
			for _, listed := range []bool{true, false} {
				e := newLeftoverEnv(t, nil)
				e.folders.set(workerProcs...)
				e.addWorker(t, "s1")
				beta := e.betaRepo(remote)
				inv := e.inv.inv[beta]
				inv.Worktrees = append(inv.Worktrees, model.Worktree{Path: alphaWT + "/vendor/beta-wt", Branch: model.Of("x")})
				if !listed {
					inv = model.RepoInventory{}
					e.inv.fail = map[string]bool{beta: true}
				}
				e.inv.inv[beta] = inv
				o := session("s2", model.StatusBusy, tNow)
				o.Folder = beta
				e.board.applySync(o)
				e.clock.Set(tNow.Add(leftoversEvery))
				e.board.tick()
				e.board.tick()
				l := list(t, e.board)
				want := contract.HeldCount{Reason: contract.HeldNested, Count: 1}
				if !listed {
					want.Reason = contract.HeldUnknown
				}
				if len(l.Items) != 0 || !slices.Contains(l.Held, want) || l.Partial == listed {
					t.Fatalf("listed %v: list = %+v", listed, l)
				}
			}
		})
	}
}

// A repo only its checkouts count for, whose inventory listed them and then
// failed before it read origin (a partial clone, say): origin may name a
// forge now, so the list is incomplete. One that failed after reading origin
// (none) is complete (#188 review 1: 8).
func TestCheckoutsOnlyNeedTheOriginRead(t *testing.T) {
	for _, read := range []bool{false, true} {
		e := newLeftoverEnv(t, nil)
		beta := e.betaRepo(model.ForgeRepo{})
		inv := e.inv.inv[beta]
		inv.WorktreesListed, inv.OriginRead = true, read
		e.inv.inv[beta] = inv
		e.inv.fail = map[string]bool{beta: true}
		o := session("s2", model.StatusBusy, tNow)
		o.Folder = beta
		e.board.applySync(o)
		e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
		e.board.tick()
		e.board.tick()
		if l := list(t, e.board); l.Partial == read {
			t.Fatalf("origin read %v: list = %+v", read, l)
		}
	}
}

// A repo whose origin git read as none, and finds on GitHub when it lists the
// checkouts, changed between the two: the list is incomplete.
// The same when origin has several addresses now, one on GitHub, and when a
// read after the origin's (the stashes) failed.
func TestRepoMovedToGitHubMakesTheListPartial(t *testing.T) {
	for name, c := range map[string]struct {
		origin       model.ForgeRepo
		unclear, bad bool
	}{
		"github":              {origin: model.GitHubRepo("example-org/beta")},
		"several addresses":   {unclear: true},
		"github, then failed": {origin: model.GitHubRepo("example-org/beta"), bad: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			beta := e.betaRepo(model.ForgeRepo{})
			inv := e.inv.inv[beta]
			inv.Origin, inv.OriginUnclear = c.origin, c.unclear
			e.inv.inv[beta] = inv
			if c.bad {
				e.inv.fail = map[string]bool{beta: true}
			}
			o := session("s2", model.StatusBusy, tNow)
			o.Folder = beta
			e.board.applySync(o)
			e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
			e.board.tick()
			e.board.tick()
			if l := list(t, e.board); !l.Partial {
				t.Fatalf("list = %+v", l)
			}
		})
	}
}

// A board that empties after a look is not due for another until it changes.
func TestEmptiedBoardIsNotDueAgain(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	s := session("s3", model.StatusBusy, tNow)
	e.board.applySync(s)
	e.board.tick()
	e.board.tick()
	s.Ended = true
	e.board.applySync(s)
	e.clock.Set(tNow.Add(leftoversSoonest))
	e.board.tick()
	e.board.mu.Lock()
	due := e.board.leftoversDueLocked(tNow.Add(2 * leftoversSoonest))
	e.board.mu.Unlock()
	if due {
		t.Fatal("an empty board is due again")
	}
}

// Two folders of one repo that git answered about differently (its origin
// changed between the answers): the repo is not looked at, and the list
// says it is incomplete.
func TestFoldersDisagreeingAboutARepoMakeItUnclear(t *testing.T) {
	for _, noOrigin := range []string{alpha, alphaWT} {
		t.Run(filepath.Base(noOrigin), func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			e.folders.set(workerProcs...)
			if noOrigin == alpha {
				e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main")})
			} else {
				e.repos.set(alphaWT, model.Repo{Root: alphaWT, MainRoot: alpha, Branch: model.Of("feat")})
			}
			e.board.applySync(session("s3", model.StatusBusy, tNow))
			e.addWorker(t, "s1")
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			e.board.tick()
			if l := list(t, e.board); !l.Partial || len(l.Items) != 0 {
				t.Fatalf("list = %+v", l)
			}
		})
	}
}

// A look whose own time ran out says the list is incomplete, whatever it
// found.
func TestLookOutOfTimeIsPartial(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.folders.set(workerProcs...)
	e.addWorker(t, "s1")
	b := e.board
	b.mu.Lock()
	repos, sessions, live, _ := b.leftoverInputsLocked()
	b.mu.Unlock()
	if l := b.lookForLeftovers(context.Background(), repos, sessions, live, false, nil); l.Partial || len(l.Items) != 1 {
		t.Fatalf("in time: %+v", l)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if l := b.lookForLeftovers(ctx, repos, sessions, live, false, nil); !l.Partial {
		t.Fatalf("out of time: %+v", l)
	}
}

// The only GitHub project on the board has two origin addresses: it is not
// looked at, and the list says it is incomplete, so the sheet can be opened
// and says so.
func TestUnclearOriginMakesTheListPartial(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main"), OriginUnclear: true})
	inv := e.inv.inv[alpha]
	inv.Origin = model.ForgeRepo{} // as the inventory reads it too
	e.inv.inv[alpha] = inv
	e.board.applySync(session("s3", model.StatusBusy, tNow))
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if l.State != contract.LeftoversReady || len(l.Items) != 0 || !l.Partial {
		t.Fatalf("list = %+v", l)
	}
	if s := e.board.Snapshot(); !s.Leftovers.Partial {
		t.Fatalf("summary = %+v", s.Leftovers)
	}
}

func TestWorktreeHoldingAnotherReposCheckout(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	beta := alphaWT + "/vendor/beta"
	e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: model.GitHubRepo("example-org/beta")})
	o := session("s2", model.StatusBusy, tNow)
	o.Folder = beta
	e.board.applySync(o)
	e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 0 || !slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldNested, Count: 1}) {
		t.Fatalf("list = %+v", l)
	}
}

// newGitLabLeftoverEnv is newLeftoverEnv with alpha on GitLab (glHost,
// under GitLab's subfolder sub when it is set, its origin an ssh address)
// and merge request !5 merged two days ago; GitHub off, so only GitLab's
// evidence can list anything.
func newGitLabLeftoverEnv(t *testing.T, sub string) (*leftoverEnv, *fakeGitLab) {
	t.Helper()
	e := newLeftoverEnv(t, nil)
	web := glPath
	if sub != "" {
		web = sub + "/" + glPath
	}
	origin := model.GitLabRepo(glHost, glPath) // as git names it: ssh, no subfolder
	repo := model.GitLabRepo(glHost, web)      // as GitLab's addresses carry it
	gl := &fakeGitLab{known: map[string]error{glHost: nil}, probe: glOK, subs: map[string]string{glHost: sub}}
	e.board = newBoard(t, Options{Repos: e.repos, PRs: e.prs, GitLab: gl, Inventory: e.inv, Folders: e.folders, State: e.state,
		Now: e.clock.Now, StaleAfter: 20 * time.Minute})
	e.board.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOff}, glOK})
	inv := e.inv.inv[alpha]
	inv.Origin, inv.OriginBare = origin, true
	e.inv.inv[alpha] = inv
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main"), Remote: origin, RemoteBare: true})
	e.repos.set(alphaWT, model.Repo{Root: alphaWT, MainRoot: alpha, Branch: model.Of("feat"), Remote: origin, RemoteBare: true})
	mr := e.prs.prs[0]
	mr.Repo, mr.URL = repo, model.ChangeRequestURL(repo, 5)
	gl.prs = []model.PullRequest{mr}
	e.prs.prs = nil
	return e, gl
}

// addGitLabWorker is addWorker with merge request !5 of repo.
func (e *leftoverEnv) addGitLabWorker(t *testing.T, id string, repo model.ForgeRepo) {
	t.Helper()
	s := session(id, model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder, s.PID = alphaWT, workerPID
	s.CreatedPRs = []model.PRRef{{Repo: repo, Number: 5}}
	e.board.applySync(s)
	e.board.tick()
	if err := e.board.MarkSeen(mustCardID(t, "claude", id)); err != nil {
		t.Fatal(err)
	}
}

// A GitLab repo is in Leftovers on GitLab's own evidence, with GitHub off:
// asked of GitLab, with the project as its addresses carry it (a subfolder
// in front of an ssh origin's path), never of GitHub; the item is the merge
// request, and every part is offered as for GitHub.
func TestLeftoversOnGitLab(t *testing.T) {
	for _, sub := range []string{"", "gitlab"} {
		t.Run("subfolder "+sub, func(t *testing.T) {
			e, gl := newGitLabLeftoverEnv(t, sub)
			repo := gl.prs[0].Repo
			e.folders.set(workerProcs...)
			e.addGitLabWorker(t, "s1", repo)
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			e.board.tick()

			l := list(t, e.board)
			if l.State != contract.LeftoversReady || l.Partial || len(l.Items) != 1 {
				t.Fatalf("list = %+v", l)
			}
			it := l.Items[0]
			if it.PullRequest.Forge != contract.ForgeGitLab || it.PullRequest.Host != glHost || it.PullRequest.Repo != repo.Path ||
				it.PullRequest.Number != 5 || it.PullRequest.URL != model.ChangeRequestURL(repo, 5) || !it.OwnSession {
				t.Fatalf("item = %+v", it)
			}
			if len(it.Parts) != 4 || it.Parts[3].Kind != contract.LeftoverRemoteBranch {
				t.Fatalf("parts = %+v", it.Parts)
			}
			gl.mu.Lock()
			calls := slices.Clone(gl.calls)
			gl.mu.Unlock()
			asked := false
			for _, c := range calls {
				if c.evidence {
					asked = true
					if c.repo != repo.Key() || !slices.Contains(c.branches, "feat") {
						t.Errorf("evidence asked %+v, want %s", c, repo.Key())
					}
				}
			}
			if !asked {
				t.Fatalf("GitLab never asked for evidence: %+v", calls)
			}
			for _, c := range e.prs.calls {
				if c.evidence {
					t.Errorf("GitHub asked for evidence: %+v", c)
				}
			}
		})
	}
}

// A GitLab fork's branch on GitLab may still feed an open merge request into
// the project it was forked from, which GitLab does not list with the
// fork's: the merged work is listed without its branch there, and the list
// is partial (#188 review 1: 3).
func TestLeftoversWithholdAForksBranches(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	gl.withheld = true
	repo := gl.prs[0].Repo
	e.folders.set(workerProcs...)
	e.addGitLabWorker(t, "s1", repo)
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if l.State != contract.LeftoversReady || !l.Partial || len(l.Items) != 1 {
		t.Fatalf("list = %+v", l)
	}
	for _, p := range l.Items[0].Parts {
		if p.Kind == contract.LeftoverRemoteBranch {
			t.Fatalf("parts = %+v", l.Items[0].Parts)
		}
	}
	if len(l.Items[0].Parts) != 3 {
		t.Fatalf("the clone's own parts withheld too: %+v", l.Items[0].Parts)
	}
}

// Leftovers take a GitLab repo only on a host glab is logged in to: on any
// other the repo is not looked at, and a session whose merge request is
// there is no leftover. With GitHub off and GitLab off nothing is looked at.
func TestLeftoversGitLabOnlyWhereLookupsGo(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	gl.setHost(glHost, errFakeNotLoggedIn)
	e.folders.set(workerProcs...)
	e.addGitLabWorker(t, "s1", gl.prs[0].Repo)
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversReady || len(l.Items) != 0 || len(l.Held) != 0 {
		t.Fatalf("list = %+v", l)
	}
	for _, c := range gl.calls {
		if c.evidence {
			t.Fatalf("evidence asked of a host glab is not logged in to: %+v", c)
		}
	}

	e, _ = newGitLabLeftoverEnv(t, "")
	e.board.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOff},
		{Kind: source.KindGitLab, State: source.StateOff}})
	e.board.tick()
	if l := list(t, e.board); l.State != contract.LeftoversOff {
		t.Fatalf("both forges off: %+v", l.State)
	}
}

// A session whose merge request is on GitLab is no leftover while GitLab
// gives no evidence, even with GitHub on and the repo on GitHub.
func TestLeftoverSessionNeedsEvidenceForEveryChange(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.folders.set(workerProcs...)
	s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder, s.PID = alphaWT, workerPID
	s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}, {Repo: model.GitLabRepo(glHost, glPath), Number: 7}}
	e.board.applySync(s)
	e.board.tick()
	if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
		t.Fatal(err)
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	for _, it := range l.Items {
		for _, p := range it.Parts {
			if p.Kind == contract.LeftoverSession {
				t.Fatalf("a session with a change on a forge without evidence is listed: %+v", it)
			}
		}
	}
}

// A merge request found only by its branch (no session ever named it) is in
// Leftovers, and its host is in the snapshot's gitlabHosts: the page links a
// GitLab address only on a host listed there, so without it the row's link
// would not show.
func TestLeftoversGitLabHostIsLinkable(t *testing.T) {
	// The listed entry names the subfolder GitLab sits under, for the page to
	// bind a link to it.
	for _, sub := range []string{"", "gitlab", "apps/gitlab"} {
		t.Run("sub="+sub, func(t *testing.T) {
			e, gl := newGitLabLeftoverEnv(t, sub)
			other := session("s2", model.StatusBusy, tNow)
			e.board.applySync(other) // keeps alpha on the board; no session names !5
			e.board.tick()
			e.board.tick()
			l := list(t, e.board)
			if len(l.Items) != 1 || l.Items[0].PullRequest.Host != glHost {
				t.Fatalf("list = %+v (calls %+v)", l, gl.calls)
			}
			want := glHost
			if sub != "" {
				want += "/" + sub
			}
			if hosts := e.board.Snapshot().GitLabHosts; !slices.Equal(hosts, []string{want}) {
				t.Fatalf("gitlabHosts %v, want [%s]", hosts, want)
			}
		})
	}
}

// A GitLab repo on a host glab is not logged in to is not looked at, even
// while a session keeps the repo on the board and GitLab as a whole gives
// evidence: nothing is asked of that host and nothing is listed.
func TestLeftoversNoLookAtAGitLabHostWithoutLogin(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	gl.setHost(glHost, errFakeNotLoggedIn)
	e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
	e.board.tick()
	e.board.tick()
	// Not clean: the only clone was not checked.
	if l := list(t, e.board); l.State != contract.LeftoversReady || len(l.Items) != 0 || !l.Partial {
		t.Fatalf("list = %+v", l)
	}
	if n := evidenceCalls(gl); n != 0 {
		t.Fatalf("evidence asked of a host glab is not logged in to: %d calls", n)
	}
}

// While glab has not answered about a GitLab clone's host, the look waits
// and the list says not everything was checked; no evidence is asked for.
func TestLeftoversWaitForTheHostCheck(t *testing.T) {
	// No list yet, or an earlier one that said everything was checked; glab
	// has not answered about the host yet.
	for _, before := range []contract.Leftovers{{}, {State: contract.LeftoversReady, Items: []contract.Leftover{}, Held: []contract.HeldCount{}}} {
		e, gl := newGitLabLeftoverEnv(t, "")
		e.board.applySync(session("s2", model.StatusBusy, tNow))
		b := e.board
		b.mu.Lock()
		b.leftovers = before
		b.startLeftoversLocked(context.Background(), b.now())
		busy, at, l := b.leftoverBusy, b.leftoverAt, b.leftovers
		b.mu.Unlock()
		if busy || !at.IsZero() || !l.Partial || len(l.Items) != 0 || l.State != contract.LeftoversReady {
			t.Fatalf("look started or clean while the host is unanswered: busy=%v at=%v list=%+v", busy, at, l)
		}
		if n := evidenceCalls(gl); n != 0 {
			t.Fatalf("%d evidence calls before the host's answer", n)
		}
	}
}

// evidenceCalls counts the evidence calls gl got.
func evidenceCalls(gl *fakeGitLab) int {
	gl.mu.Lock()
	defer gl.mu.Unlock()
	n := 0
	for _, c := range gl.calls {
		if c.evidence {
			n++
		}
	}
	return n
}

// A definite no about a GitLab host takes its Leftovers rows away at once,
// with the host's place in gitlabHosts, and holds for the same host name on
// another web port: glab keeps one login per host name.
func TestLeftoversGoWithTheLogin(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 1 {
		t.Fatalf("list = %+v", l)
	}
	gl.setHost(glHost, errFakeNotLoggedIn)
	b := e.board
	b.mu.Lock()
	b.glHosts[glHost+":8443"] = hostDecision{at: b.now(), ok: true}
	b.noteHostLocked(glHost, errFakeNotLoggedIn)
	port := b.glHosts[glHost+":8443"]
	b.mu.Unlock()
	if port.ok {
		t.Error("the same host name on a web port is still asked")
	}
	if l := list(t, b); len(l.Items) != 0 {
		t.Fatalf("after the logout: %+v", l)
	}
	b.tick()
	if hosts := b.Snapshot().GitLabHosts; len(hosts) != 0 {
		t.Fatalf("gitlabHosts %v", hosts)
	}
}

// A lost login that the look's own evidence call finds counts as a lookup's
// does: the host is no longer asked, and nothing from it is listed.
func TestLeftoversLogoutFoundByEvidence(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	gl.mu.Lock()
	gl.evErr = errFakeNotLoggedIn
	gl.mu.Unlock()
	e.board.applySync(session("s2", model.StatusBusy, tNow))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 0 || !l.Partial {
		t.Fatalf("list = %+v", l)
	}
	e.board.mu.Lock()
	d := e.board.glHosts[glHost]
	e.board.mu.Unlock()
	if d.ok || d.why == nil {
		t.Fatalf("host decision %+v", d)
	}
}

// A token GitLab refused, or another account, found by the look's own
// evidence call counts as the issue lister's answer does: the host's stamp
// moves and its login is checked again at once (a refusal also holds the
// name), and nothing from it is listed.
func TestLeftoversRefusalFoundByEvidence(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		held bool
	}{
		"token refused":   {fmt.Errorf("gitlab: refused: %w", source.ErrTokenRefused), true},
		"another account": {fmt.Errorf("gitlab: changed: %w", source.ErrLoginChanged), false},
	} {
		e, gl := newGitLabLeftoverEnv(t, "")
		gl.mu.Lock()
		gl.evErr = c.err
		gl.mu.Unlock()
		e.board.applySync(session("s2", model.StatusBusy, tNow))
		e.board.tick()
		e.board.mu.Lock()
		before := e.board.hostStampLocked(glHost)
		e.board.mu.Unlock()
		// The check again gets no answer, so it keeps the hold (a yes would
		// lift it: noteHostLocked).
		gl.setHost(glHost, errors.New("fake: no answer"))
		asked, _, _ := gl.counts()
		e.board.tick()
		if l := list(t, e.board); len(l.Items) != 0 || !l.Partial {
			t.Fatalf("%s: list = %+v", name, l)
		}
		// The look's answer may come before or after the tick's own refresh
		// starts the due checks; the refresh it asks for (kickRefresh, as Run
		// runs it) starts the check at once either way. The clock has not
		// moved since the first tick asked about the host: only the refusal
		// makes it due again (hostEvery).
		n := e.board.decided()
		e.board.refreshForges(context.Background(), false)
		e.board.settle(n)
		checks, _, _ := gl.counts()
		e.board.mu.Lock()
		moved := e.board.hostStampLocked(glHost) != before
		_, held := e.board.issuesHold[model.GitLabHostname(glHost)]
		e.board.mu.Unlock()
		if !moved || held != c.held || checks != asked+1 {
			t.Errorf("%s: stamp moved %v, held %v, checks again %d", name, moved, held, checks-asked)
		}
	}
}

// A look that was under way when glab's login went (even one back since)
// publishes nothing it found on that host.
func TestLeftoversLogoutDuringALook(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	b := e.board
	gl.mu.Lock()
	gl.evGate = func() {
		b.mu.Lock()
		b.noteHostLocked(glHost, errFakeNotLoggedIn)
		b.noteHostLocked(glHost, nil)
		b.mu.Unlock()
	}
	gl.mu.Unlock()
	b.applySync(session("s2", model.StatusBusy, tNow))
	b.tick()
	b.tick()
	if evidenceCalls(gl) == 0 {
		t.Fatal("no look was made")
	}
	if l := list(t, b); len(l.Items) != 0 {
		t.Fatalf("list = %+v", l)
	}
}

// A look's "not logged in" is older than a decision made about the host since
// it started: it changes nothing (the rows it found there are dropped all the
// same, TestLeftoversLogoutDuringALook).
func TestLeftoversOlderLogoutDoesNotOverrideANewerDecision(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	b := e.board
	gl.mu.Lock()
	gl.evErr = errFakeNotLoggedIn
	gl.evGate = func() {
		b.mu.Lock()
		b.noteHostLocked(glHost, errFakeNotLoggedIn)
		b.noteHostLocked(glHost, nil) // logged in again, a newer decision
		b.mu.Unlock()
	}
	gl.mu.Unlock()
	b.applySync(session("s2", model.StatusBusy, tNow))
	b.tick()
	b.tick()
	if evidenceCalls(gl) == 0 {
		t.Fatal("no look was made")
	}
	b.mu.Lock()
	d := b.glHosts[glHost]
	b.mu.Unlock()
	if !d.ok {
		t.Fatalf("the newer yes was overridden: %+v", d)
	}
}

// A look that was under way when the board forgot its yes for the host (no
// logout was seen, no stamp moved) does not publish what it found there
// either: the page lists no host without a yes. A host with no decision is
// due at once, so the tick's own refresh may check it again while the look
// runs; that check gets no answer here, so the host has no yes when the look
// publishes whichever comes first. (A yes given meanwhile, with the stamp
// unchanged, is the same login's: its rows may show. The board itself only
// drops decisions with the stamp moved: noteHostLocked's bound.)
func TestLeftoversHostDecisionDroppedDuringALook(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	b := e.board
	gl.mu.Lock()
	gl.evGate = func() {
		gl.setHost(glHost, errors.New("fake: no answer"))
		b.mu.Lock()
		delete(b.glHosts, glHost)
		b.mu.Unlock()
	}
	gl.mu.Unlock()
	b.applySync(session("s2", model.StatusBusy, tNow))
	b.tick()
	b.tick()
	if evidenceCalls(gl) == 0 {
		t.Fatal("no look was made")
	}
	if l := list(t, b); len(l.Items) != 0 {
		t.Fatalf("list = %+v", l)
	}
}

// Under a GitLab subfolder an origin switched between ssh and https names
// another project with the same path: nothing is asked or listed, and the
// list says it is incomplete.
func TestLeftoversNothingWhenTheTransportChanged(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "gitlab")
	inv := e.inv.inv[alpha]
	inv.OriginBare = false // now https://host/gitlab-less path: project example-org/... at the root
	e.inv.inv[alpha] = inv
	e.folders.set(workerProcs...)
	e.addGitLabWorker(t, "s1", gl.prs[0].Repo)
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 0 || !l.Partial {
		t.Fatalf("list = %+v", l)
	}
	if n := evidenceCalls(gl); n != 0 {
		t.Fatalf("%d evidence calls", n)
	}
}

// A GitHub clone's worktree inside a GitLab cleanup candidate holds it
// back, also while GitHub gives no evidence: its checkouts are read all the
// same. A folder in no repo holds nothing.
func TestWorktreeHoldingACheckoutOfARepoWithoutEvidence(t *testing.T) {
	e, _ := newGitLabLeftoverEnv(t, "") // GitHub off
	beta, betaWT := testHome+"/projects/beta", alphaWT+"/vendor/beta-wt"
	e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: model.GitHubRepo("example-org/beta")})
	e.inv.inv[beta] = model.RepoInventory{Worktrees: []model.Worktree{{Path: beta, Main: true, Branch: model.Of("main")}, {Path: betaWT, Branch: model.Of("x")}},
		Origin: model.GitHubRepo("example-org/beta")}
	o := session("s2", model.StatusBusy, tNow)
	o.Folder = beta
	e.board.applySync(o)
	e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 0 || !slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldNested, Count: 1}) || l.Partial {
		t.Fatalf("list = %+v", l)
	}

	// The same board with beta's folder in no repo: alpha's worktree is
	// listed, and the list is complete.
	e, _ = newGitLabLeftoverEnv(t, "")
	o.Folder = testHome + "/notes"
	e.board.applySync(o)
	e.board.applySync(session("s3", model.StatusBusy, tNow))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); len(l.Items) != 1 || l.Partial {
		t.Fatalf("no repo: %+v", l)
	}
}

// A repo with no evidence (GitHub switched off) whose checkouts could not be
// read may hold a worktree of another repo's: the list says it is
// incomplete, and a candidate worktree with ignored files (where such a
// checkout could sit unseen) is held back. Once the repo's checkouts were
// all listed, nothing of it is missing: nothing from it is offered anyway
// (as #163 rules it).
func TestUnreadableRepoWithoutEvidenceMakesTheListPartial(t *testing.T) {
	for _, listed := range []bool{false, true} {
		e, _ := newGitLabLeftoverEnv(t, "") // GitHub off
		beta := testHome + "/projects/beta"
		e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: model.GitHubRepo("example-org/beta")})
		e.inv.inv[beta] = model.RepoInventory{Worktrees: []model.Worktree{{Path: beta, Main: true, Branch: model.Of("main")}},
			Origin: model.GitHubRepo("example-org/beta"), WorktreesListed: listed, OriginRead: listed}
		e.inv.fail = map[string]bool{beta: true}
		o := session("s2", model.StatusBusy, tNow)
		o.Folder = beta
		e.board.applySync(o)
		e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
		e.board.tick()
		e.board.tick()
		l := list(t, e.board)
		if l.Partial == listed {
			t.Fatalf("listed=%v: list = %+v", listed, l)
		}
		withheld := len(l.Items) == 0 && slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldUnknown, Count: 1})
		if withheld == listed {
			t.Fatalf("listed=%v: alpha's worktree withheld=%v: %+v", listed, withheld, l)
		}
	}
}

// A GitLab repo whose origin has several addresses is not looked at: no
// evidence is asked, and the list says it is incomplete.
// So is one named by a plain http address, which keeps its name for the
// board's lookups (gitsrc: OriginUnclear with Remote set), on a host glab
// is logged in to.
func TestUnclearGitLabOriginAsksNothing(t *testing.T) {
	for _, named := range []bool{false, true} {
		e, gl := newGitLabLeftoverEnv(t, "")
		inv := e.inv.inv[alpha]
		repo := model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main"), OriginUnclear: true}
		if named {
			repo.Remote = inv.Origin
		} else {
			inv.Origin, inv.OriginBare = model.ForgeRepo{}, false
		}
		e.repos.set(alpha, repo)
		e.inv.inv[alpha] = inv
		e.board.applySync(session("s3", model.StatusBusy, tNow))
		e.board.tick()
		e.board.tick()
		if l := list(t, e.board); len(l.Items) != 0 || !l.Partial {
			t.Fatalf("named=%v: list = %+v", named, l)
		}
		if n := evidenceCalls(gl); n != 0 {
			t.Fatalf("named=%v: %d evidence calls", named, n)
		}
	}
}

// A finished GitLab session in its repo's clean main checkout, its feature
// branch gone, is offered for closing when its merge request (from the
// numbered lookup) says it merged into the default branch, as the GitLab
// source gives it (TestSourceLookupGivesTheTarget); without that it is held
// back as unknown.
func TestGitLabSessionInACleanMainCheckout(t *testing.T) {
	for _, withBase := range []bool{true, false} {
		e, gl := newGitLabLeftoverEnv(t, "")
		e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
			Head: "refs/heads/main", Tip: tipOther}
		inv := e.inv.inv[alpha]
		inv.Worktrees, inv.Branches = inv.Worktrees[:1], inv.Branches[:1] // the feature branch and its worktree are gone
		e.inv.inv[alpha] = inv
		gl.mu.Lock()
		gl.prs[0].BaseBranch, gl.prs[0].BaseIsDefault = "main", true
		if !withBase {
			gl.prs[0].BaseBranch, gl.prs[0].BaseIsDefault = "", false
		}
		gl.mu.Unlock()
		s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
		s.Folder = alpha
		s.CreatedPRs = []model.PRRef{{Repo: gl.prs[0].Repo, Number: 5}}
		e.board.applySync(s)
		e.board.tick()
		if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
			t.Fatal(err)
		}
		e.clock.Set(tNow.Add(leftoversEvery))
		e.board.tick()
		e.board.tick()
		l := list(t, e.board)
		listed := len(l.Items) == 1 && len(l.Items[0].Parts) == 1 && l.Items[0].Parts[0].Kind == contract.LeftoverSession
		if listed != withBase || !withBase && !slices.Contains(l.Held, contract.HeldCount{Reason: contract.HeldUnknown, Count: 1}) {
			t.Fatalf("with the base %v: %+v", withBase, l)
		}
	}
}

// A GitLab session's merged merge request kept from an earlier lookup is no
// evidence while its project was found gone since, its lookup waits for the
// provider's renewed yes, or its host's login waits for a check (a refused
// token, an unanswered check): the session is not listed, and the list is
// partial (#188 review 1: 5).
func TestGitLabSessionNeedsCurrentEvidence(t *testing.T) {
	for _, c := range []string{"current", "gone", "pending", "check due", "check unanswered"} {
		e, gl := newGitLabLeftoverEnv(t, "")
		e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
			Head: "refs/heads/main", Tip: tipOther}
		inv := e.inv.inv[alpha]
		inv.Worktrees, inv.Branches = inv.Worktrees[:1], inv.Branches[:1]
		e.inv.inv[alpha] = inv
		gl.mu.Lock()
		gl.prs[0].BaseBranch, gl.prs[0].BaseIsDefault = "main", true
		gl.mu.Unlock()
		repo := gl.prs[0].Repo
		s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
		s.Folder = alpha
		s.CreatedPRs = []model.PRRef{{Repo: repo, Number: 5}}
		e.board.applySync(s)
		e.board.tick()
		if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
			t.Fatal(err)
		}
		e.clock.Set(tNow.Add(leftoversEvery))
		b := e.board
		b.mu.Lock()
		if _, ok := b.prs[model.PRRef{Repo: repo, Number: 5}]; !ok {
			b.mu.Unlock()
			t.Fatalf("%s: never looked up", c)
		}
		d := b.glHosts[glHost]
		switch c {
		case "gone":
			b.goneRepos[repo] = true
		case "pending":
			b.pending[repo] = true
		case "check due":
			d.at = time.Time{}
		case "check unanswered":
			d.unanswered = true
		}
		b.glHosts[glHost] = d
		// What the next look starts from (its own check of the host, once due,
		// may still be under way then).
		_, sessions, _, unchecked := b.leftoverInputsLocked()
		b.mu.Unlock()
		if want := c == "current"; (len(sessions) == 1) != want || unchecked == want {
			t.Errorf("%s: %d sessions, unchecked %v", c, len(sessions), unchecked)
		}
	}
}

// What the board keeps about a GitLab session's merge request can stop
// being evidence while a look runs (a numbered lookup finds the project
// gone, or the login waits for a check) without moving the host's stamp:
// the look does not publish the session's row, and the list is partial. One
// already published asks for the next look within a minute, as a login
// event does (#188 final check: 4).
func TestGitLabSessionEvidenceLostMeanwhile(t *testing.T) {
	for _, c := range []string{"current", "gone", "pending", "check due", "check unanswered"} {
		for _, published := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, published %v", c, published), func(t *testing.T) {
				e, gl := newGitLabLeftoverEnv(t, "")
				e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
					Head: "refs/heads/main", Tip: tipOther}
				inv := e.inv.inv[alpha]
				inv.Worktrees, inv.Branches = inv.Worktrees[:1], inv.Branches[:1]
				e.inv.inv[alpha] = inv
				gl.mu.Lock()
				gl.prs[0].BaseBranch, gl.prs[0].BaseIsDefault = "main", true
				gl.mu.Unlock()
				repo := gl.prs[0].Repo
				s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
				s.Folder = alpha
				s.CreatedPRs = []model.PRRef{{Repo: repo, Number: 5}}
				b := e.board
				b.applySync(s)
				b.tick()
				if err := b.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
					t.Fatal(err)
				}
				lose := func() {
					b.mu.Lock()
					defer b.mu.Unlock()
					d := b.glHosts[glHost]
					switch c {
					case "gone":
						b.goneRepos[repo] = true
					case "pending":
						b.pending[repo] = true
					case "check due":
						d.at = time.Time{}
					case "check unanswered":
						d.unanswered = true
					}
					b.glHosts[glHost] = d
				}
				if !published {
					e.inv.mu.Lock()
					e.inv.during = lose // a lookup's answer while the look runs
					e.inv.mu.Unlock()
				}
				// The look alone, not the rest of a tick: a host check or a
				// lookup of the tick may give back meanwhile what lose took.
				e.clock.Set(tNow.Add(leftoversEvery))
				b.mu.Lock()
				b.startLeftoversLocked(context.Background(), b.now())
				b.mu.Unlock()
				b.resolving.Wait()
				l := list(t, b)
				if want := c == "current" || published; (len(l.Items) == 1) != want || l.Partial == want {
					t.Fatalf("look: %+v", l)
				}
				if !published {
					return
				}
				lose()
				b.mu.Lock()
				due := b.leftoversDueLocked(b.leftoverAt.Add(leftoversSoonest))
				b.mu.Unlock()
				if due != (c != "current") {
					t.Fatalf("next look due within a minute: %v", due)
				}
			})
		}
	}
}

// A session whose evidence includes a GitLab site, and also another site (a
// GitHub pull request, or a checkout of a GitHub repo it sits in), could show
// on a row of that other site, which a logout of the GitLab site does not
// purge: it is not listed, and the list is partial (#188 final check: 3).
func TestSessionOfTwoSitesIsNotChecked(t *testing.T) {
	for _, c := range []string{"gitlab only", "github and gitlab", "gitlab in a github checkout"} {
		e, gl := newGitLabLeftoverEnv(t, "")
		e.board.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOK}, glOK})
		e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git",
			Head: "refs/heads/main", Tip: tipOther}
		inv := e.inv.inv[alpha]
		inv.Worktrees, inv.Branches = inv.Worktrees[:1], inv.Branches[:1]
		e.inv.inv[alpha] = inv
		gl.mu.Lock()
		gl.prs[0].BaseBranch, gl.prs[0].BaseIsDefault = "main", true
		gl.mu.Unlock()
		repo := gl.prs[0].Repo
		gh := model.GitHubRepo("example/beta")
		s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
		s.Folder = alpha
		s.CreatedPRs = []model.PRRef{{Repo: repo, Number: 5}}
		switch c {
		case "github and gitlab":
			s.CreatedPRs = append(s.CreatedPRs, model.PRRef{Repo: gh, Number: 7})
		case "gitlab in a github checkout":
			s.Folder = e.betaRepo(gh)
			e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha's clone on the board
		}
		e.board.applySync(s)
		e.board.tick()
		if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
			t.Fatal(err)
		}
		e.clock.Set(tNow.Add(leftoversEvery))
		b := e.board
		b.mu.Lock()
		pr := b.prs[model.PRRef{Repo: repo, Number: 5}]
		if pr.Repo != repo {
			b.mu.Unlock()
			t.Fatalf("%s: never looked up", c)
		}
		pr.Repo, pr.Number, pr.URL = gh, 7, model.ChangeRequestURL(gh, 7)
		b.prs[model.PRRef{Repo: gh, Number: 7}] = pr
		_, sessions, _, unchecked := b.leftoverInputsLocked()
		b.mu.Unlock()
		if want := c == "gitlab only"; (len(sessions) == 1) != want || unchecked == want {
			t.Errorf("%s: %d sessions, unchecked %v", c, len(sessions), unchecked)
		}
	}
}

// A session's merged merge request on a host the board has no decision for
// (kept in b.prs, never looked up) is no proof, though the clone's own host
// gives evidence: the gate on the ref's own host decides, not the clone's.
func TestLeftoverSessionOfAnotherHostNeedsThatHostsDecision(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	e.folders.set(workerProcs...)
	other := model.GitLabRepo("other.example.com", glPath)
	e.addGitLabWorker(t, "s1", other)
	merged := gl.prs[0]
	merged.Repo, merged.URL = other, model.ChangeRequestURL(other, 5)
	b := e.board
	b.mu.Lock()
	b.prs[model.PRRef{Repo: other, Number: 5}] = merged
	b.mu.Unlock()
	e.clock.Set(tNow.Add(leftoversEvery))
	b.tick()
	b.tick()
	// The worker stays what it was: a session in use, never a leftover.
	if l := list(t, b); len(l.Items) != 0 || !slices.Equal(l.Held, []contract.HeldCount{{Reason: contract.HeldInUse, Count: 1}}) {
		t.Fatalf("list = %+v", l)
	}
}

// A session whose merged merge request is on a GitLab site no clone on the
// board is asked about: the list has no generation for that site, so the
// page could not drop its row when that login changes. It is no leftover
// (its worktree is in use), nothing of that site is served, and the list is
// partial (#188 review 1: 4).
func TestLeftoverSessionOnASiteWithoutAClone(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	// The worker's processes have moved out of its worktree: only its
	// folder, as a session's that is no leftover, holds the worktree.
	var procs []model.Proc
	for _, p := range workerProcs {
		p.Cwd = "/elsewhere"
		procs = append(procs, p)
	}
	e.folders.set(procs...)
	const otherHost = "other.example.com"
	other := model.GitLabRepo(otherHost, glPath)
	gl.setHost(otherHost, nil)
	merged := gl.prs[0]
	merged.Repo, merged.URL, merged.Title = other, model.ChangeRequestURL(other, 5), "Other site's title"
	gl.mu.Lock()
	gl.prs = append(gl.prs, merged)
	gl.mu.Unlock()
	e.addGitLabWorker(t, "s1", other)
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	e.board.tick()
	b := e.board
	b.mu.Lock()
	_, decided := b.prs[model.PRRef{Repo: other, Number: 5}]
	b.mu.Unlock()
	if !decided {
		t.Fatal("the other site's merge request was never looked up")
	}
	l := list(t, b)
	if !l.Partial {
		t.Fatalf("list = %+v", l)
	}
	for _, it := range l.Items {
		if it.PullRequest.Host == otherHost || it.PullRequest.Title == merged.Title {
			t.Fatalf("the other site's row: %+v", it)
		}
		for _, p := range it.Parts {
			if p.Kind == contract.LeftoverSession || p.Kind == contract.LeftoverWorktree {
				t.Fatalf("the session or its worktree listed: %+v", it)
			}
		}
	}
}

// A session's merged GitLab merge request that the board still keeps while
// its host has no decision (the bounded host list was cleared, and the check
// since got no answer) is no proof: the session is no leftover, not even one
// held back.
func TestLeftoverSessionNeedsAHostDecision(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	e.folders.set(workerProcs...)
	e.addGitLabWorker(t, "s1", gl.prs[0].Repo)
	ref := model.PRRef{Repo: gl.prs[0].Repo, Number: 5}
	gl.setHost(glHost, errors.New("fake: no answer"))
	b := e.board
	b.mu.Lock()
	clear(b.glHosts)
	_, kept := b.prs[ref]
	b.mu.Unlock()
	if !kept {
		t.Fatal("the merge request is not kept")
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	b.tick()
	b.tick()
	b.mu.Lock()
	d, decided := b.glHosts[glHost]
	_, kept = b.prs[ref]
	b.mu.Unlock()
	if !kept || decided && d.ok {
		t.Fatalf("setup: kept %v, host %+v", kept, d)
	}
	l := list(t, b)
	if len(l.Items) != 0 || len(l.Held) != 0 {
		t.Fatalf("list = %+v", l)
	}
}

// evCalls counts the evidence calls f got.
func evCalls(f *fakePRs) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.evidence {
			n++
		}
	}
	return n
}

// A clone of a forge whose tool is missing (gh or glab) was not checked: its
// forge is never asked and the list says it is incomplete. Only a forge the
// user switched off makes its clones another forge's, and the list stays
// complete (#160 review 3: 18).
func TestLeftoversMissingToolIsNotChecked(t *testing.T) {
	glBeta := model.GitLabRepo(glHost, "example-group/beta")
	for name, c := range map[string]struct {
		gh, glab source.State
		beta     model.ForgeRepo // a second clone, on GitLab (zero: none)
		partial  bool
		items    int
	}{
		"gh missing":        {gh: source.StateMissing, glab: source.StateOK, partial: true},
		"gh switched off":   {gh: source.StateOff, glab: source.StateOK},
		"glab missing":      {gh: source.StateOK, glab: source.StateMissing, beta: glBeta, partial: true, items: 1},
		"glab switched off": {gh: source.StateOK, glab: source.StateOff, beta: glBeta, items: 1},
		// No forge can be asked, but one is on: its clone is not checked,
		// and the list says so, never off (#188 review 1: 7).
		"gh switched off, glab missing": {gh: source.StateOff, glab: source.StateMissing, beta: glBeta, partial: true},
		"gh and glab missing":           {gh: source.StateMissing, glab: source.StateMissing, beta: glBeta, partial: true},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			gl := &fakeGitLab{known: map[string]error{glHost: nil}, probe: glOK, subs: map[string]string{}}
			e.board = newBoard(t, Options{Repos: e.repos, PRs: e.prs, GitLab: gl, Inventory: e.inv, Folders: e.folders, State: e.state,
				Now: e.clock.Now, StaleAfter: 20 * time.Minute})
			e.board.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: c.gh},
				{Kind: source.KindGitLab, State: c.glab}})
			if !c.beta.IsZero() {
				beta := e.betaRepo(c.beta)
				r := e.repos.repos[beta]
				r.RemoteBare = true
				e.repos.set(beta, r)
				inv := e.inv.inv[beta]
				inv.Origin, inv.OriginBare = c.beta, true
				e.inv.inv[beta] = inv
				o := session("s2", model.StatusBusy, tNow)
				o.Folder = beta
				e.board.applySync(o)
			}
			e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
			e.board.tick()
			e.board.tick()
			l := list(t, e.board)
			if l.State != contract.LeftoversReady || l.Partial != c.partial || len(l.Items) != c.items {
				t.Fatalf("list = %+v", l)
			}
			if c.gh != source.StateOK {
				if n := evCalls(e.prs); n != 0 {
					t.Fatalf("%d evidence calls to GitHub", n)
				}
			}
			if n := evidenceCalls(gl); n != 0 {
				t.Fatalf("%d evidence calls to GitLab", n)
			}
		})
	}
}

// The fresh inventory decides what is asked: a GitLab clone the board read
// over https whose origin is now plain http at the same address, or names
// several addresses, and one the board read over plain http that is https
// now, are not looked at: nothing is asked of GitLab and the list says it
// is incomplete (#160 review 3: 22).
func TestLeftoversFreshOriginMustMatch(t *testing.T) {
	for name, c := range map[string]struct {
		resolvedPlain        bool
		nowPlain, nowUnclear bool
	}{
		"https, now http":           {nowPlain: true},
		"https, now several":        {nowUnclear: true},
		"http when read, now https": {resolvedPlain: true},
	} {
		t.Run(name, func(t *testing.T) {
			e, gl := newGitLabLeftoverEnv(t, "")
			origin := model.GitLabRepo(glHost, glPath)
			for _, f := range []string{alpha, alphaWT} {
				r := e.repos.repos[f]
				r.RemoteBare, r.RemotePlain = false, c.resolvedPlain
				e.repos.set(f, r)
			}
			inv := e.inv.inv[alpha]
			inv.Origin, inv.OriginBare, inv.OriginPlain, inv.OriginUnclear = origin, false, c.nowPlain, c.nowUnclear
			e.inv.inv[alpha] = inv
			e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
			e.board.tick()
			e.board.tick()
			// A look made once glab said yes about the host.
			e.clock.Set(tNow.Add(leftoversEvery))
			e.board.tick()
			e.board.tick()
			e.board.mu.Lock()
			ok, at := e.board.glHosts[glHost].ok, e.board.leftoverAt
			e.board.mu.Unlock()
			if !ok || !at.Equal(tNow.Add(leftoversEvery)) {
				t.Fatalf("no look after glab's yes: ok=%v at=%v", ok, at)
			}
			if l := list(t, e.board); len(l.Items) != 0 || !l.Partial {
				t.Fatalf("list = %+v", l)
			}
			if n := evidenceCalls(gl); n != 0 {
				t.Fatalf("%d evidence calls", n)
			}
		})
	}
}

// A published list loses what a GitLab site's login said once that login is
// no longer the one asked: a logout, a token refused, another account. Its
// rows go, and so does its "nothing there": the list says it is incomplete
// (never "nothing left over") and the next look comes within a minute
// (#160 review 3: 24).
func TestLeftoversLoseALoginsCoverage(t *testing.T) {
	for name, revoke := range map[string]func(b *Board){
		"logout":          func(b *Board) { b.noteHostLocked(glHost, errFakeNotLoggedIn) },
		"token refused":   func(b *Board) { b.refusedLocked(glHost) },
		"another account": func(b *Board) { b.loginChangedLocked(glHost) },
	} {
		for _, found := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, found %v", name, found), func(t *testing.T) {
				e, gl := newGitLabLeftoverEnv(t, "")
				if !found {
					gl.mu.Lock()
					gl.prs = nil
					gl.mu.Unlock()
				}
				b := e.board
				b.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
				b.tick()
				b.tick()
				want := 0
				if found {
					want = 1
				}
				if l := list(t, b); l.Partial || len(l.Items) != want {
					t.Fatalf("before: list = %+v", l)
				}
				b.mu.Lock()
				revoke(b)
				b.mu.Unlock()
				if l := list(t, b); l.Partial != true || len(l.Items) != 0 {
					t.Fatalf("after: list = %+v", l)
				}
				b.mu.Lock()
				at := b.leftoverAt
				due := b.leftoversDueLocked(at.Add(leftoversSoonest))
				b.mu.Unlock()
				if !due {
					t.Fatal("the next look is not due within a minute")
				}
			})
		}
	}
}

// A repo on no forge when the board read it whose fresh origin is on a
// forge sitboard knows and the user did not switch off (GitLab here) was not
// checked: the list says so, and nothing is asked about it. One whose fresh
// origin is on a forge the user switched off is that forge's, and the list
// stays complete (#160 review 3: 26).
func TestRepoMovedToAForgeMakesTheListPartial(t *testing.T) {
	for name, c := range map[string]struct {
		origin  model.ForgeRepo
		partial bool
	}{
		"gitlab, on":           {origin: model.GitLabRepo(glHost, "example-group/beta"), partial: true},
		"github, switched off": {origin: model.GitHubRepo("example-org/beta")},
		"still on no forge":    {},
	} {
		t.Run(name, func(t *testing.T) {
			e, gl := newGitLabLeftoverEnv(t, "")
			beta := e.betaRepo(model.ForgeRepo{})
			inv := e.inv.inv[beta]
			inv.Origin, inv.OriginBare = c.origin, true
			e.inv.inv[beta] = inv
			o := session("s2", model.StatusBusy, tNow)
			o.Folder = beta
			e.board.applySync(o)
			e.board.applySync(session("s3", model.StatusBusy, tNow)) // keeps alpha on the board
			e.board.tick()
			e.board.tick()
			l := list(t, e.board)
			if l.Partial != c.partial || len(l.Items) != 1 {
				t.Fatalf("list = %+v", l)
			}
			gl.mu.Lock()
			defer gl.mu.Unlock()
			for _, call := range gl.calls {
				if call.evidence && call.repo != gl.prs[0].Repo.Key() {
					t.Fatalf("evidence asked about %s", call.repo)
				}
			}
		})
	}
}

// The snapshot and the Leftovers list carry the same generation for a GitLab
// site while its login did not change; every kind of change moves it or
// takes the site out, a logout followed by the same login again too, and
// the list read after it carries the same. Two runs never share one (#160
// review 3: 4).
func TestLeftoversCarryTheGitLabGeneration(t *testing.T) {
	for name, revoke := range map[string]func(b *Board){
		"logout and back": func(b *Board) {
			b.noteHostLocked(glHost, errFakeNotLoggedIn)
			b.noteHostLocked(glHost, nil)
		},
		"token refused":    func(b *Board) { b.refusedLocked(glHost) },
		"another account":  func(b *Board) { b.loginChangedLocked(glHost) },
		"no logins at all": func(b *Board) { b.noteHostLocked(glHost, source.ErrNoLogins) },
		"gitlab turned off": func(b *Board) {
			b.setGitLabBaseLocked(contract.SourceStatus{Kind: contract.SourceGitLab, State: contract.SourceOff})
		},
		"gitlab off and on": func(b *Board) {
			b.setGitLabBaseLocked(contract.SourceStatus{Kind: contract.SourceGitLab, State: contract.SourceOff})
			b.setGitLabBaseLocked(contract.SourceStatus{Kind: contract.SourceGitLab, State: contract.SourceOK})
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, _ := newGitLabLeftoverEnv(t, "")
			b := e.board
			b.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
			b.tick()
			b.tick()
			before, l := b.Snapshot().GitLabGenerations, list(t, b)
			if len(before) != 1 || before[glHost] == "" || !maps.Equal(l.GitLabGenerations, before) || len(l.Items) != 1 {
				t.Fatalf("before: snapshot %q, list %q %+v", before, l.GitLabGenerations, l)
			}
			b.mu.Lock()
			revoke(b)
			b.mu.Unlock()
			// Read before the snapshot moves: the list says the logins its
			// rows hold under, never the older snapshot's.
			if l := list(t, b); l.GitLabGenerations == nil || l.GitLabGenerations[glHost] == before[glHost] {
				t.Fatalf("list read after the change carries %q, before %q", l.GitLabGenerations, before)
			}
			b.tick()
			after := b.Snapshot().GitLabGenerations
			if after == nil || after[glHost] == before[glHost] {
				t.Fatalf("generations %q -> %q", before, after)
			}
			if l := list(t, b); !maps.Equal(l.GitLabGenerations, after) {
				t.Fatalf("list %q, snapshot %q", l.GitLabGenerations, after)
			}
			// The next look asks again: a site back under a login carries a
			// generation it never had before.
			e.clock.Set(tNow.Add(leftoversEvery))
			b.tick()
			b.tick()
			g, back := b.Snapshot().GitLabGenerations[glHost]
			if back && g == before[glHost] || (name == "logout and back" || name == "gitlab off and on") && !back {
				t.Fatalf("after the next look: %q (back %v), before %q", g, back, before[glHost])
			}
			other, _ := newGitLabLeftoverEnv(t, "")
			other.board.applySync(session("s2", model.StatusBusy, tNow))
			other.board.tick()
			other.board.tick()
			if g := other.board.Snapshot().GitLabGenerations[glHost]; g == "" || g == before[glHost] || g == after[glHost] {
				t.Fatalf("another run has generation %q", g)
			}
		})
	}
}

// A GitLab site's generation is its own: a login change on another site
// leaves it, and its rows, as they were (#160, per glab host name as 0.6.0
// keeps them).
func TestLeftoversGitLabGenerationIsPerSite(t *testing.T) {
	const second = "second.example.com"
	e, gl := newGitLabLeftoverEnv(t, "")
	gl.hmu.Lock()
	gl.known[second] = nil
	gl.hmu.Unlock()
	beta := e.betaRepo(model.ForgeRepo{})
	inv := e.inv.inv[beta]
	inv.Origin, inv.OriginBare = model.GitLabRepo(second, "example-group/beta"), true
	inv.Worktrees = append(inv.Worktrees, model.Worktree{Path: beta + "-topic", Branch: model.Of("topic")})
	inv.Branches = []model.Branch{{Name: "main", Tip: tipOther}, {Name: "topic", Tip: tipFeat}}
	e.inv.inv[beta] = inv
	e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: inv.Origin, RemoteBare: true})
	o := session("s3", model.StatusBusy, tNow)
	o.Folder = beta
	b := e.board
	b.applySync(o)
	b.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
	for range 4 {
		b.tick()
	}
	before := b.Snapshot().GitLabGenerations
	if len(before) != 2 || before[glHost] == "" || before[second] == "" {
		t.Fatalf("before: %q", before)
	}
	if l := list(t, b); len(l.Items) != 1 || l.Items[0].PullRequest.Host != glHost || !maps.Equal(l.GitLabGenerations, before) {
		t.Fatalf("list before = %+v", l)
	}
	b.mu.Lock()
	b.refusedLocked(second)
	b.mu.Unlock()
	b.tick()
	after := b.Snapshot().GitLabGenerations
	if _, kept := after[second]; kept || after[glHost] != before[glHost] {
		t.Fatalf("after a refusal on %s: %q -> %q", second, before, after)
	}
	if l := list(t, b); len(l.Items) != 1 || l.Items[0].PullRequest.Host != glHost || !maps.Equal(l.GitLabGenerations, after) {
		t.Fatalf("list after = %+v", l)
	}
}

// otherGitLabRepo puts repo beta on the board, a clone of a project on
// another GitLab site (otherHost) with one branch of its own, through a busy
// session in it.
func (e *leftoverEnv) otherGitLabRepo(t *testing.T, gl *fakeGitLab, otherHost string) {
	t.Helper()
	beta := testHome + "/projects/beta"
	remote := model.GitLabRepo(otherHost, glPath)
	gl.setHost(otherHost, nil)
	e.repos.set(beta, model.Repo{Root: beta, MainRoot: beta, Branch: model.Of("main"), Remote: remote, RemoteBare: true})
	e.inv.mu.Lock()
	e.inv.inv[beta] = model.RepoInventory{WorktreesListed: true, OriginRead: true, Origin: remote, OriginBare: true, CommonDir: beta + "/.git",
		Worktrees: []model.Worktree{{Path: beta, Main: true, Branch: model.Of("main")}},
		Branches:  []model.Branch{{Name: "main", Tip: tipOther}, {Name: "other-work", Tip: tipFeat}}}
	e.inv.mu.Unlock()
	s := session("s3", model.StatusBusy, tNow)
	s.Folder = beta
	e.board.applySync(s)
}

// A token refusal, another account or a logout that a look's evidence finds
// is applied as soon as it comes, not when the look ends: while the look
// still asks about other repos, what the published list holds from that
// login is gone, and the board says so (#188 review 1: 9).
func TestLeftoversLoginEventAppliedAtOnce(t *testing.T) {
	for name, gone := range map[string]error{
		"token refused":   fmt.Errorf("gitlab: refused: %w", source.ErrTokenRefused),
		"another account": fmt.Errorf("gitlab: changed: %w", source.ErrLoginChanged),
		"logout":          errFakeNotLoggedIn,
	} {
		t.Run(name, func(t *testing.T) {
			e, gl := newGitLabLeftoverEnv(t, "")
			b := e.board
			b.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
			e.otherGitLabRepo(t, gl, "other.example.com")
			b.tick()
			b.tick()
			if l := list(t, b); l.Partial || len(l.Items) != 1 || evidenceCalls(gl) != 2 {
				t.Fatalf("before: list = %+v, %d evidence calls", l, evidenceCalls(gl))
			}
			var mid contract.Leftovers
			var midSnap contract.LeftoversSummary
			n := 0
			gl.mu.Lock()
			gl.evGate = func() {
				n++
				switch n {
				case 1: // alpha, on glHost (repos are asked in path order)
					gl.mu.Lock()
					gl.evErr = gone
					gl.mu.Unlock()
				case 2: // beta, on the other site: the look is still under way
					gl.mu.Lock()
					gl.evErr = nil
					gl.mu.Unlock()
					mid, midSnap = list(t, b), b.Snapshot().Leftovers
				}
			}
			gl.mu.Unlock()
			e.clock.Set(tNow.Add(leftoversEvery))
			b.tick()
			b.tick()
			if n < 2 {
				t.Fatalf("%d evidence calls in the second look", n)
			}
			if len(mid.Items) != 0 || !mid.Partial || midSnap.Items != 0 || !midSnap.Partial {
				t.Fatalf("during the look: list = %+v, snapshot = %+v", mid, midSnap)
			}
		})
	}
}

// Held counts are summed across sites, so the ones a revoked GitLab login
// gave cannot be told apart: they all go with it until the next look, and
// the list says it is incomplete (#188 review 1: 10).
func TestLeftoversHeldCountsGoWithALogin(t *testing.T) {
	e, _ := newGitLabLeftoverEnv(t, "")
	b := e.board
	e.inv.mu.Lock()
	st := e.inv.trees[alphaWT]
	st.Clean = false
	e.inv.trees[alphaWT] = st
	e.inv.mu.Unlock()
	b.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
	b.tick()
	b.tick()
	if l := list(t, b); len(l.Held) != 1 || l.Held[0].Reason != contract.HeldChanges || l.Partial {
		t.Fatalf("before: list = %+v", l)
	}
	b.mu.Lock()
	b.refusedLocked(glHost)
	b.rebuildLocked()
	b.mu.Unlock()
	if l := list(t, b); len(l.Held) != 0 || l.Held == nil || !l.Partial {
		t.Fatalf("after: list = %+v", l)
	}
	if s := b.Snapshot().Leftovers; s.Held != 0 || !s.Partial {
		t.Fatalf("after: snapshot = %+v", s)
	}
}

// Every evidence call of one look shares that look (source.WithLook): a
// forge's adapter reads what it checks once per look (glab's route, #188
// final check: 1) once for all the look's clones, and again in the next look.
func TestLeftoversEvidenceSharesTheLook(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	b := e.board
	b.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOK}, glOK})
	beta := e.betaRepo(model.GitHubRepo("example/beta"))
	e.inv.mu.Lock()
	inv := e.inv.inv[beta]
	inv.OriginRead = true
	inv.Branches = []model.Branch{{Name: "main", Tip: tipOther}, {Name: "beta-work", Tip: tipFeat}}
	e.inv.inv[beta] = inv
	e.inv.mu.Unlock()
	var mu sync.Mutex
	calls, checks := 0, 0
	count := func(ctx context.Context) {
		mu.Lock()
		calls++
		mu.Unlock()
		_ = source.OncePerLook(ctx, "probe", func() error {
			mu.Lock()
			checks++
			mu.Unlock()
			return nil
		})
	}
	e.prs.mu.Lock()
	e.prs.evCtx = count
	e.prs.mu.Unlock()
	gl.mu.Lock()
	gl.evCtx = count
	gl.mu.Unlock()
	b.applySync(session("s2", model.StatusBusy, tNow))
	s := session("s3", model.StatusBusy, tNow)
	s.Folder = beta
	b.applySync(s)
	b.tick()
	b.tick()
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 || checks != 1 {
		t.Fatalf("%d evidence calls, %d checks in one look", calls, checks)
	}
}

// GitLab's calls cannot use up a look's time before GitHub's clones are
// asked: every GitHub clone is looked at first, then the GitLab ones,
// whatever their paths; what the time left no room for makes the list
// partial (TestLookOutOfTimeIsPartial) (#188 review 1: 11).
func TestLeftoversGitHubClonesFirst(t *testing.T) {
	e, gl := newGitLabLeftoverEnv(t, "")
	b := e.board
	b.SetSources([]source.Status{{Kind: source.KindGit, State: source.StateOK}, {Kind: source.KindGitHub, State: source.StateOK}, glOK})
	beta := e.betaRepo(model.GitHubRepo("example/beta")) // after alpha (GitLab) in path order
	e.inv.mu.Lock()
	inv := e.inv.inv[beta]
	inv.OriginRead = true
	inv.Branches = []model.Branch{{Name: "main", Tip: tipOther}, {Name: "beta-work", Tip: tipFeat}}
	e.inv.inv[beta] = inv
	e.inv.mu.Unlock()
	var mu sync.Mutex
	var order []string
	note := func(forge string) func() {
		return func() {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, forge)
		}
	}
	e.prs.mu.Lock()
	e.prs.evGate = note("github")
	e.prs.mu.Unlock()
	gl.mu.Lock()
	gl.evGate = note("gitlab")
	gl.mu.Unlock()
	b.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
	s := session("s3", model.StatusBusy, tNow)
	s.Folder = beta
	b.applySync(s)
	b.tick()
	b.tick()
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(order, []string{"github", "gitlab"}) {
		t.Fatalf("evidence asked in order %v", order)
	}
}
