package core

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/app"
	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/state"
)

// Pinned issues (0.6.0, #31): the owner pins an issue of a repository the
// board asks issues about; the state file keeps it (state.Store.Pins), keyed
// by the repository as pinRepoLocked names it. A GitHub key is b.issueKey's
// spelling, so "Org/Repo" and "org/repo" name one pin:
// "github|github.com|org/repo#145". A GitLab key (#182) holds the site (host
// with its web port) and the mount exactly as the host's login check gave
// it, apart from the path under the mount, in lower case:
// "gitlab|git.example.com:8443/GitLab|group/app#7" for a GitLab under
// /GitLab; without a mount, "gitlab|gitlab.com/|group/app#7". So a pin made
// under one mount is dormant while the host's mount is another (kept, not
// shown, not asked) and never names the project the same address is under
// the other mount. A 0.6.0 key (the mount inside the path) is bound at the
// first login yes for its site (bindLegacyPinsLocked). A pinned issue among
// the listed rows is marked there and
// leads them; one outside them is served in RepoIssues.Pinned as the forge
// last answered it when asked by number (pinlookup.go): its title, labels,
// milestone and state, open or closed. With no such answer (not asked yet,
// no answer, unseen: left out of a GitLab answer, or a forge that cannot
// ask) it has its number and address only,
// and no state (the page words it "pinned · not in the listed 30"), unless
// the forge reported it closed before (state.Store.PinsClosed): then
// "closed".
//
// Issues (core/issues.go) applies pinnedRowsLocked to each repository's
// answer before it caches it, and sets Unsaved from pinsUnsavedLocked on
// every answer.

// ErrUnknownRepo, ErrStaleIssues, ErrBadIssue and ErrTooManyPins are what
// SetIssuePin refuses.
var (
	ErrUnknownRepo = app.ErrUnknownRepo
	ErrStaleIssues = app.ErrStaleIssues
	ErrBadIssue    = app.ErrBadIssue
	ErrTooManyPins = app.ErrTooManyPins
)

// errNoStore: a board built with no state store has nowhere to keep a pin.
var errNoStore = errors.New("core: no state store to keep pins in")

// pinRepo is a repository as its pins' keys name it: state.PinKey's forge,
// host and path.
type pinRepo struct{ forge, host, path string }

// pinRepoOfKey is the repository and number of a pin key; ok is false for a
// key not in state.PinKey's form.
func pinRepoOfKey(key string) (pinRepo, int, bool) {
	forge, host, path, n, ok := state.ParsePinKey(key)
	return pinRepo{forge, host, path}, n, ok
}

// pinRepoLocked is repo as its pins' keys name it: a GitHub repository as
// b.issueKey spells it; a GitLab project as its site and the mount of its
// host's login yes (state.GitLabPinHost), apart from its path under that
// mount, in lower case. ok is false for a GitLab project whose host has no
// yes now, or whose path is not under that mount (another spelling of it,
// which the adapter refuses): it has no pins. Callers hold b.mu.
func (b *Board) pinRepoLocked(repo model.ForgeRepo) (pinRepo, bool) {
	switch repo.Forge {
	case model.ForgeGitHub:
		k := b.issueKey(repo)
		return pinRepo{string(k.Forge), k.Host, k.Path}, true
	case model.ForgeGitLab:
		d := b.glHosts[repo.Host]
		if !d.ok {
			return pinRepo{}, false
		}
		path := repo.Path
		if d.sub != "" {
			rest, under := strings.CutPrefix(path, d.sub+"/")
			if !under {
				return pinRepo{}, false
			}
			path = rest
		}
		return pinRepo{string(repo.Forge), state.GitLabPinHost(repo.Host, d.sub), strings.ToLower(path)}, true
	}
	return pinRepo{}, false
}

// pinKeyOfLocked is the state file's key for issue n of repo (pinRepoLocked),
// "" when repo has no pins. Callers hold b.mu.
func (b *Board) pinKeyOfLocked(repo model.ForgeRepo, n int) string {
	pr, ok := b.pinRepoLocked(repo)
	if !ok {
		return ""
	}
	return state.PinKey(pr.forge, pr.host, pr.path, n)
}

// legacyPinRepoLocked is repo as a 0.6.0 key names it (r1 F3): its site
// alone, then its full path as the board spells it (issueKey). Only a
// GitLab project has one. Callers hold b.mu.
func (b *Board) legacyPinRepoLocked(repo model.ForgeRepo) (pinRepo, bool) {
	if repo.Forge != model.ForgeGitLab {
		return pinRepo{}, false
	}
	return pinRepo{string(repo.Forge), repo.Host, b.issueKey(repo).Path}, true
}

// legacyPinKeyLocked is the 0.6.0 key of issue n of repo when it is pinned
// now, "" otherwise. Callers hold b.mu.
func (b *Board) legacyPinKeyLocked(repo model.ForgeRepo, n int) string {
	pr, ok := b.legacyPinRepoLocked(repo)
	if !ok || b.opts.State == nil {
		return ""
	}
	key := state.PinKey(pr.forge, pr.host, pr.path, n)
	if _, pinned := b.opts.State.Pins()[key]; !pinned {
		return ""
	}
	return key
}

// bindLegacyPinsLocked binds each 0.6.0 GitLab pin (a key whose host part is
// the site alone: state.SplitGitLabPinHost) of a site with a login yes now at
// its root, when its path has one reading (r1 F3): 0.6.0 wrote the full path
// with the mount unknown, and a project path has at least two segments, so
// only a two-segment path in lower case is surely a root project. One write.
// Any other key stays as it is: it is never asked from GitLab, and shows its
// number and link on the project of that full path (pinnedRowsLocked) until
// unpinned. A failed write is logged, and tried again at the next yes. A
// look under way says nothing about a pin bound meanwhile
// (pinChangedLocked). Callers hold b.mu.
func (b *Board) bindLegacyPinsLocked() {
	if b.opts.State == nil {
		return
	}
	moves := map[string]string{}
	for key := range b.opts.State.Pins() {
		pr, n, ok := pinRepoOfKey(key)
		if !ok || pr.forge != string(model.ForgeGitLab) {
			continue
		}
		site, _, legacy := state.SplitGitLabPinHost(pr.host)
		d := b.glHosts[site]
		if !legacy || !d.ok {
			continue
		}
		rest := pr.path
		if d.sub != "" || strings.Count(rest, "/") != 1 || rest != strings.ToLower(rest) {
			continue // more than one reading, or not a key 0.6.0 wrote at the root
		}
		if first, second, _ := strings.Cut(rest, "/"); first == "" || second == "" {
			continue
		}
		moves[key] = state.PinKey(pr.forge, state.GitLabPinHost(site, ""), rest, n)
	}
	if len(moves) == 0 {
		return
	}
	b.writeMu.Lock()
	err := b.opts.State.RekeyPins(moves)
	b.writeMu.Unlock()
	if err != nil {
		logf("could not save the mount of %d pinned GitLab issue(s) from 0.6.0: %v", len(moves), err)
		return
	}
	for _, to := range moves {
		b.pinChangedLocked(to, true)
	}
}

// SetIssuePin pins or unpins issue number of repo (see app.Board), pressed
// on a list served with key: under b.mu, the one write is refused when key
// is not repo's servedKeyLocked now (a GitLab mount changed since, so the
// same address is another project, r1 F5). legacy names the 0.6.0 key left
// as it is (bindLegacyPinsLocked), its own row, and only that key (r2 1):
// an unpin never falls through from one of the two to the other. The state
// file is written first; when that fails nothing changes. A change bumps
// the issues revision, so the page fetches the list again.
func (b *Board) SetIssuePin(repo model.ForgeRepo, number int, pinned bool, key string, legacy bool) error {
	if number < 1 || number > math.MaxInt32 || (legacy && pinned) {
		return ErrBadIssue // a 0.6.0 pin can only be unpinned
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	known := false
	for _, r := range b.issueReposLocked() {
		if b.issueKey(r) == b.issueKey(repo) {
			repo, known = r, true
			break
		}
	}
	if !known {
		return ErrUnknownRepo
	}
	if key != b.servedKeyLocked(repo) {
		return ErrStaleIssues
	}
	if b.opts.State == nil {
		return errNoStore
	}
	pin := b.pinKeyOfLocked(repo, number)
	if legacy {
		if pin = b.legacyPinKeyLocked(repo, number); pin == "" {
			return nil // unpinned already
		}
	}
	if pin == "" {
		return ErrUnknownRepo // a GitLab project outside its host's mount
	}
	if _, had := b.opts.State.Pins()[pin]; had == pinned {
		return nil // nothing changes
	}
	b.writeMu.Lock()
	err := b.opts.State.SetPin(pin, pinned, b.now())
	b.writeMu.Unlock()
	if errors.Is(err, state.ErrTooManyPins) {
		return ErrTooManyPins
	}
	if err != nil {
		return err
	}
	b.pinChangedLocked(pin, pinned) // an answer asked before says nothing about it now
	if !legacy {
		b.forgetPinAnswerLocked(repo, number) // nor do the details of an earlier pin of it
	}
	b.issuesRev++ // what GET /api/v1/issues answers changed
	b.rebuildLocked()
	return nil
}

// pinsUnsavedLocked: the pins live in memory only (--no-state, a state file
// that could not be written at start, or no store at all). Callers hold b.mu.
func (b *Board) pinsUnsavedLocked() bool {
	return b.opts.State == nil || b.opts.State.InMemory()
}

// pinnedRowsLocked marks the pinned rows of listed (repo's listed issues)
// Pinned and moves them first, keeping the order within each part, and
// returns repo's pinned issues outside listed, each as the latest answer
// kept for repo says it was (none for a gone one), and a row of its own for
// each 0.6.0 key left as it is (bindLegacyPinsLocked, r2 1, 2): Legacy,
// number and link only, also when listed holds its number, which it never
// marks (it may be another mount's issue of that number). Most recently
// pinned first; never nil. Callers hold b.mu.
func (b *Board) pinnedRowsLocked(repo model.ForgeRepo, listed []contract.OpenIssue) []contract.OpenIssue {
	out := []contract.OpenIssue{}
	if b.opts.State == nil {
		return out
	}
	pins, closed := b.opts.State.Pins(), b.opts.State.PinsClosed()
	k := b.issueKey(repo)
	pr, ok := b.pinRepoLocked(repo)
	lr, lok := b.legacyPinRepoLocked(repo)
	if !ok && !lok {
		return out
	}
	// number -> when pinned, of repo's own pins (at) and of its 0.6.0 keys
	// left as they are (old), which are never asked.
	at, old := map[int]time.Time{}, map[int]time.Time{}
	for key, t := range pins {
		of, n, valid := pinRepoOfKey(key)
		switch {
		case !valid:
		case ok && of == pr && t.After(at[n]):
			at[n] = t
		case lok && of == lr && t.After(old[n]):
			old[n] = t
		}
	}
	if len(at) == 0 && len(old) == 0 {
		return out
	}
	inList := map[int]bool{}
	for i := range listed {
		if _, ok := at[listed[i].Number]; ok {
			listed[i].Pinned = true
			inList[listed[i].Number] = true
		}
	}
	slices.SortStableFunc(listed, func(x, y contract.OpenIssue) int {
		switch {
		case x.Pinned == y.Pinned:
			return 0
		case x.Pinned:
			return -1
		}
		return 1
	})
	path := pagePath(repo.Path)
	answered := map[int]model.PinnedIssue{}
	if ri := b.issues[k]; ri.State == model.RepoIssuesOK {
		for _, p := range ri.Pinned {
			answered[p.Number] = p
		}
	}
	bare := func(n int) contract.OpenIssue {
		row := contract.OpenIssue{Number: n, Labels: []string{}, Agents: []contract.IssueAgent{}, Pinned: true}
		if path != "" {
			row.URL = model.ForgeIssueURL(repo, n)
		}
		return row
	}
	for n := range old {
		row := bare(n)
		row.Legacy = true
		out = append(out, row)
	}
	for n := range at {
		if inList[n] {
			continue
		}
		row := bare(n)
		if _, ok := closed[b.pinKeyOfLocked(repo, n)]; ok {
			row.State = contract.OpenIssueClosed
		}
		if p, ok := answered[n]; ok && p.Number == n && (p.State == model.PinOpen || p.State == model.PinClosed) {
			// The same cleaning and caps as a listed row (pageRepoIssues).
			if rows := pageRepoIssues(repo, "", model.RepoIssues{State: model.RepoIssuesOK, List: []model.OpenIssue{p.OpenIssue}}).Issues; len(rows) == 1 {
				row = rows[0]
				row.Agents, row.Pinned, row.State = []contract.IssueAgent{}, true, contract.OpenIssueOpen
				if p.State == model.PinClosed {
					row.State = contract.OpenIssueClosed
				}
			}
		}
		out = append(out, row)
	}
	when := func(r contract.OpenIssue) time.Time {
		if r.Legacy {
			return old[r.Number]
		}
		return at[r.Number]
	}
	slices.SortFunc(out, func(x, y contract.OpenIssue) int {
		legacyLast := func(r contract.OpenIssue) int {
			if r.Legacy {
				return 1
			}
			return 0
		}
		return cmp.Or(when(y).Compare(when(x)), cmp.Compare(x.Number, y.Number), cmp.Compare(legacyLast(x), legacyLast(y)))
	})
	return out
}
