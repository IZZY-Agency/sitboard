package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/model"
)

// A start resolves the folder from the board: the project the page names,
// when it is a checkout of the repository and the issue is a listed one with
// no agent seen.
func TestStartFolderIsTheProjectsCheckout(t *testing.T) {
	e := linkedEnv(t)
	got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), 48, contract.ProjectID(alpha))
	if err != nil || got != alpha {
		t.Fatalf("got %q, %v; want %q", got, err, alpha)
	}
	// GitHub ignores case: the repository as any spelling names it.
	got, err = e.board.StartFolder(model.GitHubRepo("Example-Org/Example-Repo"), exKey(t, e), 45, contract.ProjectID(alpha))
	if err != nil || got != alpha {
		t.Fatalf("another spelling: got %q, %v", got, err)
	}
	got, err = e.board.StartFolder(model.GitHubRepo(betaRepo), servedKey(t, e.board, model.GitHubRepo(betaRepo)), 7, contract.ProjectID(beta))
	if err != nil || got != beta {
		t.Fatalf("beta: got %q, %v", got, err)
	}
}

func TestStartFolderRefusals(t *testing.T) {
	e := linkedEnv(t)
	cases := []struct {
		name    string
		repo    model.ForgeRepo
		number  int
		project string
		want    error
	}{
		{"number 0", model.GitHubRepo(exRepo), 0, contract.ProjectID(alpha), ErrBadIssue},
		{"number past 2^31-1", model.GitHubRepo(exRepo), 1 << 31, contract.ProjectID(alpha), ErrBadIssue},
		{"a repository the board asks no issues of", model.GitHubRepo("example-org/unknown"), 48, contract.ProjectID(alpha), ErrUnknownRepo},
		{"the same path on GitLab", model.ForgeRepo{Forge: model.ForgeGitLab, Host: "gitlab.com", Path: exRepo}, 48, contract.ProjectID(alpha), ErrUnknownRepo},
		{"an issue not listed", model.GitHubRepo(exRepo), 46, contract.ProjectID(alpha), ErrUnknownIssue},
		{"an issue of the other repository", model.GitHubRepo(exRepo), 7, contract.ProjectID(alpha), ErrUnknownIssue},
		{"a project not on the board", model.GitHubRepo(exRepo), 48, contract.ProjectID(testHome + "/projects/gamma"), ErrUnknownProject},
		{"a project id of no shape", model.GitHubRepo(exRepo), 48, "../alpha", ErrUnknownProject},
		{"a checkout of another repository", model.GitHubRepo(exRepo), 48, contract.ProjectID(beta), ErrNotCheckout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := e.board.StartFolder(c.repo, exKey(t, e), c.number, c.project)
			if !errors.Is(err, c.want) || got != "" {
				t.Fatalf("got %q, %v; want %v", got, err, c.want)
			}
		})
	}
}

// Before the first look nothing is listed, so nothing can be started.
func TestStartFolderNeedsTheList(t *testing.T) {
	e, _ := newIssuesEnv(t)
	if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), 48, contract.ProjectID(alpha)); !errors.Is(err, ErrUnknownRepo) && !errors.Is(err, ErrUnknownIssue) || got != "" {
		t.Fatalf("got %q, %v", got, err)
	}
}

// An issue with an agent seen on it (a session looked at it, or a pull
// request of one closes it) is not started again.
func TestStartFolderRefusesAnIssueWithAnAgentSeen(t *testing.T) {
	e := linkedEnv(t)
	e.board.applySync(looker("c", alpha, ghTouch(alpha, 48)))
	if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), 48, contract.ProjectID(alpha)); !errors.Is(err, ErrAgentSeen) || got != "" {
		t.Fatalf("looked at: got %q, %v", got, err)
	}
	if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), 45, contract.ProjectID(alpha)); err != nil || got != alpha {
		t.Fatalf("the other issue: got %q, %v", got, err)
	}
	closing(e, "d", 101, 45)
	if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), 45, contract.ProjectID(alpha)); !errors.Is(err, ErrAgentSeen) || got != "" {
		t.Fatalf("closed by a pull request: got %q, %v", got, err)
	}
}

// Two clones of one repository are two projects; each resolves to its own
// folder. A session in a worktree belongs to its main checkout's project.
func TestStartFolderOfTwoClonesAndAWorktree(t *testing.T) {
	e := linkedEnv(t)
	clone := testHome + "/work/alpha-2"
	e.repos.set(clone, model.Repo{Root: clone, MainRoot: clone, Remote: model.GitHubRepo(exRepo), Branch: model.Of("main")})
	s := busySession("w", tNow)
	s.Folder = clone + "/.claude/worktrees/x"
	e.repos.set(s.Folder, model.Repo{Root: s.Folder, MainRoot: clone, Remote: model.GitHubRepo(exRepo), Branch: model.Of("x")})
	e.board.applySync(s)
	for folder, want := range map[string]string{alpha: alpha, clone: clone} {
		if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), 48, contract.ProjectID(folder)); err != nil || got != want {
			t.Fatalf("%s: got %q, %v", folder, got, err)
		}
	}
	if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), 48, contract.ProjectID(s.Folder)); !errors.Is(err, ErrUnknownProject) || got != "" {
		t.Fatalf("the worktree itself: got %q, %v", got, err)
	}
}

// The tmux server a start opens a window on is the one of the card in tmux
// that was active last; none when no card is in tmux.
func TestStartTmuxIsTheServerOfTheLatestCardInTmux(t *testing.T) {
	b := newTestBoard(t)
	if got := b.StartTmux(); got != "" {
		t.Fatalf("no card in tmux: %q", got)
	}
	older := busySession("s1", tNow.Add(-time.Minute))
	older.Tmux = model.TmuxPane{Socket: "/tmp/tmux-501/older", Pane: "%3", TTY: "/dev/ttys003", PID: 4242, Start: "Tue Nov 17 08:00:00 2026"}
	newer := busySession("s2", tNow)
	newer.Tmux = model.TmuxPane{Socket: "/tmp/tmux-501/newer", Pane: "%4", TTY: "/dev/ttys004", PID: 4243, Start: "Tue Nov 17 08:00:00 2026"}
	plain := busySession("s3", tNow.Add(time.Minute)) // the latest, in no tmux
	bad := busySession("s4", tNow.Add(2*time.Minute))
	bad.Tmux = model.TmuxPane{Socket: "relative/sock", Pane: "%5", TTY: "/dev/ttys005", PID: 4244, Start: "Tue Nov 17 08:00:00 2026"}
	for _, s := range []model.SessionFact{older, newer, plain, bad} {
		b.applySync(s)
	}
	if got := b.StartTmux(); got != "/tmp/tmux-501/newer" {
		t.Fatalf("got %q, want the newer card's server", got)
	}
}

// Only the rows a good answer lists, as many as the board links and counts:
// a row past the cap, or of an answer that says the repository has issues
// off, is not listed.
func TestStartFolderTakesOnlyListedRows(t *testing.T) {
	e, gh := newIssuesEnv(t)
	numbers := make([]int, 0, model.MaxRepoIssues+1)
	for n := range model.MaxRepoIssues + 1 {
		numbers = append(numbers, 100+n)
	}
	gh.by[model.GitHubRepo(exRepo)] = sampleIssues(model.GitHubRepo(exRepo), len(numbers), numbers...)
	off := sampleIssues(model.GitHubRepo(betaRepo), 3, 7)
	off.State = model.RepoIssuesDisabled
	gh.by[model.GitHubRepo(betaRepo)] = off
	e.board.tick()
	last := numbers[len(numbers)-1]
	if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), last-1, contract.ProjectID(alpha)); err != nil || got != alpha {
		t.Fatalf("the last row within the cap: got %q, %v", got, err)
	}
	if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), exKey(t, e), last, contract.ProjectID(alpha)); !errors.Is(err, ErrUnknownIssue) || got != "" {
		t.Fatalf("the row past the cap: got %q, %v", got, err)
	}
	if got, err := e.board.StartFolder(model.GitHubRepo(betaRepo), servedKey(t, e.board, model.GitHubRepo(betaRepo)), 7, contract.ProjectID(beta)); !errors.Is(err, ErrUnknownIssue) || got != "" {
		t.Fatalf("issues off: got %q, %v", got, err)
	}
}

// exKey is the key the issue list serves for exRepo now.
func exKey(t *testing.T, e *testEnv) string {
	t.Helper()
	return servedKey(t, e.board, model.GitHubRepo(exRepo))
}

// A start carries the key of the issue list the page saw, as a pin does
// (review S5). On GitHub that is the repository's key; a key the list does
// not serve now is refused as stale and resolves nothing.
func TestStartFolderTakesTheKeyOfTheListThePageSaw(t *testing.T) {
	e := linkedEnv(t)
	for _, key := range []string{"", "example-org/other", exKey(t, e) + "@/"} {
		if got, err := e.board.StartFolder(model.GitHubRepo(exRepo), key, 48, contract.ProjectID(alpha)); !errors.Is(err, ErrStaleIssues) || got != "" {
			t.Fatalf("key %q: got %q, %v", key, got, err)
		}
	}
}

// GitLab, at the root of its site and under a mount: the project's key and
// the list's carry the mount, and a start with the served key resolves the
// project's folder. Once the mount changes, a start with the old key is
// refused as stale (the address is another project now), and one with the
// new key goes through.
func TestStartFolderOnGitLabAtTheRootAndUnderAMount(t *testing.T) {
	full := model.GitLabRepo(glHost, "tools/group/app")
	for _, sub := range []string{"", "tools"} {
		t.Run("mount "+sub, func(t *testing.T) {
			e, glab := glPinEnv(t, full, sub, nil)
			key := servedKey(t, e.board, full)
			got, err := e.board.StartFolder(full, key, 6, contract.ProjectID("/work/p"))
			if err != nil || got != "/work/p" {
				t.Fatalf("got %q, %v", got, err)
			}
			other := "tools"
			if sub == "tools" {
				other = ""
			}
			setSub(e, glab, other)
			if got, err := e.board.StartFolder(full, key, 6, contract.ProjectID("/work/p")); !errors.Is(err, ErrStaleIssues) || got != "" {
				t.Fatalf("old key after the mount changed: got %q, %v", got, err)
			}
			e.clock.Set(e.clock.Now().Add(contract.IssuesFreshFor))
			e.board.tick() // the look under the new mount
			now := servedKey(t, e.board, full)
			if got, err := e.board.StartFolder(full, now, 6, contract.ProjectID("/work/p")); err != nil || got != "/work/p" {
				t.Fatalf("new key: got %q, %v", got, err)
			}
		})
	}
}

// L8: on GitLab under a mount, an ssh checkout's origin names the project
// without the mount (git gives group/app, the board serves tools/group/app).
// git's answer is read through the same mount-aware conversion as the
// board's projects: an ssh and an https checkout of the project both pass,
// at the root of the site and under a mount; another project does not.
func TestStartCheckoutOnGitLabUnderAMount(t *testing.T) {
	full := model.GitLabRepo(glHost, "tools/group/app")
	for _, sub := range []string{"", "tools"} {
		for _, ssh := range []bool{false, true} {
			t.Run(fmt.Sprintf("mount %q ssh %v", sub, ssh), func(t *testing.T) {
				e, _ := glPinEnv(t, full, sub, nil)
				origin := func(path string) model.Repo {
					return model.Repo{Root: "/work/p", MainRoot: "/work/p", Remote: model.GitLabRepo(glHost, path), RemoteBare: ssh, Branch: model.Of("main")}
				}
				path, other := full.Path, "tools/group/other"
				if ssh && sub != "" {
					path, other = "group/app", "group/other"
				}
				e.repos.set("/work/p", origin(path))
				if err := e.board.StartCheckout(context.Background(), full, "/work/p"); err != nil {
					t.Fatalf("the project's checkout: %v", err)
				}
				e.repos.set("/work/p", origin(other))
				if err := e.board.StartCheckout(context.Background(), full, "/work/p"); !errors.Is(err, ErrNotCheckout) {
					t.Fatalf("another project's checkout: %v", err)
				}
			})
		}
	}
}

// Just before a terminal opens, git is asked about the folder again (review
// S4): it must still be the main checkout the board chose, of the same
// repository by origin. Another clone moved to that path, a worktree or a
// folder inside another repository there now, or no answer from git, refuse
// the start; another spelling of the same GitHub repository does not.
func TestStartCheckoutAsksGitAgain(t *testing.T) {
	e := linkedEnv(t)
	ctx := context.Background()
	if err := e.board.StartCheckout(ctx, model.GitHubRepo(exRepo), alpha); err != nil {
		t.Fatalf("the board's checkout: %v", err)
	}
	if err := e.board.StartCheckout(ctx, model.GitHubRepo("Example-Org/Example-Repo"), alpha); err != nil {
		t.Fatalf("another spelling: %v", err)
	}
	now := func(r model.Repo) {
		e.repos.set(alpha, r)
		if err := e.board.StartCheckout(ctx, model.GitHubRepo(exRepo), alpha); !errors.Is(err, ErrNotCheckout) {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	now(model.Repo{Root: alpha, MainRoot: alpha, Remote: model.GitHubRepo(betaRepo), Branch: model.Of("main")})
	now(model.Repo{Root: alpha, MainRoot: alpha, Branch: model.Of("main")})
	now(model.Repo{Root: alpha, MainRoot: beta, Remote: model.GitHubRepo(exRepo), Branch: model.Of("main")})
	now(model.Repo{Root: testHome, MainRoot: alpha, Remote: model.GitHubRepo(exRepo), Branch: model.Of("main")})
	// L9: a linked worktree whose common git folder is not named .git (one
	// of a bare repository): git resolves it to itself as its main root.
	now(model.Repo{Root: alpha, MainRoot: alpha, Linked: true, Remote: model.GitHubRepo(exRepo), Branch: model.Of("main")})
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Remote: model.GitHubRepo(exRepo), Branch: model.Of("main")})
	e.repos.mu.Lock()
	e.repos.fail = map[string]bool{alpha: true}
	e.repos.mu.Unlock()
	if err := e.board.StartCheckout(ctx, model.GitHubRepo(exRepo), alpha); !errors.Is(err, ErrNotCheckout) {
		t.Fatalf("no answer from git: %v", err)
	}
}
