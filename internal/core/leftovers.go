package core

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/leftover"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

const (
	// leftoversEvery: how often the repos on the board are looked at again.
	// Leftovers are housekeeping, never urgent.
	leftoversEvery = 10 * time.Minute
	// leftoverTimeout bounds one whole look; each git or gh call has its own.
	leftoverTimeout = 2 * time.Minute
	// leftoversSoonest: a listed session that closed brings the next look
	// forward (its worktree is no longer waiting), but not sooner than this.
	leftoversSoonest = time.Minute
)

// leftoverRepo is one repo to look at, as the board knows it.
type leftoverRepo struct {
	root, projectID string
	// origin is the repo's remote as git names it; remote the same as its
	// forge's addresses carry it (a GitLab subfolder in front), which the
	// evidence is asked about. Zero when unclear.
	origin, remote model.ForgeRepo
	bare           bool              // origin is an ssh, git or scp-like address (model.Repo.RemoteBare)
	ev             source.PREvidence // its forge's evidence; nil when unclear
	// unclear: a repo whose origin has more than one address, one of them
	// on GitHub or GitLab, or a GitLab clone on a host with no yes from
	// glab (not asked yet, the check failed, or no login) while GitLab is
	// on: never looked at, no forge is asked about it, its checkouts are
	// read, and the list says it is incomplete.
	unclear bool
	// checkoutsOnly: a repo on no forge that gives evidence (no forge
	// sitboard knows, or one the user switched off). Nothing from it is
	// offered, and no forge is asked about it; its checkouts are read all
	// the same, so a worktree of another repo that holds one is held back.
	checkoutsOnly bool
	// waitHost: unclear, as a GitLab clone on a host glab has not answered
	// about yet while lookups need it (a check is due or under way): the
	// look waits.
	waitHost bool
	// off: the forges the user switched off when the look started. A fresh
	// origin on one of them is another forge's to Leftovers; one on any
	// other forge sitboard knows was not checked. Shared by every repo of a
	// look.
	off map[model.Forge]bool
}

// leftoverSession is an open session that has nothing left to do: in Idle
// with its turn finished, every pull request it created merged at least
// doneWindow ago, no live workers.
type leftoverSession struct {
	cardID, name, folder string
	idleSince            time.Time
	pr                   model.PullRequest // its newest merged pull request
	prs                  []model.PRRef     // every pull request it created
	root                 string            // its repo's main checkout
	pid                  int               // its process; 0 when unknown
}

// githubEvidenceLocked is GitHub's evidence, nil while GitHub is off or its
// provider gives none. Callers hold b.mu.
func (b *Board) githubEvidenceLocked() source.PREvidence {
	ev, ok := b.opts.PRs.(source.PREvidence)
	if !ok || b.githubOffLocked() {
		return nil
	}
	return ev
}

// gitlabEvidenceLocked is GitLab's evidence, nil while GitLab is off or its
// provider gives none. Callers hold b.mu.
func (b *Board) gitlabEvidenceLocked() source.PREvidence {
	ev, ok := b.opts.GitLab.(source.PREvidence)
	if !ok || b.gitlabOffLocked() {
		return nil
	}
	return ev
}

// githubSwitchedOffLocked: GitHub is off by the user's choice (no GitHub
// provider, or its source off), not merely unusable: gh missing is not
// that. Leftovers takes a GitHub clone for another forge's then, never for
// one not checked. Callers hold b.mu.
func (b *Board) githubSwitchedOffLocked() bool {
	if b.opts.PRs == nil {
		return true
	}
	for _, s := range b.sources {
		if s.Kind == contract.SourceGitHub && s.State == contract.SourceOff {
			return true
		}
	}
	return false
}

// gitlabSwitchedOffLocked: GitLab is off by the user's choice (no GitLab
// source, or --no-gitlab), not merely unusable: glab missing is not that
// (#160 review 3: 18). Callers hold b.mu.
func (b *Board) gitlabSwitchedOffLocked() bool {
	return b.opts.GitLab == nil || b.glBase.Kind == contract.SourceGitLab && b.glBase.State == contract.SourceOff
}

// evidenceForLocked is the evidence for r's forge: GitHub's for a GitHub
// repo, GitLab's for one on a host lookups may go to (providerFor); nil for
// any other. Callers hold b.mu.
func (b *Board) evidenceForLocked(r model.ForgeRepo) source.PREvidence {
	if b.providerFor(r) == nil {
		return nil
	}
	switch r.Forge {
	case model.ForgeGitHub:
		return b.githubEvidenceLocked()
	case model.ForgeGitLab:
		return b.gitlabEvidenceLocked()
	}
	return nil
}

// leftoversStateLocked says whether a look can be made at all: off while
// no forge that can give evidence is on. One whose tool is missing is still
// on, not switched off: its clones are not checked, and the list says so
// (#188 review 1: 7). Callers hold b.mu.
func (b *Board) leftoversStateLocked() contract.LeftoversState {
	_, ghEv := b.opts.PRs.(source.PREvidence)
	_, glEv := b.opts.GitLab.(source.PREvidence)
	if b.opts.Inventory == nil || (!ghEv || b.githubSwitchedOffLocked()) && (!glEv || b.gitlabSwitchedOffLocked()) {
		return contract.LeftoversOff
	}
	for _, s := range b.sources {
		if s.Kind == contract.SourceGit && s.State == contract.SourceMissing {
			return contract.LeftoversNoGit
		}
	}
	return contract.LeftoversReady
}

// startLeftoversLocked starts a look when one is due and none is under way.
// Callers hold b.mu.
func (b *Board) startLeftoversLocked(ctx context.Context, now time.Time) {
	if b.leftoverBusy || b.closed {
		return
	}
	if st := b.leftoversStateLocked(); st != contract.LeftoversReady {
		if b.leftovers.State != st {
			b.leftovers = contract.Leftovers{State: st, Items: []contract.Leftover{}, Held: []contract.HeldCount{}}
		}
		return
	}
	if !b.leftoverAt.IsZero() && !b.leftoversDueLocked(now) {
		return
	}
	repos, sessions, live, unchecked := b.leftoverInputsLocked()
	unread := b.leftoverUnreadLocked()
	scope := b.leftoverScopeLocked()
	if len(repos) == 0 {
		// No repo on the board (yet: they resolve in the background):
		// nothing is left over, and the ten minutes do not start. A folder
		// git has not answered about may be in any repo: not checked.
		partial := len(unread) > 0 || unchecked
		if b.leftovers.State != contract.LeftoversReady || len(b.leftovers.Items) > 0 || len(b.leftovers.Held) > 0 || b.leftovers.Partial != partial {
			b.leftovers = contract.Leftovers{State: contract.LeftoversReady, AsOf: now.UTC(), Items: []contract.Leftover{}, Held: []contract.HeldCount{}, Partial: partial}
		}
		b.leftoverScope = scope // the board as it is now: not due again until it changes
		return
	}
	if slices.ContainsFunc(repos, func(r leftoverRepo) bool { return r.waitHost }) {
		// A GitLab host glab has not answered about yet: the look waits for
		// its answer, and the ten minutes do not start. The list says
		// meanwhile that not everything was checked.
		if b.leftovers.State != contract.LeftoversReady {
			b.leftovers = contract.Leftovers{State: contract.LeftoversReady, AsOf: now.UTC(), Items: []contract.Leftover{}, Held: []contract.HeldCount{}}
		}
		b.leftovers.Partial = true
		return
	}
	b.leftoverAt = now
	b.leftoverSaw = b.mergedPRsLocked()
	b.leftoverScope = scope
	// Every GitLab host's stamp now: a definite no about one found while
	// the look runs drops what it found there.
	stamps := map[string]hostStamp{}
	for h := range b.glHosts {
		stamps[h] = b.hostStampLocked(h)
	}
	b.leftoverBusy = true
	b.resolving.Add(1)
	go func() {
		defer b.resolving.Done()
		// One look for every evidence call in it: an adapter reads what it
		// checks once per look (source.OncePerLook) once for all its clones.
		lctx, cancel := context.WithTimeout(source.WithLook(ctx), leftoverTimeout)
		// A definite no about a GitLab login that evidence finds is applied
		// as it comes, and the board published with what the list held from
		// that login gone (leftoverCoverageLocked), while the look goes on
		// with the other repos (#188 review 1: 9).
		gone := func(host string, err error) {
			b.mu.Lock()
			defer b.mu.Unlock()
			if b.closed || ctx.Err() != nil {
				return
			}
			b.applyLookLogoutLocked(host, err, stamps)
			b.rebuildLocked()
		}
		list := b.lookForLeftovers(lctx, repos, sessions, live, len(unread) > 0, gone)
		cancel()
		list.AsOf = now.UTC()
		list.Partial = list.Partial || unchecked
		b.mu.Lock()
		defer b.mu.Unlock()
		b.leftoverBusy = false
		if b.closed || ctx.Err() != nil {
			return
		}
		if !slices.Equal(b.leftoverScopeLocked(), scope) {
			// A repo joined, left or changed, or git's answer about a folder
			// came or went, while the look ran: it did not see the board as
			// it is now. The next look comes within a minute; until then no
			// row offers a line to copy, as none was checked against it.
			list.Partial = true
			for i := range list.Items {
				it := &list.Items[i]
				it.RemoveCommand, it.NotSafe, it.GitLines = "", "", []string{}
			}
		}
		b.leftoverPRs = map[string][]model.PRRef{}
		for _, s := range sessions {
			b.leftoverPRs[s.cardID] = s.prs
		}
		list = b.withoutRevokedLocked(list, stamps)
		// A session whose merge request stopped being evidence while the
		// look ran (a lookup found its project gone, its login waits for a
		// check: the host's stamp did not move) is not shown, nor its row.
		n := len(list.Items)
		list.Items = slices.DeleteFunc(list.Items, b.sessionEvidenceLostLocked)
		list.Partial = list.Partial || len(list.Items) < n
		b.leftovers = list
		b.leftoverStale = false
		b.leftoverHosts = map[string]hostStamp{}
		for _, r := range repos {
			if st, ok := stamps[r.remote.Host]; ok && r.ev != nil && r.remote.Forge == model.ForgeGitLab {
				b.leftoverHosts[r.remote.Host] = st
			}
		}
		b.leftoverCoverageLocked()
		b.rebuildLocked()
	}()
}

// leftoversDueLocked: ten minutes since the last look, or a minute when a
// session in the list has closed since, the board saw a pull request merge,
// or the repos on the board are not the ones the last look started from.
// Callers hold b.mu.
func (b *Board) leftoversDueLocked(now time.Time) bool {
	gap := since(b.leftoverAt, now)
	return gap >= leftoversEvery || gap >= leftoversSoonest &&
		(b.leftoverStale || b.leftoverSessionGoneLocked() || b.newMergeLocked() || !slices.Equal(b.leftoverScopeLocked(), b.leftoverScope) ||
			slices.ContainsFunc(b.leftovers.Items, b.sessionEvidenceLostLocked))
}

// leftoverUnreadLocked returns the folders of the sessions that are on the
// board, or will be once git answers, that git has not answered about: the
// lookup is still under way (such a session has no card yet), or it failed.
// Such a folder may be in any repo, a GitHub clone too, and any of that
// repo's checkouts may be anywhere: the list is incomplete, and a worktree
// that could hide a checkout is held back. Callers hold b.mu.
func (b *Board) leftoverUnreadLocked() []string {
	var out []string
	for _, s := range b.sessions {
		f := s.Folder
		if _, resolved := b.repos[f]; f != "" && b.onceResolvedLocked(s) && (!resolved || b.repoFailed[f]) {
			out = append(out, f)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// leftoverScopeLocked is what a look covers, sorted: each repo on the board
// as git answered about it (main checkout, origin, whether it is clear, and
// how the origin is reached: plain http, an ssh-like address), and
// each folder git has not answered about. Callers hold b.mu.
func (b *Board) leftoverScopeLocked() []string {
	set := map[string]bool{}
	for _, f := range b.leftoverUnreadLocked() {
		set["unread\x00"+f] = true
	}
	for _, s := range b.sessions {
		f := s.Folder
		if _, resolved := b.repos[f]; !resolved || f == "" || b.repoFailed[f] || b.plain[f] || !b.onceResolvedLocked(s) {
			continue
		}
		r := b.repos[f]
		set[fmt.Sprintf("repo\x00%s\x00%s\x00%s\x00%v\x00%v\x00%v", r.MainRoot, r.Remote.Forge, r.Remote.Key(), r.OriginUnclear, r.RemotePlain, r.RemoteBare)] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// mergedPRsLocked is the set of merged pull requests the board knows, from
// its sessions' lookups. Callers hold b.mu.
func (b *Board) mergedPRsLocked() map[model.PRRef]bool {
	m := map[model.PRRef]bool{}
	for ref, pr := range b.prs {
		if pr.State == model.PRStateMerged {
			m[ref] = true
		}
	}
	return m
}

// newMergeLocked: the board knows of a merged pull request it did not know
// of when the latest look started. Callers hold b.mu.
func (b *Board) newMergeLocked() bool {
	for ref := range b.mergedPRsLocked() {
		if !b.leftoverSaw[ref] {
			return true
		}
	}
	return false
}

// leftoverSessionGoneLocked says whether a session in the latest list has
// ended or left Idle since: the list is out of date. Callers hold b.mu.
func (b *Board) leftoverSessionGoneLocked() bool {
	listed := map[string]bool{}
	for _, it := range b.leftovers.Items {
		for _, p := range it.Parts {
			if p.Kind == contract.LeftoverSession {
				listed[p.CardID] = true
			}
		}
	}
	if len(listed) == 0 {
		return false
	}
	for _, c := range b.view.cards {
		if listed[c.ID] && c.Column == contract.ColumnIdle && c.Agent.Live == contract.Yes {
			delete(listed, c.ID)
		}
	}
	return len(listed) > 0
}

// leftoverInputsLocked collects the repos of the projects on the board, the
// sessions that are leftovers themselves, and the folders of every other
// session and terminal that is open (or may be: liveness unknown), which
// hold the worktrees they sit in. unchecked: a session was left out for a
// GitLab merge request what the board keeps about is no evidence now.
// Callers hold b.mu.
func (b *Board) leftoverInputsLocked() (_ []leftoverRepo, _ []leftoverSession, _ []string, unchecked bool) {
	repos := map[string]leftoverRepo{}
	live := map[string]bool{} // card ids with a live session
	for _, c := range b.view.cards {
		if c.Agent.Live == contract.Yes {
			live[c.ID] = true
		}
	}
	// Workers count from the sessions, not the cards: one outside --roots
	// has no card, and still works for its coordinator. One that may be
	// running (liveness unknown) counts.
	parents := b.parentsLocked()
	hasLiveWorker := map[model.SessionKey]bool{}
	for k, s := range b.sessions {
		if p := parents[k]; p.OK && !s.Ended && (!s.Live.OK || s.Live.V) {
			hasLiveWorker[p.V] = true
		}
	}
	var demand map[string]bool // GitLab hosts lookups need, when asked for
	off := map[model.Forge]bool{model.ForgeGitHub: b.githubSwitchedOffLocked(), model.ForgeGitLab: b.gitlabSwitchedOffLocked()}
	var sessions []leftoverSession
	var sessionKeys []model.SessionKey // each session's, in order
	leftoverKeys := map[model.SessionKey]bool{}
	leftoverTerms := map[string]bool{}
	for _, c := range b.view.cards {
		key, ok := b.cardKeys[c.ID]
		if !ok {
			continue
		}
		s := b.sessions[key]
		repo := b.repoLocked(s.Folder)
		// A repo on a forge that gives evidence: GitHub, or GitLab on a host
		// lookups may go to. One on no forge sitboard knows, or on one the
		// user switched off, is never looked at (nothing is offered for
		// removal), but its checkouts are read all the same: a worktree
		// holding one is held back.
		remote := b.shownRemoteLocked(repo)
		ev := b.evidenceForLocked(remote)
		// A clone of a forge sitboard knows that it cannot ask about now
		// (gh or glab missing, no yes from glab for its host, a plain http
		// GitLab origin): not checked, never clean (#160 review 3: 18, 22).
		known := repo.Remote.Valid() && (repo.Remote.Forge == model.ForgeGitHub || repo.Remote.Forge == model.ForgeGitLab)
		if repo.RemotePlain {
			ev = nil
		}
		unasked := known && ev == nil && !off[repo.Remote.Forge]
		unclear := repo.OriginUnclear || unasked
		waitHost := false
		if _, decided := b.glHosts[repo.Remote.Host]; unasked && repo.Remote.Forge == model.ForgeGitLab && !repo.RemotePlain && !decided &&
			!b.gitlabOffLocked() {
			if demand == nil {
				demand = b.gitlabDemandLocked()
			}
			// Only a host a check is due for: one nothing asks about
			// would keep the look waiting for good, and so would any host
			// while glab is missing (no check runs then).
			waitHost = demand[repo.Remote.Host]
		}
		if filepath.IsAbs(repo.MainRoot) && !b.plain[s.Folder] {
			r := leftoverRepo{root: repo.MainRoot, origin: repo.Remote, remote: remote, bare: repo.RemoteBare, ev: ev, projectID: c.ProjectID,
				unclear: unclear, waitHost: waitHost, checkoutsOnly: ev == nil && !unclear, off: off}
			if r.unclear || r.checkoutsOnly {
				r.origin, r.remote, r.bare, r.ev = model.ForgeRepo{}, model.ForgeRepo{}, false, nil
			}
			was, seen := repos[repo.MainRoot]
			switch {
			case !seen:
			case was.checkoutsOnly != r.checkoutsOnly || was.unclear != r.unclear || was.origin != r.origin || was.bare != r.bare:
				// Two of its folders disagree about its origin (it changed
				// between git's answers): not looked at, not checked.
				r.unclear, r.checkoutsOnly, r.waitHost = true, false, was.waitHost || r.waitHost
				r.origin, r.remote, r.bare, r.ev = model.ForgeRepo{}, model.ForgeRepo{}, false, nil
			default:
				r = was
			}
			repos[repo.MainRoot] = r
		}
		// Every change the session created on a forge that gives evidence:
		// one elsewhere is no proof that the work is merged, so the session
		// is no leftover. Its folder still holds its worktree: it is in
		// liveDirs below.
		var newest model.PullRequest
		merged := false
		if b.allWithEvidenceLocked(s.CreatedPRs) {
			newest, merged = b.allMergedLocked(s.CreatedPRs)
		}
		if !sessionLeftover(c, s.Ended, live[c.ID], hasLiveWorker[key], newest, merged, b.opts.Now()) {
			continue
		}
		sessions = append(sessions, leftoverSession{cardID: c.ID, name: c.Agent.Name, folder: s.Folder,
			idleSince: c.Agent.StatusSince, pr: newest, prs: slices.Clone(s.CreatedPRs), root: repo.MainRoot, pid: s.PID})
		sessionKeys = append(sessionKeys, key)
	}
	// A session is no leftover this time (its folder holds its worktree),
	// and the list is not checked in full, when what the board keeps about
	// one of its GitLab merge requests is no evidence now: its site is one no
	// repo here is asked about, so the list has no generation the page could
	// drop its row by when that login changes (leftoverHosts, #188 review 1:
	// 4); its project was found gone since, its lookup waits for the
	// provider's renewed yes, or its host's login waits for a check (a
	// refused token, a check that got no answer) (#188 review 1: 5).
	sites := map[string]bool{}
	for _, r := range repos {
		if r.ev != nil && r.remote.Forge == model.ForgeGitLab {
			sites[r.remote.Host] = true
		}
	}
	stale := func(ref model.PRRef) bool {
		return ref.Repo.Forge == model.ForgeGitLab && !sites[ref.Repo.Host] || b.gitlabEvidenceLostLocked(ref)
	}
	// A session whose evidence includes a GitLab site and another site too
	// (another forge or host among its own changes, or the origin of the
	// checkout it sits in) could show on that other site's row, which a
	// logout of the GitLab site does not purge: not checked (#188 final
	// check: 3).
	type site struct {
		forge model.Forge
		host  string
	}
	mixed := func(ls leftoverSession) bool {
		at := map[site]bool{}
		gitlab := false
		for _, ref := range ls.prs {
			at[site{ref.Repo.Forge, ref.Repo.Host}] = true
			gitlab = gitlab || ref.Repo.Forge == model.ForgeGitLab
		}
		if r := repos[ls.root]; r.ev != nil {
			at[site{r.remote.Forge, r.remote.Host}] = true
		}
		return gitlab && len(at) > 1
	}
	kept := sessions[:0]
	for i, ls := range sessions {
		if slices.ContainsFunc(ls.prs, stale) || mixed(ls) {
			unchecked = true
			continue
		}
		kept = append(kept, ls)
		leftoverKeys[sessionKeys[i]] = true
		if t := b.sessions[sessionKeys[i]].TerminalID; t != "" {
			leftoverTerms[t] = true
		}
	}
	sessions = kept
	var liveDirs []string
	for k, s := range b.sessions {
		if !s.Ended && s.Folder != "" && !leftoverKeys[k] {
			liveDirs = append(liveDirs, s.Folder)
		}
	}
	for id, t := range b.terminals {
		if t.Folder != "" && !leftoverTerms[id] {
			liveDirs = append(liveDirs, t.Folder)
		}
	}
	slices.Sort(liveDirs)
	out := make([]leftoverRepo, 0, len(repos))
	for _, r := range repos {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, c leftoverRepo) int { return cmp.Compare(a.root, c.root) })
	return out, sessions, liveDirs, unchecked
}

// gitlabEvidenceLostLocked reports whether what the board keeps about
// GitLab merge request ref is no evidence now: its project was found gone,
// its lookup waits for the provider's renewed yes, or its host's login waits
// for a check (a refused token, a check that got no answer). None of these
// moves the host's stamp. Callers hold b.mu.
func (b *Board) gitlabEvidenceLostLocked(ref model.PRRef) bool {
	if ref.Repo.Forge != model.ForgeGitLab {
		return false
	}
	d := b.glHosts[ref.Repo.Host]
	return b.goneRepos[ref.Repo] || b.pending[ref.Repo] || d.at.IsZero() || d.unanswered
}

// sessionEvidenceLostLocked reports whether row it holds a session whose
// own merge requests are no evidence now (gitlabEvidenceLostLocked), by the
// look's sessions (b.leftoverPRs). Such a session was evidence when its look
// started, and may have lost it while the look ran or since (#188 final
// check: 4). Callers hold b.mu.
func (b *Board) sessionEvidenceLostLocked(it contract.Leftover) bool {
	return slices.ContainsFunc(it.Parts, func(p contract.LeftoverPart) bool {
		return p.Kind == contract.LeftoverSession && slices.ContainsFunc(b.leftoverPRs[p.CardID], b.gitlabEvidenceLostLocked)
	})
}

// allWithEvidenceLocked reports whether every change is on a forge that
// gives evidence (evidenceForLocked). Callers hold b.mu.
func (b *Board) allWithEvidenceLocked(refs []model.PRRef) bool {
	return !slices.ContainsFunc(refs, func(r model.PRRef) bool { return b.evidenceForLocked(r.Repo) == nil })
}

// sessionLeftover reports whether the session of card c is a leftover: Idle
// and finished, its terminal live, not ended, without a live worker, and
// every pull request it created merged (merged; newest is the last of them to
// merge) at least doneWindow before now.
func sessionLeftover(c contract.Card, ended, live, liveWorker bool, newest model.PullRequest, merged bool, now time.Time) bool {
	return c.Column == contract.ColumnIdle && c.Agent.Status == contract.AgentStatusFinished && live && !ended && !liveWorker &&
		merged && since(newest.ClosedAt, now) >= doneWindow
}

// allMergedLocked returns the newest of the pull or merge requests a
// session created, when there is at least one and its forge answered each as
// merged with a merge time; one it has no answer for fails. Ones tied to the
// session some other way (its branch) do not count. Callers hold b.mu.
func (b *Board) allMergedLocked(refs []model.PRRef) (model.PullRequest, bool) {
	var newest model.PullRequest
	for _, ref := range refs {
		pr, ok := b.prs[ref]
		if !ok || pr.State != model.PRStateMerged || pr.ClosedAt.IsZero() {
			return model.PullRequest{}, false
		}
		if pr.ClosedAt.After(newest.ClosedAt) {
			newest = pr
		}
	}
	return newest, len(refs) > 0
}

// lookForLeftovers runs git and the forges' tools outside the lock and
// builds the list. unresolved: git has not answered about the folder of some
// session on the board. gone gets each GitLab site whose evidence found
// glab's login gone, with that answer, as it comes; the site is not asked
// again in this look.
func (b *Board) lookForLeftovers(ctx context.Context, repos []leftoverRepo, sessions []leftoverSession, live []string, unresolved bool,
	gone func(host string, err error)) contract.Leftovers {
	list := contract.Leftovers{State: contract.LeftoversReady, Items: []contract.Leftover{}, Held: []contract.HeldCount{}, Partial: unresolved}
	goneHosts := map[string]bool{} // GitLab sites whose login evidence found gone
	var procs []model.Proc
	known := false
	if b.opts.Folders != nil {
		if p, err := b.opts.Folders.Procs(ctx); err == nil {
			procs, known = p, true
		}
	}
	git := &scanGit{RepoInventory: b.opts.Inventory, trees: map[string]treeAnswer{}}
	// Every repo's inventory first: a worktree with a checkout of any of
	// them beneath it is held back.
	invs := make([]*model.RepoInventory, len(repos))
	var checkouts []string
	checkoutsUnknown := unresolved // some repo's checkouts were not all listed
	for i, r := range repos {
		checkouts = append(checkouts, r.root)
		inv, err := git.Inventory(ctx, r.root)
		if err != nil && !inv.WorktreesListed {
			checkoutsUnknown = true
		}
		// The checkouts it registered count even when the rest of it could
		// not be read (a partial clone, say): one may sit inside a worktree
		// of another repo.
		for _, w := range inv.Worktrees {
			checkouts = append(checkouts, w.Path)
		}
		if r.checkoutsOnly {
			// Only its checkouts count: the list is incomplete when they
			// could not all be listed, when git failed before it read origin
			// (which may name a forge now, #188 review 1: 8), or when its
			// origin is now on a forge sitboard knows and the user did not
			// switch off (whatever failed after git read it).
			if err != nil && (!inv.WorktreesListed || !inv.OriginRead) || inv.OriginUnclear || !inv.Origin.IsZero() && !r.off[inv.Origin.Forge] {
				list.Partial = true
			}
			continue
		}
		if err != nil || r.unclear || inv.OriginUnclear || inv.OriginPlain || inv.Origin != r.origin || inv.OriginBare != r.bare {
			// This repo could not be looked at, its origin names more than
			// one repository, or not the one the board asks its forge about
			// (another address, or the same path over the other transport,
			// which under a GitLab subfolder is another project): nothing
			// from it, and the page says so.
			list.Partial = true
			continue
		}
		invs[i] = &inv
	}
	sitters := make([]leftover.Sitter, len(sessions))
	for i, s := range sessions {
		sitters[i] = leftover.Sitter{Dir: s.folder, Own: ownProcs(procs, s.pid)}
	}
	held := map[contract.HeldReason]int{}
	var heldTrees []string // worktrees held back
	type tree struct {
		path string
		item int // index in list.Items
	}
	var trees []tree                           // worktrees listed
	looked := map[string]model.RepoInventory{} // repos looked at in full this time
	itemOf := map[string]int{}                 // clone and pull request -> index in list.Items
	// GitHub's clones first, then the others: GitLab's calls, which may be
	// many and slow, cannot use up the look's time before GitHub is asked
	// (#188 review 1: 11). What the time left no room for makes the list
	// partial (ctx.Err below).
	order := make([]int, len(repos))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(i, j int) int {
		return cmp.Compare(forgeTurn(repos[i].remote.Forge), forgeTurn(repos[j].remote.Forge))
	})
	for _, i := range order {
		r := repos[i]
		if invs[i] == nil {
			continue
		}
		inv := *invs[i]
		names, partial := leftover.Names(inv)
		if len(names) == 0 {
			looked[r.root] = inv
			continue
		}
		gitlab := r.remote.Forge == model.ForgeGitLab
		if gitlab && goneHosts[r.remote.Host] {
			list.Partial = true
			continue
		}
		// Fresh evidence only: the board's own lookups may answer from a
		// cache, or with an older answer while the forge limits the rate.
		ev, err := r.ev.Evidence(ctx, r.remote, names)
		if err != nil {
			list.Partial = true // no answer, no evidence: nothing from this repo
			if gitlab && (errors.Is(err, source.ErrNotLoggedIn) || errors.Is(err, source.ErrTokenRefused) || errors.Is(err, source.ErrLoginChanged)) {
				goneHosts[r.remote.Host] = true
				gone(r.remote.Host, err)
			}
			continue
		}
		// A head whose pull requests the forge may not all have given: merged
		// work on it is held back, and work it does not show at all may be
		// missing from the list.
		partial = partial || len(ev.Incomplete) > 0
		list.Partial = list.Partial || partial || ev.RemoteWithheld
		if ev.RemoteWithheld {
			// Where each branch on the forge points is not passed on: none
			// of them is listed (#188 review 1: 3).
			for k := range ev.PRs {
				ev.PRs[k].HeadRefOID = ""
			}
		}
		if !partial {
			looked[r.root] = inv
		}
		var sit []leftover.Sitter
		for j, s := range sessions {
			if s.root == r.root {
				sit = append(sit, sitters[j])
			}
		}
		items, hs := leftover.Scan(ctx, git, leftover.Repo{Root: r.root, PRs: ev.PRs, Incomplete: ev.Incomplete, Bases: ev.Bases,
			Procs: procs, ProcsKnown: known, Sessions: sit, LiveDirs: live, Checkouts: checkouts, CheckoutsUnknown: checkoutsUnknown}, inv)
		for _, h := range hs {
			held[contract.HeldReason(h.Reason)]++
			heldTrees = append(heldTrees, h.Worktrees...)
		}
		clone, cloneOK := b.exactHomeRel(r.root)
		for _, it := range items {
			// The page shows every path and name exactly; one it could not
			// show so (outside the home folder, or not text) is held back.
			wt, wtOK := b.exactHomeRel(it.Worktree)
			if it.Worktree != "" && !wtOK || it.Branch != "" && (!cloneOK || !utf8.ValidString(it.Branch)) ||
				it.Remote && !utf8.ValidString(it.PR.HeadBranch) {
				held[contract.HeldUnknown]++
				if it.Worktree != "" {
					heldTrees = append(heldTrees, it.Worktree)
				}
				continue
			}
			item := contract.Leftover{ProjectID: r.projectID, PullRequest: pagePR(it.PR), MergedAt: it.PR.ClosedAt.UTC(),
				Parts: []contract.LeftoverPart{}, Waiting: it.Waiting}
			if it.Worktree != "" {
				trees = append(trees, tree{path: it.Worktree, item: len(list.Items)})
				item.Parts = append(item.Parts, contract.LeftoverPart{Kind: contract.LeftoverWorktree, Path: wt, Ignored: it.Ignored})
			}
			if it.Branch != "" {
				item.Parts = append(item.Parts, contract.LeftoverPart{Kind: contract.LeftoverBranch, Branch: it.Branch, Path: clone})
			}
			if it.Remote {
				item.Parts = append(item.Parts, contract.LeftoverPart{Kind: contract.LeftoverRemoteBranch, Branch: it.PR.HeadBranch})
			}
			b.copyLines(&item, it, r.root)
			itemOf[cloneKey(r.root, model.PRRef{Repo: it.PR.Repo, Number: it.PR.Number})] = len(list.Items)
			list.Items = append(list.Items, item)
		}
	}
	// Sessions. The folder a session sits in decides whether it can be
	// closed: a listed worktree (its files were checked) or its repo's clean
	// main checkout on the default branch; one in a held worktree goes with
	// it; any other is held back. Its own pull requests, in its own clone,
	// decide which row it joins: never one it did not create.
	inTree := map[int]int{} // listed worktree's row -> sessions sitting in it
	joined := map[int]int{} // of those, the ones that joined that row
	for _, s := range sessions {
		if slices.ContainsFunc(heldTrees, func(wt string) bool { return under(s.folder, wt) }) {
			continue // its worktree holds work: counted with it
		}
		sitting, best := -1, ""
		for _, t := range trees {
			if under(s.folder, t.path) && len(t.path) > len(best) {
				sitting, best = t.item, t.path
			}
		}
		if sitting < 0 {
			if inv, ok := looked[s.root]; !ok || !b.onCleanDefault(ctx, git, s, inv) {
				held[contract.HeldUnknown]++
				continue
			}
		}
		if sitting >= 0 {
			inTree[sitting]++
		}
		if i, ok := ownRow(s, sitting, itemOf); ok {
			if i == sitting {
				joined[i]++
			}
			parts := list.Items[i].Parts
			n := 0
			for n < len(parts) && parts[n].Kind == contract.LeftoverSession {
				n++
			}
			list.Items[i].Parts = slices.Insert(parts, n, sessionPart(s))
			continue
		}
		pid := ""
		for _, r := range repos {
			if r.root == s.root {
				pid = r.projectID
			}
		}
		itemOf[cloneKey(s.root, model.PRRef{Repo: s.pr.Repo, Number: s.pr.Number})] = len(list.Items)
		list.Items = append(list.Items, contract.Leftover{ProjectID: pid, PullRequest: pagePR(s.pr), MergedAt: s.pr.ClosedAt.UTC(),
			Parts: []contract.LeftoverPart{sessionPart(s)}, GitLines: []string{}})
	}
	for i := range list.Items {
		it := &list.Items[i]
		it.OwnSession = it.Waiting && inTree[i] > 0 && inTree[i] == joined[i]
	}
	for _, r := range contract.HeldReasons {
		if n := held[r]; n > 0 {
			list.Held = append(list.Held, contract.HeldCount{Reason: r, Count: n})
		}
	}
	slices.SortStableFunc(list.Items, func(a, c contract.Leftover) int {
		return cmp.Or(c.MergedAt.Compare(a.MergedAt), cmp.Compare(a.PullRequest.Repo, c.PullRequest.Repo),
			cmp.Compare(a.PullRequest.Number, c.PullRequest.Number))
	})
	// A check with no answer, or the look's own time ran out: not all of it
	// was checked.
	list.Partial = list.Partial || git.unread || ctx.Err() != nil
	return list
}

// applyLookLogoutLocked records what a look's GitLab evidence learned about
// glab's login on host, as the issue lister's answers are: a login gone (the host is
// no longer asked, and what the board keeps from it goes: forgetHostLocked),
// a token GitLab refused (refusedLocked: the name is held and checked
// again), or another account (loginChangedLocked). Each moves the host's
// stamp, so the look's rows from it are not shown (withoutRevokedLocked).
// One about a host decided again since the look started is older than that
// decision and changes nothing. Callers hold b.mu.
func (b *Board) applyLookLogoutLocked(host string, err error, stamps map[string]hostStamp) {
	if st, known := stamps[host]; !known || b.hostStampLocked(host) != st {
		return
	}
	switch {
	case errors.Is(err, source.ErrLoginChanged):
		b.loginChangedLocked(host)
	case errors.Is(err, source.ErrTokenRefused):
		b.refusedLocked(host)
	default:
		b.noteHostLocked(host, err)
	}
}

// leftoverCoverageLocked drops from the published list what a GitLab site
// it asked gave, once that site's login is no longer the one asked (its
// stamp moved: a logout, a refused token, another account, a moved mount),
// it has no yes now, or GitLab is off. What that login said is not shown,
// rows and "nothing there" alike: the list says it is incomplete, and the
// next look comes within a minute (#160 review 3: 24), and the site leaves
// Snapshot.GitLabGenerations, for the page to drop what it holds from that
// login (#160 review 3: 4). The held counts are summed across sites, so
// they all go with it until the next look (#188 review 1: 10). Callers hold
// b.mu.
func (b *Board) leftoverCoverageLocked() {
	for host, st := range b.leftoverHosts {
		if !b.gitlabOffLocked() && b.glHosts[host].ok && b.hostStampLocked(host) == st {
			continue
		}
		delete(b.leftoverHosts, host)
		b.leftovers.Items = slices.DeleteFunc(slices.Clone(b.leftovers.Items), func(it contract.Leftover) bool {
			return it.PullRequest.Forge == contract.ForgeGitLab && it.PullRequest.Host == host
		})
		b.leftovers.Held = []contract.HeldCount{}
		b.leftovers.Partial, b.leftoverStale = true, true
	}
}

// withoutRevokedLocked is a look's list without the rows from a GitLab host
// lookups may not go to now, or whose stamp changed since the look started
// (stamps): a login found gone meanwhile, even one back since, or GitLab
// switched off and on. What was learned under that login is not shown; the
// next look asks again. Callers hold b.mu.
func (b *Board) withoutRevokedLocked(list contract.Leftovers, stamps map[string]hostStamp) contract.Leftovers {
	list.Items = slices.DeleteFunc(list.Items, func(it contract.Leftover) bool {
		if it.PullRequest.Forge != contract.ForgeGitLab {
			return false
		}
		st, ok := stamps[it.PullRequest.Host]
		return !ok || b.gitlabOffLocked() || !b.glHosts[it.PullRequest.Host].ok || b.hostStampLocked(it.PullRequest.Host) != st
	})
	return list
}

// ownRow is the row a session joins: one of a pull request it created, in
// its own clone. The row of the worktree it sits in comes first, then the
// one of its newest merged pull request, then the first of the others.
func ownRow(s leftoverSession, sitting int, itemOf map[string]int) (int, bool) {
	rows := map[int]bool{}
	for _, ref := range s.prs {
		if i, ok := itemOf[cloneKey(s.root, ref)]; ok {
			rows[i] = true
		}
	}
	if rows[sitting] {
		return sitting, true
	}
	if i, ok := itemOf[cloneKey(s.root, model.PRRef{Repo: s.pr.Repo, Number: s.pr.Number})]; ok && rows[i] {
		return i, true
	}
	if len(rows) == 0 {
		return 0, false
	}
	return slices.Min(slices.Collect(maps.Keys(rows))), true
}

// ownProcs are the processes that are a session's: its own (pid), every one
// it started, and the one that started it (its shell). None when its process
// is not among procs.
func ownProcs(procs []model.Proc, pid int) map[int]bool {
	own := map[int]bool{}
	children := map[int][]int{}
	parent, found := 0, false
	for _, p := range procs {
		children[p.PPID] = append(children[p.PPID], p.PID)
		if p.PID == pid {
			parent, found = p.PPID, true
		}
	}
	if pid <= 0 || !found {
		return own
	}
	if parent > 1 {
		own[parent] = true
	}
	own[pid] = true
	for queue := []int{pid}; len(queue) > 0; queue = queue[1:] {
		for _, c := range children[queue[0]] {
			if !own[c] {
				own[c] = true
				queue = append(queue, c)
			}
		}
	}
	return own
}

// scanGit is the inventory for one look: each checkout's status is read
// once, however many sessions sit in it.
type scanGit struct {
	source.RepoInventory
	trees map[string]treeAnswer
	// unread: a check got no answer: a worktree's files could not be read,
	// or a call ran out of time. What it would have decided is held back,
	// and the list is incomplete.
	unread bool
}

type treeAnswer struct {
	st  model.TreeStatus
	err error
}

func (g *scanGit) TreeStatus(ctx context.Context, dir string) (model.TreeStatus, error) {
	if a, ok := g.trees[dir]; ok {
		return a.st, a.err
	}
	st, err := g.RepoInventory.TreeStatus(ctx, dir)
	g.trees[dir] = treeAnswer{st: st, err: err}
	g.unread = g.unread || err != nil
	return st, err
}

// IsAncestor: a commit that is not in the repo is an answer (the scan holds
// that work back as unknown); a call cut short is none.
func (g *scanGit) IsAncestor(ctx context.Context, root, a, b string) (bool, error) {
	yes, err := g.RepoInventory.IsAncestor(ctx, root, a, b)
	g.unread = g.unread || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
	return yes, err
}

// onCleanDefault: the session's folder is in its repo's main checkout (no
// linked worktree inside it holds the folder), which is on the default branch
// its pull request merged into, at the tip the inventory saw, with no
// operation under way and clean files.
func (b *Board) onCleanDefault(ctx context.Context, git source.RepoInventory, s leftoverSession, inv model.RepoInventory) bool {
	var w model.Worktree
	for _, c := range inv.Worktrees {
		if under(s.folder, c.Path) && len(c.Path) > len(w.Path) {
			w = c
		}
	}
	branch, ok := w.Branch.Get()
	if !w.Main || !ok || w.Operation || len(w.Busy) > 0 || !s.pr.BaseIsDefault || branch != s.pr.BaseBranch {
		return false
	}
	tip := ""
	for _, br := range inv.Branches {
		if br.Name == branch {
			tip = br.Tip
		}
	}
	st, err := git.TreeStatus(ctx, w.Path)
	return err == nil && st.Clean && tip != "" && st.Top == w.Path && st.GitDir == inv.CommonDir &&
		st.CommonDir == inv.CommonDir && st.Head == "refs/heads/"+branch && st.Tip == tip
}

// exactHomeRel is homeRel without any cleaning, for a path the reader must
// tell from every other: ok is false for a path outside the home folder
// (homeRel would show its base name only) or one that is not valid UTF-8.
func (b *Board) exactHomeRel(p string) (string, bool) {
	if p == "" || !utf8.ValidString(p) || b.home == "" || b.home == "." || b.home == "/" {
		return "", false
	}
	p = filepath.Clean(p)
	if !under(p, b.home) {
		return "", false
	}
	if p == b.home {
		return "~", true
	}
	rel, err := filepath.Rel(b.home, p)
	if err != nil {
		return "", false
	}
	return "~/" + filepath.ToSlash(rel), true
}

// cloneKey names a pull request in one clone.
func cloneKey(root string, ref model.PRRef) string {
	return root + "\x00" + ref.Key()
}

func sessionPart(s leftoverSession) contract.LeftoverPart {
	return contract.LeftoverPart{Kind: contract.LeftoverSession, CardID: s.cardID, Name: s.name, IdleSince: s.idleSince.UTC()}
}

// Leftovers returns the latest list.
func (b *Board) Leftovers(context.Context) (contract.Leftovers, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.leftoverCoverageLocked()
	l := b.leftovers
	l.GitLabGenerations = b.gitlabGenerationsLocked() // its GitLab rows hold under the logins now (leftoverCoverageLocked)
	if l.State == "" {
		l.State = contract.LeftoversLoading
	}
	l.Items = slices.Clone(l.Items)
	if l.Items == nil {
		l.Items = []contract.Leftover{}
	}
	if l.Held == nil {
		l.Held = []contract.HeldCount{}
	}
	return l, nil
}

// forgeTurn is a forge's place in a look's order: GitHub's clones first.
func forgeTurn(f model.Forge) int {
	if f == model.ForgeGitHub {
		return 0
	}
	return 1
}
