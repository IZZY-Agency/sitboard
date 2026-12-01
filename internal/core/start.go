package core

import (
	"context"
	"math"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/app"
	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/model"
)

// Starting an agent on an issue (#34): the page names the issue and a
// project; the board says where the agent starts, from what it holds itself.
// The page never sends a folder.

// Errors StartFolder returns besides ErrBadIssue, ErrUnknownRepo,
// ErrStaleIssues and ErrUnknownProject.
var (
	ErrUnknownIssue = app.ErrUnknownIssue
	ErrAgentSeen    = app.ErrAgentSeen
	ErrNotCheckout  = app.ErrNotCheckout
)

// StartFolder resolves the folder an agent on issue number of repo starts in
// (see app.Board).
func (b *Board) StartFolder(repo model.ForgeRepo, listKey string, number int, projectID string) (string, error) {
	if number < 1 || number > math.MaxInt32 {
		return "", ErrBadIssue
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := b.issueKey(repo)
	known := false
	for _, r := range b.issueReposLocked() {
		if b.issueKey(r) == key {
			known = true
			break
		}
	}
	if !known {
		return "", ErrUnknownRepo
	}
	// The key the list serves now (on GitLab with its mount), which is also
	// the key of a project that is a checkout of repo. A start from a list
	// served under another key is stale: the address is another project now.
	served := b.servedKeyLocked(repo)
	if listKey != served {
		return "", ErrStaleIssues
	}
	if !b.listedLocked(key, number) {
		return "", ErrUnknownIssue
	}
	if len(b.issueLinks[issueRef{key, number}]) > 0 {
		return "", ErrAgentSeen
	}
	var project *contract.Project
	for i := range b.view.projects {
		if b.view.projects[i].ID == projectID {
			project = &b.view.projects[i]
			break
		}
	}
	if project == nil {
		return "", ErrUnknownProject
	}
	if project.IssuesKey == "" || project.IssuesKey != served {
		return "", ErrNotCheckout
	}
	for _, r := range b.repos {
		if contract.ProjectID(r.MainRoot) == projectID {
			return r.MainRoot, nil
		}
	}
	return "", ErrUnknownProject
}

// listedLocked says whether number is a listed row of the repository key
// names (its issueKey): the rows linkIssuesLocked links and counts. Callers
// hold b.mu.
func (b *Board) listedLocked(key model.ForgeRepo, number int) bool {
	ri, ok := b.issues[key]
	if !ok || ri.State != model.RepoIssuesOK {
		return false
	}
	n := 0
	for _, is := range ri.List {
		if is.Number <= 0 {
			continue
		}
		if n == model.MaxRepoIssues {
			break
		}
		n++
		if is.Number == number {
			return true
		}
	}
	return false
}

// StartTmux returns the socket of the tmux server of the card in tmux that
// was active last (see app.Board).
func (b *Board) StartTmux() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var best model.SessionFact
	found := false
	for _, key := range b.cardKeys {
		s := b.sessions[key]
		if !s.Tmux.Valid() {
			continue
		}
		if !found || s.LastActivity.After(best.LastActivity) ||
			s.LastActivity.Equal(best.LastActivity) && s.Tmux.Socket < best.Tmux.Socket {
			best, found = s, true
		}
	}
	if !found {
		return ""
	}
	return best.Tmux.Socket
}

// StartCheckout asks git about folder again, now (see app.Board): it must be
// a main checkout (git's folder for it the common one) of repo by origin.
// The board lock is not held while git answers.
func (b *Board) StartCheckout(ctx context.Context, repo model.ForgeRepo, folder string) error {
	if b.opts.Repos == nil {
		return ErrNotCheckout
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got, err := b.opts.Repos.Resolve(ctx, folder)
	if err != nil || got.Root != folder || got.MainRoot != folder || got.Linked {
		return ErrNotCheckout
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	// The origin as the board's projects read it: on GitLab, an ssh address
	// gets the host's mount in front, as the served key carries it.
	if b.issueKey(b.shownRemoteLocked(got)) != b.issueKey(repo) {
		return ErrNotCheckout
	}
	return nil
}
