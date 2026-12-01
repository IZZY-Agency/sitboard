package core

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/leftover"
	"github.com/IZZY-Agency/sitboard/internal/model"
)

const testSelf = testHome + "/bin/sitboard"

var (
	alphaGitLines = []string{
		`'git' '--git-dir' ~/'projects/alpha/.git' 'worktree' 'remove' ~/'projects/alpha-wt'`,
		`'git' '--git-dir' ~/'projects/alpha/.git' 'branch' '-D' 'feat'`,
	}
	alphaRemove = `~/'bin/sitboard' 'leftovers' 'remove' '--repo' ~/'projects/alpha' '--worktree' ~/'projects/alpha-wt' '--branch' 'feat' '--at' '` + tipFeat + `'`
)

// A listed row offers the remove command only in the safe class; any other
// row with a local branch says why not and offers plain git lines; a row
// with none offers nothing to copy.
func TestLeftoverCopyLines(t *testing.T) {
	pr := model.PullRequest{Repo: model.GitHubRepo(exRepo), Number: 5, HeadBranch: "feat", HeadOID: tipFeat}
	safe := leftover.Item{PR: pr, Branch: "feat", AtHead: true, Worktree: alphaWT, GitDir: testHome + "/projects/alpha/.git", Remote: true}
	with := func(f func(*leftover.Item)) leftover.Item {
		it := safe
		f(&it)
		return it
	}
	for _, c := range []struct {
		name  string
		self  string
		it    leftover.Item
		cmd   string
		why   contract.NotSafeReason
		lines []string
	}{
		{"safe", testSelf, safe, alphaRemove, "", []string{}},
		{"branch alone", testSelf, with(func(it *leftover.Item) { it.Worktree = "" }),
			`~/'bin/sitboard' 'leftovers' 'remove' '--repo' ~/'projects/alpha' '--branch' 'feat' '--at' '` + tipFeat + `'`, "", []string{}},
		{"session in it", testSelf, with(func(it *leftover.Item) { it.Waiting = true }), "", contract.NotSafeInUse, alphaGitLines},
		{"ignored", testSelf, with(func(it *leftover.Item) { it.Ignored = 412 }), "", contract.NotSafeIgnored, alphaGitLines},
		{"no head", testSelf, with(func(it *leftover.Item) { it.PR.HeadOID = ""; it.AtHead = false }), "", contract.NotSafeNoHead, alphaGitLines},
		{"behind", testSelf, with(func(it *leftover.Item) { it.AtHead = false }), "", contract.NotSafeBehind, alphaGitLines},
		{"worktree on another disk", testSelf, with(func(it *leftover.Item) { it.OtherDisk = true }), "", contract.NotSafeOtherDisk, alphaGitLines},
		{"a name beyond ASCII", testSelf, with(func(it *leftover.Item) { it.OddName = true }), "", contract.NotSafeName, alphaGitLines},
		{"a reference-transaction hook", testSelf, with(func(it *leftover.Item) { it.RefHook = true }), "", contract.NotSafeHook, alphaGitLines},
		{"a namesake in case", testSelf, with(func(it *leftover.Item) { it.Namesake = true }), "", contract.NotSafeNamesake, alphaGitLines},
		{"ignores case on a disk that tells it", testSelf, with(func(it *leftover.Item) { it.IgnoreCase = true }), "", contract.NotSafeIgnoreCase, alphaGitLines},
		{"a binary path with a no-break space", testHome + "/bin/my\u00a0tools/sitboard", safe, "", contract.NotSafeNoCommand, alphaGitLines},
		{"a binary path with a variation selector", testHome + "/bin/sitboard\ufe0f", safe, "", contract.NotSafeNoCommand, alphaGitLines},
		{"behind before another disk", testSelf, with(func(it *leftover.Item) { it.OtherDisk, it.AtHead = true, false }), "", contract.NotSafeBehind, alphaGitLines},
		{"no binary", "", safe, "", contract.NotSafeNoCommand, alphaGitLines},
		{"binary not clean", testHome + "/bin/../bin/sitboard", safe, "", contract.NotSafeNoCommand, alphaGitLines},
		{"a name no line can carry", testSelf, with(func(it *leftover.Item) { it.Branch = `fe\at` }), "", contract.NotSafeNoCommand, []string{}},
		{"the first reason that applies", testSelf, with(func(it *leftover.Item) { it.Waiting, it.Ignored, it.AtHead = true, 2, false }), "", contract.NotSafeInUse, alphaGitLines},
		{"ignored before behind", testSelf, with(func(it *leftover.Item) { it.Ignored, it.AtHead = 2, false }), "", contract.NotSafeIgnored, alphaGitLines},
		{"only on GitHub", testSelf, leftover.Item{PR: pr, Remote: true}, "", "", []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newLeftoverEnv(t, nil)
			e.board.opts.Self = c.self
			var item contract.Leftover
			e.board.copyLines(&item, c.it, alpha)
			if item.RemoveCommand != c.cmd || item.NotSafe != c.why || item.GitLines == nil || !slices.Equal(item.GitLines, c.lines) {
				t.Fatalf("command %q, not safe %q, lines %q; want %q, %q, %q", item.RemoveCommand, item.NotSafe, item.GitLines, c.cmd, c.why, c.lines)
			}
		})
	}
}

// Through the list: the default row (its worktree holds 3 ignored entries)
// offers git lines; with none, the remove command. A list never has a null
// gitLines, a row of a session alone included.
func TestLeftoverRowsOfferLines(t *testing.T) {
	for _, ignored := range []int{3, 0} {
		e := newLeftoverEnv(t, nil)
		e.board.opts.Self = testSelf
		st := e.inv.trees[alphaWT]
		st.Ignored = ignored
		e.inv.trees[alphaWT] = st
		e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
		e.board.tick()
		e.board.tick()
		l := list(t, e.board)
		if len(l.Items) != 1 {
			t.Fatalf("list = %+v", l)
		}
		it := l.Items[0]
		switch ignored {
		case 3:
			if it.RemoveCommand != "" || it.NotSafe != contract.NotSafeIgnored || !slices.Equal(it.GitLines, alphaGitLines) {
				t.Fatalf("ignored 3: %+v", it)
			}
		case 0:
			if it.RemoveCommand != alphaRemove || it.NotSafe != "" || it.GitLines == nil || len(it.GitLines) != 0 {
				t.Fatalf("ignored 0: %+v", it)
			}
		}
	}
}

// A row of a session alone (its pull request's branch is gone) offers
// nothing to copy, and its gitLines is [] in JSON, never null.
func TestLeftoverSessionRowHasNoLines(t *testing.T) {
	e := newLeftoverEnv(t, nil)
	e.board.opts.Self = testSelf
	// The branch and its worktree are gone; the session sits in alpha's
	// clean main checkout on the default branch.
	e.inv.inv[alpha] = model.RepoInventory{
		Worktrees: []model.Worktree{{Path: alpha, Main: true, Branch: model.Of("main")}},
		Branches:  []model.Branch{{Name: "main", Tip: tipOther}},
		Origin:    model.GitHubRepo(exRepo), CommonDir: alpha + "/.git",
	}
	e.inv.trees[alpha] = model.TreeStatus{Clean: true, Top: alpha, GitDir: alpha + "/.git", CommonDir: alpha + "/.git", Head: "refs/heads/main", Tip: tipOther}
	s := session("s1", model.StatusFinished, tNow.Add(-time.Hour))
	s.Folder = alpha
	s.CreatedPRs = []model.PRRef{{Repo: model.GitHubRepo(exRepo), Number: 5}}
	e.board.applySync(s)
	e.board.tick()
	if err := e.board.MarkSeen(mustCardID(t, "claude", "s1")); err != nil {
		t.Fatal(err)
	}
	e.clock.Set(tNow.Add(leftoversEvery))
	e.board.tick()
	l := list(t, e.board)
	if len(l.Items) != 1 || len(l.Items[0].Parts) != 1 || l.Items[0].Parts[0].Kind != contract.LeftoverSession {
		t.Fatalf("list = %+v", l)
	}
	raw, err := json.Marshal(l.Items[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"removeCommand":"","gitLines":[]`) {
		t.Fatalf("row = %s", raw)
	}
}

// A look during which the board changed (a repository joined, left or
// changed) did not check its rows against the board as it is: none offers
// a line to copy until the next look checks them again.
func TestALookTheBoardOutranOffersNoLines(t *testing.T) {
	for _, ignored := range []int{0, 3} { // the remove command; why not, and git lines
		lookTheBoardOutran(t, ignored)
	}
}

// Final check, U10: the origin's address changing how it is reached (plain
// http, or an ssh-like address) during a look changes what the look may
// ask, though the forge and project stay the same: no row offers a line.
func TestALookOutranByTheOriginsTransportOffersNoLines(t *testing.T) {
	for _, change := range []func(*model.Repo){
		func(r *model.Repo) { r.RemotePlain = true },
		func(r *model.Repo) { r.RemoteBare = true },
	} {
		e := newLeftoverEnv(t, nil)
		e.board.opts.Self = testSelf
		e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
		e.inv.mu.Lock()
		e.inv.during = func() {
			e.board.mu.Lock()
			defer e.board.mu.Unlock()
			// As a newer lookup's answer: one under way since the tick
			// (it re-resolves live folders) read git before the change and
			// is dropped (startResolveAsLocked), never applied over this.
			for f, r := range e.board.repos {
				change(&r)
				e.board.repoGen[f]++
				e.board.repos[f] = r
				e.repos.set(f, r) // as git answers from now on
			}
		}
		e.inv.mu.Unlock()
		e.board.tick()
		e.board.tick()
		l := list(t, e.board)
		if len(l.Items) != 1 {
			t.Fatalf("list = %+v", l)
		}
		if it := l.Items[0]; it.RemoveCommand != "" || it.NotSafe != "" || len(it.GitLines) != 0 {
			t.Fatalf("a row of a look the board outran offers %q, %q, %q", it.RemoveCommand, it.NotSafe, it.GitLines)
		}
	}
}

func lookTheBoardOutran(t *testing.T, ignored int) {
	e := newLeftoverEnv(t, nil)
	e.board.opts.Self = testSelf
	st := e.inv.trees[alphaWT]
	st.Ignored = ignored
	e.inv.trees[alphaWT] = st
	e.board.applySync(session("s2", model.StatusBusy, tNow)) // keeps alpha on the board
	beta := e.betaRepo(model.GitHubRepo("example-org/beta"))
	e.inv.mu.Lock()
	e.inv.during = func() {
		o := session("s3", model.StatusBusy, tNow)
		o.Folder = beta
		e.board.Apply(o)
	}
	e.inv.mu.Unlock()
	e.board.tick()
	e.board.tick()
	l := list(t, e.board)
	if !l.Partial || len(l.Items) != 1 {
		t.Fatalf("list = %+v", l)
	}
	if it := l.Items[0]; it.RemoveCommand != "" || it.NotSafe != "" || it.GitLines == nil || len(it.GitLines) != 0 {
		t.Fatalf("a row of a look the board outran offers %q, %q, %q", it.RemoveCommand, it.NotSafe, it.GitLines)
	}
	e.inv.mu.Lock()
	e.inv.during = nil
	e.inv.mu.Unlock()
	e.clock.Set(tNow.Add(leftoversSoonest))
	e.board.tick()
	e.board.tick()
	if l := list(t, e.board); l.Partial || len(l.Items) != 1 || l.Items[0].RemoveCommand == "" && len(l.Items[0].GitLines) == 0 {
		t.Fatalf("next look: list = %+v", l)
	}
}
