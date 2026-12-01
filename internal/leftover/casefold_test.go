package leftover

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/adapters/gitsrc"
	"github.com/IZZY-Agency/sitboard/internal/model"
)

// foldsCase reports that the volume under dir treats names that differ only
// in case as one: git's loose refs there do too.
func foldsCase(t *testing.T, dir string) bool {
	t.Helper()
	p := filepath.Join(dir, "case-probe")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Remove(p) }()
	_, err := os.Stat(filepath.Join(dir, "CASE-PROBE"))
	return err == nil
}

// #186: on a case-insensitive ref store git lets a checkout name its branch in
// another case than the ref is stored in: HEAD says refs/heads/Topic while
// for-each-ref lists refs/heads/topic. That branch is the checkout's own; a
// `git branch -D topic` would leave the checkout on an unborn branch.
func TestCaseVariantOfACheckedOutBranchIsNotListed(t *testing.T) {
	l := newLab(t)
	if !foldsCase(t, l.dir) {
		t.Skip("this volume is case-sensitive: git keeps Topic and topic apart")
	}
	l.branch("topic")
	l.branch("other")
	l.pr("topic", "squash")
	l.pr("other", "squash")
	run(t, l.repo, "worktree", "remove", l.wt("topic"))
	run(t, l.repo, "checkout", "-q", "Topic")
	run(t, l.wt("other"), "checkout", "-q", "OTHER")
	if head := run(t, l.repo, "symbolic-ref", "HEAD"); head != "refs/heads/Topic" {
		t.Fatalf("main checkout on %s", head)
	}
	items, held := l.scan(nil, nil)
	for _, k := range []string{"topic", "remote:topic", "other"} {
		if it, ok := items[k]; ok {
			t.Errorf("%s listed: %+v", k, it)
		}
	}
	if _, ok := held["other"]; !ok {
		t.Errorf("other neither listed nor held: %+v", held)
	}
	inv, err := gitsrc.NewInventory(gitsrc.Options{}).Inventory(context.Background(), l.repo)
	if err != nil {
		t.Fatal(err)
	}
	if names, _ := Names(inv); slices.Contains(names, "topic") {
		t.Errorf("names %v ask about the main checkout's branch", names)
	}
}

// The same, from the inventory alone, so it runs on every volume.
func TestCaseVariantOfACheckedOutBranchInventory(t *testing.T) {
	tip := strings.Repeat("a", 40)
	pr := func(n int, b string) model.PullRequest {
		return model.PullRequest{Number: n, HeadBranch: b, HeadOID: tip, HeadRefOID: tip, BaseBranch: "main",
			BaseIsDefault: true, State: model.PRStateMerged}
	}
	dir := t.TempDir()
	inv := model.RepoInventory{
		CommonDir: filepath.Join(dir, "r", ".git"),
		Worktrees: []model.Worktree{
			{Path: filepath.Join(dir, "r"), Main: true, Branch: model.Of("Topic")},
			{Path: filepath.Join(dir, "w"), Branch: model.Of("OTHER")},
			// a rebase under way will return to "Third"
			{Path: filepath.Join(dir, "x"), Busy: []string{"Third"}},
		},
		Branches: []model.Branch{{Name: "topic", Tip: tip}, {Name: "other", Tip: tip}, {Name: "third", Tip: tip}},
		Remote:   []model.Branch{{Name: "topic", Tip: tip}, {Name: "other", Tip: tip}},
	}
	if names, _ := Names(inv); slices.Contains(names, "topic") {
		t.Errorf("names %v ask about the main checkout's branch", names)
	}
	git := gitsrc.NewInventory(gitsrc.Options{})
	items, held := Scan(context.Background(), git, Repo{Root: filepath.Join(dir, "r"),
		PRs: []model.PullRequest{pr(1, "topic"), pr(2, "other"), pr(3, "third")}, ProcsKnown: true}, inv)
	for _, it := range items {
		t.Errorf("listed: branch %q, pull request from %q", it.Branch, it.PR.HeadBranch)
	}
	got := map[string]Reason{}
	for _, h := range held {
		got[h.Branch] = h.Reason
	}
	if len(got) != 2 || got["other"] != ReasonUnknown || got["third"] != ReasonInUse {
		t.Errorf("held %+v", held)
	}
}
