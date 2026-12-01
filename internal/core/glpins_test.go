package core

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
	"github.com/IZZY-Agency/sitboard/internal/state"
)

// glPinEnv is a board with one GitLab checkout of full on glHost, glab's
// subfolder for glHost set to sub, after the host check and a look.
func glPinEnv(t *testing.T, full model.ForgeRepo, sub string, before func(*testEnv)) (*testEnv, *fakeGitLab) {
	t.Helper()
	gl := &fakeIssues{by: map[model.ForgeRepo]model.RepoIssues{full: sampleIssues(full, 2, 6, 5)}}
	e, glab := newGitLabEnvWith(t, func(o *Options) {
		o.Issues = map[model.Forge]source.IssueLister{model.ForgeGitLab: gl}
	})
	if sub != "" {
		glab.subs = map[string]string{glHost: sub}
	}
	if before != nil {
		before(e)
	}
	e.repos.set("/work/p", model.Repo{Root: "/work/p", MainRoot: "/work/p", Remote: full, Branch: model.Of("main")})
	s := busySession("s", tNow)
	s.Folder = "/work/p"
	e.board.applySync(s)
	e.board.tick() // the host check
	e.clock.Set(tNow.Add(contract.IssuesFreshFor))
	e.board.tick() // the look
	return e, glab
}

// setSub changes glab's subfolder for glHost and lets the board's next host
// check read it.
func setSub(e *testEnv, glab *fakeGitLab, sub string) {
	glab.hmu.Lock()
	if glab.subs == nil {
		glab.subs = map[string]string{}
	}
	glab.subs[glHost] = sub
	glab.hmu.Unlock()
	e.clock.Set(e.clock.Now().Add(hostEvery + time.Second))
	e.board.tick()
}

// A GitLab pin keeps the site and mount apart from the project's path under
// the mount (#182). A pin under /tools and the pin of the same address once
// GitLab is at the site's root (the project "tools/group/app") are two pins:
// each one is dormant while the other mount is current, kept and never
// shown, and comes back with its mount.
func TestAGitLabPinUnderAMountIsNotTheRootProjectsPin(t *testing.T) {
	full := model.GitLabRepo(glHost, "tools/group/app")
	e, glab := glPinEnv(t, full, "tools", nil)
	pinnedNow := func() []int {
		t.Helper()
		_, p := pinnedRowsOf(t, e.board, full)
		return numbers(p)
	}
	if err := setPin(e.board, full, 900, true); err != nil {
		t.Fatal(err)
	}
	mounted := state.PinKey("gitlab", state.GitLabPinHost(glHost, "tools"), "group/app", 900)
	root := state.PinKey("gitlab", state.GitLabPinHost(glHost, ""), "tools/group/app", 900)
	if got := e.state.Pins(); len(got) != 1 || got[mounted].IsZero() {
		t.Fatalf("pins %v", got)
	}
	if got := pinnedNow(); !slices.Equal(got, []int{900}) {
		t.Fatalf("pinned %v", got)
	}

	setSub(e, glab, "") // the same address is now the root project tools/group/app
	if got := pinnedNow(); len(got) != 0 {
		t.Fatalf("the pin under /tools shows on the root project: %v", got)
	}
	if got := e.state.Pins(); len(got) != 1 || got[mounted].IsZero() {
		t.Fatalf("the dormant pin was not kept: %v", got)
	}
	if err := setPin(e.board, full, 900, true); err != nil {
		t.Fatal(err)
	}
	if got := e.state.Pins(); len(got) != 2 || got[root].IsZero() {
		t.Fatalf("the root project's pin: %v", got)
	}

	setSub(e, glab, "tools")
	if got := pinnedNow(); !slices.Equal(got, []int{900}) {
		t.Fatalf("back under /tools: pinned %v", got)
	}
	if err := setPin(e.board, full, 900, false); err != nil {
		t.Fatal(err)
	}
	if got := e.state.Pins(); len(got) != 1 || got[root].IsZero() {
		t.Fatalf("unpinning under /tools touched the root project's pin: %v", got)
	}
}

// A 0.6.0 GitLab pin (its key has the site alone and the full path, the
// mount 0.6.0 had unknown) is bound at the first login yes for its site only
// when its path has one reading: two segments (a project path has at least
// two), at the root. One write, its time kept. Any longer path could be a
// project under a mount or a nested group at the root, so the key stays as
// it is (r1 F3), and shows its number and link on the project of that full
// path; so does any key of a site with no yes, or one 0.6.0 could not have
// written for the project.
func TestA060GitLabPinIsBoundAtTheFirstLoginYes(t *testing.T) {
	legacy := func(site, path string, n int) string { return state.PinKey("gitlab", site, path, n) }
	at := tNow.Add(-time.Hour)
	for _, c := range []struct {
		name  string
		sub   string
		full  string
		moved map[string]string // legacy key -> bound key
		kept  []string          // legacy keys left as they are
		shown []int
	}{
		{
			name: "under a mount", sub: "tools", full: "tools/group/app",
			moved: map[string]string{},
			kept: []string{
				legacy(glHost, "tools/group/app", 900), // or the root project tools/group/app
				legacy(glHost, "tools/app", 2),         // a root project only
				legacy(glHost, "elsewhere/app", 3),
				legacy(glHost, "tools/Group/app", 4),
				legacy("other.example.com", "tools/group/app", 1),
			},
			shown: []int{900},
		},
		{
			name: "at the root", sub: "", full: "group/app",
			moved: map[string]string{
				legacy(glHost, "group/app", 7): state.PinKey("gitlab", glHost+"/", "group/app", 7),
			},
			kept:  []string{legacy(glHost, "Tools/group/app", 8), legacy(glHost, "team/group/app", 9)},
			shown: []int{7},
		},
		{
			name: "a nested group at the root", sub: "", full: "team/group/app",
			moved: map[string]string{},
			kept:  []string{legacy(glHost, "team/group/app", 11)}, // or team + group/app
			shown: []int{11},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			full := model.GitLabRepo(glHost, c.full)
			e, _ := glPinEnv(t, full, c.sub, func(e *testEnv) {
				for k := range c.moved {
					if err := e.state.SetPin(k, true, at); err != nil {
						t.Fatal(err)
					}
				}
				for _, k := range c.kept {
					if err := e.state.SetPin(k, true, at); err != nil {
						t.Fatal(err)
					}
				}
			})
			got := e.state.Pins()
			if len(got) != len(c.moved)+len(c.kept) {
				t.Fatalf("pins %v", got)
			}
			for from, to := range c.moved {
				if !got[to].Equal(at) {
					t.Errorf("%s was not bound to %s: %v", from, to, got)
				}
			}
			for _, k := range c.kept {
				if !got[k].Equal(at) {
					t.Errorf("%s did not stay: %v", k, got)
				}
			}
			if _, p := pinnedRowsOf(t, e.board, full); !slices.Equal(numbers(p), c.shown) {
				t.Fatalf("pinned rows %v", numbers(p))
			}
		})
	}
}

// A login yes whose mount the provider no longer has current when the board
// reads it is no answer: an unknown mount is never taken for the site's
// root, where a pin would get another project's identity.
func TestAYesWithNoCurrentMountIsNoAnswer(t *testing.T) {
	e, glab := newGitLabEnv(t)
	glab.subs = map[string]string{glHost: "tools"}
	glab.noMount = map[string]bool{glHost: true}
	e.board.mu.Lock()
	d := e.board.noteHostLocked(glHost, nil)
	e.board.mu.Unlock()
	if d.ok || !d.unanswered {
		t.Fatalf("no current mount: %+v", d)
	}
	glab.hmu.Lock()
	glab.noMount = nil
	glab.hmu.Unlock()
	e.board.mu.Lock()
	d = e.board.noteHostLocked(glHost, nil)
	e.board.mu.Unlock()
	if !d.ok || d.sub != "tools" || d.unanswered {
		t.Fatalf("current mount: %+v", d)
	}
}

// A GitLab checkout whose path is not under its host's mount (another
// spelling of it, a project the adapter refuses) has no pin identity: a pin
// on it is ErrUnknownRepo and writes nothing.
func TestAGitLabProjectOutsideItsMountTakesNoPin(t *testing.T) {
	outside := model.GitLabRepo(glHost, "Tools/group/app")
	e, _ := glPinEnv(t, outside, "tools", nil)
	if err := setPin(e.board, outside, 5, true); !errors.Is(err, ErrUnknownRepo) {
		t.Fatalf("err %v", err)
	}
	if got := e.state.Pins(); len(got) != 0 {
		t.Fatalf("pins %v", got)
	}
}

// An issue GitLab leaves out of a pins answer (not found, or not visible to
// the login: a confidential one) is unseen (#182): its row drops what an
// earlier answer said and keeps its number and link only, the page's
// "pinned · not in the listed 30"; the pin stays, with no closed mark. A
// later answer that does list it shows it again. Dropping the details is a
// purge; saying unseen again is no change.
func TestAnUnseenGitLabPinKeepsItsRowAndItsPin(t *testing.T) {
	repo := model.GitLabRepo(glHost, "group/app")
	listed := sampleIssues(repo, 2, 3)
	gl := &pinLister{by: map[model.ForgeRepo]model.RepoIssues{repo: listed}}
	e, _ := newGitLabEnvWith(t, func(o *Options) {
		o.Issues = map[model.Forge]source.IssueLister{model.ForgeGitLab: gl}
	})
	key := state.PinKey("gitlab", glHost+"/", "group/app", 900)
	if err := e.state.SetPin(key, true, tNow); err != nil {
		t.Fatal(err)
	}
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Remote: repo, Branch: model.Of("main")})
	e.board.mu.Lock()
	e.board.noteHostLocked(glHost, nil)
	e.board.mu.Unlock()
	at := tNow
	answer := func(p model.PinnedIssue) contract.OpenIssue {
		t.Helper()
		ri := listed
		ri.Pinned = []model.PinnedIssue{p}
		gl.set(ri)
		lookAt(e, at)
		at = at.Add(issuesEvery)
		_, rows := pinnedRowsOf(t, e.board, repo)
		if len(rows) != 1 || rows[0].Number != 900 {
			t.Fatalf("pinned rows %+v", rows)
		}
		return rows[0]
	}
	if r := answer(pinnedAnswer(900, model.PinClosed)); r.Title == "" || r.State != contract.OpenIssueClosed {
		t.Fatalf("answered closed: %+v", r)
	}
	before := e.board.Snapshot().Issues
	unseen := model.PinnedIssue{State: model.PinUnseen}
	unseen.Number = 900
	if r := answer(unseen); r.Title != "" || r.State != "" || r.URL != model.ForgeIssueURL(repo, 900) {
		t.Fatalf("unseen: %+v", r)
	}
	// The details it drops may be a confidential issue's: a purge, so a tab
	// never keeps or puts back the earlier answer (r1 F8).
	if s := e.board.Snapshot().Issues; s.Purged == 0 || s.Purged != s.Rev || s.Rev == before.Rev {
		t.Fatalf("details dropped without a purge: before %+v, after %+v", before, s)
	}
	again := e.board.Snapshot().Issues
	answer(unseen)
	if s := e.board.Snapshot().Issues; s.Rev != again.Rev {
		t.Fatalf("the same unseen answer again moved the revision: %+v, then %+v", again, s)
	}
	if pins, closed := e.state.Pins(), e.state.PinsClosed(); pins[key].IsZero() || len(closed) != 0 {
		t.Fatalf("pins %v, closed %v", pins, closed)
	}
	if r := answer(pinnedAnswer(900, model.PinOpen)); r.Title == "" || r.State != contract.OpenIssueOpen {
		t.Fatalf("seen again: %+v", r)
	}
	// Listed, then left out of the list and unseen: its listed details go,
	// a purge too.
	gl.set(sampleIssues(repo, 3, 2, 3, 900))
	lookAt(e, at)
	at = at.Add(issuesEvery)
	if l, _ := pinnedRowsOf(t, e.board, repo); !slices.Contains(numbers(l), 900) {
		t.Fatalf("not listed: %v", numbers(l))
	}
	before = e.board.Snapshot().Issues
	ri := listed
	ri.Pinned = []model.PinnedIssue{unseen}
	gl.set(ri)
	lookAt(e, at)
	if s := e.board.Snapshot().Issues; s.Purged != s.Rev || s.Rev == before.Rev {
		t.Fatalf("listed details dropped without a purge: before %+v, after %+v", before, s)
	}
	// Listed, then left out of the list with no answer by number (its slot
	// went to another project), then unseen: the first unseen is a purge
	// although the answer before it no longer had its title, as a tab may
	// still show it (r2 3); unseen again is none.
	gl.set(sampleIssues(repo, 3, 2, 3, 900))
	at = at.Add(issuesEvery)
	lookAt(e, at)
	gl.set(listed)
	at = at.Add(issuesEvery)
	lookAt(e, at)
	purged := e.board.Snapshot().Issues.Purged
	ri = listed
	ri.Pinned = []model.PinnedIssue{unseen}
	gl.set(ri)
	at = at.Add(issuesEvery)
	lookAt(e, at)
	s := e.board.Snapshot().Issues
	if s.Purged == purged || s.Purged != s.Rev {
		t.Fatalf("the first unseen after an answer with no word of it is no purge: purged %d, then %+v", purged, s)
	}
	at = at.Add(issuesEvery)
	lookAt(e, at)
	if again := e.board.Snapshot().Issues; again.Purged != s.Purged {
		t.Fatalf("unseen again purged: %+v, then %+v", s, again)
	}
	// An unseen answer that does not count (a number not pinned or asked)
	// is dropped before it is judged: no purge.
	other := unseen
	other.Number = 901
	ri.Pinned = []model.PinnedIssue{unseen, other}
	gl.set(ri)
	at = at.Add(issuesEvery)
	lookAt(e, at)
	if again := e.board.Snapshot().Issues; again.Purged != s.Purged {
		t.Fatalf("an answer that does not count purged: %+v, then %+v", s, again)
	}
}

// A pinned row keeps its link when its host has no listed issue and no
// merge request on the board: a repository answered with pins served counts
// for the page's GitLab hosts like one with listed issues (r1 F11).
func TestAGitLabHostWithOnlyPinnedRowsMayBeLinked(t *testing.T) {
	repo := model.GitLabRepo(glHost, "group/app")
	gl := &pinLister{by: map[model.ForgeRepo]model.RepoIssues{repo: sampleIssues(repo, 0)}}
	e, _ := newGitLabEnvWith(t, func(o *Options) {
		o.Issues = map[model.Forge]source.IssueLister{model.ForgeGitLab: gl}
	})
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Remote: repo, Branch: model.Of("main")})
	e.board.mu.Lock()
	e.board.noteHostLocked(glHost, nil)
	e.board.mu.Unlock()
	lookAt(e, tNow)
	if hosts := e.board.Snapshot().GitLabHosts; slices.Contains(hosts, glHost) {
		t.Fatalf("no listed issue and no pin, yet linked: %v", hosts)
	}
	if err := setPin(e.board, repo, 900, true); err != nil {
		t.Fatal(err)
	}
	lookAt(e, tNow.Add(issuesEvery))
	if _, rows := pinnedRowsOf(t, e.board, repo); len(rows) != 1 || rows[0].URL == "" {
		t.Fatalf("pinned rows %+v", rows)
	}
	if hosts := e.board.Snapshot().GitLabHosts; !slices.Contains(hosts, glHost) {
		t.Fatalf("gitlabHosts %v: the page could not link the pinned row", hosts)
	}
}

// A 0.6.0 GitLab pin left as it is (r1 F3) shows on the project of its full
// path as 0.6.0 showed it, number and link only: never asked from GitLab,
// so no answer gives it details. Unpinning it deletes that key; a pin made
// again is written in the new form.
func TestAnUnboundGitLabPinShowsItsNumberAndLinkAndUnpins(t *testing.T) {
	repo := model.GitLabRepo(glHost, "tools/group/app")
	listed := sampleIssues(repo, 2, 2, 3)
	listed.Pinned = []model.PinnedIssue{pinnedAnswer(900, model.PinOpen)}
	gl := &pinLister{by: map[model.ForgeRepo]model.RepoIssues{repo: listed}}
	e, glab := newGitLabEnvWith(t, func(o *Options) {
		o.Issues = map[model.Forge]source.IssueLister{model.ForgeGitLab: gl}
	})
	glab.subs = map[string]string{glHost: "tools"}
	old := state.PinKey("gitlab", glHost, "tools/group/app", 900)
	if err := e.state.SetPin(old, true, tNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Remote: repo, Branch: model.Of("main")})
	e.board.mu.Lock()
	e.board.noteHostLocked(glHost, nil)
	e.board.mu.Unlock()
	lookAt(e, tNow)
	if got := e.state.Pins(); len(got) != 1 || got[old].IsZero() {
		t.Fatalf("pins %v", got)
	}
	_, rows := pinnedRowsOf(t, e.board, repo)
	if len(rows) != 1 || rows[0].Number != 900 || rows[0].URL != model.ForgeIssueURL(repo, 900) || rows[0].Title != "" || rows[0].State != "" || !rows[0].Legacy {
		t.Fatalf("pinned rows %+v", rows)
	}
	gl.mu.Lock()
	for _, a := range gl.asked {
		if len(a[repo]) != 0 {
			t.Errorf("asked %v", a)
		}
	}
	gl.mu.Unlock()
	// A merge request closing it links its row like any other.
	rev := e.board.Snapshot().Issues.Rev
	glab.prs = append(glab.prs, model.PullRequest{Repo: repo, Number: 5, URL: model.ForgeIssueURL(repo, 5),
		State: model.PRStateOpen, ClosingIssues: []int{900}})
	c := looker("c", alpha)
	c.CreatedPRs = []model.PRRef{{Repo: repo, Number: 5}}
	e.board.applySync(c)
	e.board.tick()
	if _, rows := pinnedRowsOf(t, e.board, repo); len(rows) != 1 || len(rows[0].Agents) != 1 {
		t.Fatalf("linked: rows %+v", rows)
	}
	if e.board.Snapshot().Issues.Rev == rev {
		t.Fatal("a link on the row left the revision")
	}
	rev = e.board.Snapshot().Issues.Rev
	if err := setPin(e.board, repo, 900, false); err != nil { // its own pin: none
		t.Fatal(err)
	}
	if got := e.state.Pins(); len(got) != 1 || got[old].IsZero() {
		t.Fatalf("an unpin of the issue's own pin took the 0.6.0 one: %v", got)
	}
	if err := setLegacyPin(e.board, repo, 900, false); err != nil {
		t.Fatal(err)
	}
	if got := e.state.Pins(); len(got) != 0 {
		t.Fatalf("unpinned: pins %v", got)
	}
	if _, rows := pinnedRowsOf(t, e.board, repo); len(rows) != 0 {
		t.Fatalf("unpinned: rows %+v", rows)
	}
	if e.board.Snapshot().Issues.Rev == rev {
		t.Fatal("the unpin did not move the revision")
	}
	if err := setPin(e.board, repo, 900, true); err != nil {
		t.Fatal(err)
	}
	if got := e.state.Pins(); len(got) != 1 || got[state.PinKey("gitlab", glHost+"/tools", "group/app", 900)].IsZero() {
		t.Fatalf("pinned again: %v", got)
	}
}

// A 0.6.0 GitLab pin left as it is (r2 1, 2) is always a row of its own,
// number and link only: it never stars a listed issue of the same number
// and never takes its title, since it may have been made under another
// mount (/tools group/app#7 here, the root project tools/group/app#7 now).
// An unpin names which pin it is about, the 0.6.0 one or the issue's own,
// and deletes only that one: a repeated or mismatched unpin never takes
// the other.
func TestA060GitLabPinIsARowOfItsOwn(t *testing.T) {
	repo := model.GitLabRepo(glHost, "tools/group/app") // at the root
	old := state.PinKey("gitlab", glHost, "tools/group/app", 7)
	own := state.PinKey("gitlab", glHost+"/", "tools/group/app", 7)
	// start is a board whose look found the pins of more and old.
	start := func(t *testing.T, more map[string]time.Time, answers ...model.PinnedIssue) *testEnv {
		t.Helper()
		listed := sampleIssues(repo, 3, 7, 3)
		listed.Pinned = answers
		gl := &pinLister{by: map[model.ForgeRepo]model.RepoIssues{repo: listed}}
		e, _ := newGitLabEnvWith(t, func(o *Options) {
			o.Issues = map[model.Forge]source.IssueLister{model.ForgeGitLab: gl}
		})
		pins := map[string]time.Time{old: tNow.Add(-time.Hour)}
		maps.Copy(pins, more)
		for k, at := range pins {
			if err := e.state.SetPin(k, true, at); err != nil {
				t.Fatal(err)
			}
		}
		e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Remote: repo, Branch: model.Of("main")})
		e.board.mu.Lock()
		e.board.noteHostLocked(glHost, nil)
		e.board.mu.Unlock()
		lookAt(e, tNow)
		if got := e.state.Pins(); !maps.Equal(got, pins) {
			t.Fatalf("pins %v, set %v", got, pins)
		}
		return e
	}
	legacyRow := func(t *testing.T, rows []contract.OpenIssue) {
		t.Helper()
		if len(rows) != 1 || rows[0].Number != 7 || !rows[0].Legacy || !rows[0].Pinned || rows[0].Title != "" ||
			rows[0].URL != model.ForgeIssueURL(repo, 7) || rows[0].State != "" {
			t.Fatalf("pinned rows %+v", rows)
		}
	}
	t.Run("alone", func(t *testing.T) {
		e := start(t, nil)
		listed, pinned := pinnedRowsOf(t, e.board, repo)
		if len(listed) != 2 || listed[0].Pinned || listed[1].Pinned || listed[0].Legacy || listed[1].Legacy {
			t.Fatalf("the 0.6.0 pin starred a listed issue: %+v", listed)
		}
		legacyRow(t, pinned)
		if err := setLegacyPin(e.board, repo, 7, true); !errors.Is(err, ErrBadIssue) {
			t.Fatalf("a 0.6.0 pin pinned: %v", err)
		}
		if err := setPin(e.board, repo, 7, false); err != nil { // the listed #7's own pin: none
			t.Fatal(err)
		}
		if got := e.state.Pins(); len(got) != 1 || got[old].IsZero() {
			t.Fatalf("an unpin of the issue's own pin took the 0.6.0 one: %v", got)
		}
		if err := e.board.SetIssuePin(repo, 7, false, "stale", true); !errors.Is(err, ErrStaleIssues) {
			t.Fatalf("a stale 0.6.0 unpin: %v", err)
		}
		if got := e.state.Pins(); len(got) != 1 {
			t.Fatalf("a stale unpin changed the pins: %v", got)
		}
	})
	t.Run("next to the issue's own pin", func(t *testing.T) {
		e := start(t, nil)
		e.clock.Set(tNow.Add(time.Minute))
		if err := setPin(e.board, repo, 7, true); err != nil {
			t.Fatal(err)
		}
		if got := e.state.Pins(); len(got) != 2 || got[own].IsZero() || got[old].IsZero() {
			t.Fatalf("pins %v", got)
		}
		listed, pinned := pinnedRowsOf(t, e.board, repo)
		if len(listed) != 2 || listed[0].Number != 7 || !listed[0].Pinned || listed[0].Legacy || listed[0].Title != "Sample issue" || listed[1].Pinned {
			t.Fatalf("listed %+v", listed)
		}
		legacyRow(t, pinned)
		if err := setLegacyPin(e.board, repo, 7, false); err != nil {
			t.Fatal(err)
		}
		if got := e.state.Pins(); len(got) != 1 || got[own].IsZero() {
			t.Fatalf("the 0.6.0 unpin: pins %v", got)
		}
		if listed, pinned := pinnedRowsOf(t, e.board, repo); !listed[0].Pinned || len(pinned) != 0 {
			t.Fatalf("the 0.6.0 unpin: listed %+v, pinned %+v", listed, pinned)
		}
		if err := setLegacyPin(e.board, repo, 7, false); err != nil { // again: nothing left of it
			t.Fatal(err)
		}
		if got := e.state.Pins(); len(got) != 1 || got[own].IsZero() {
			t.Fatalf("a repeated 0.6.0 unpin took the issue's own pin: %v", got)
		}
		if err := setPin(e.board, repo, 7, false); err != nil {
			t.Fatal(err)
		}
		if got := e.state.Pins(); len(got) != 0 {
			t.Fatalf("unpinned: pins %v", got)
		}
	})
	t.Run("outside the list, in pin order", func(t *testing.T) {
		at := tNow.Add(-30 * time.Minute)
		e := start(t, map[string]time.Time{
			state.PinKey("gitlab", glHost, "tools/group/app", 900):     at,
			state.PinKey("gitlab", glHost+"/", "tools/group/app", 900): at,
			state.PinKey("gitlab", glHost+"/", "tools/group/app", 8):   tNow.Add(-10 * time.Minute),
		}, pinnedAnswer(900, model.PinOpen))
		type row struct {
			n      int
			legacy bool
			title  bool
		}
		rowsOf := func(t *testing.T) []row {
			t.Helper()
			_, pinned := pinnedRowsOf(t, e.board, repo)
			var out []row
			for _, p := range pinned {
				out = append(out, row{p.Number, p.Legacy, p.Title != ""})
			}
			return out
		}
		// The newest first; at the same time, the lower number, then the
		// issue's own pin before the 0.6.0 one.
		if got := rowsOf(t); !slices.Equal(got, []row{{8, false, false}, {900, false, true}, {900, true, false}, {7, true, false}}) {
			t.Fatalf("pinned rows %+v", got)
		}
		if err := setLegacyPin(e.board, repo, 900, false); err != nil {
			t.Fatal(err)
		}
		// The issue's own pin of 900 keeps what GitLab answered of it.
		if got := rowsOf(t); !slices.Equal(got, []row{{8, false, false}, {900, false, true}, {7, true, false}}) {
			t.Fatalf("after the 0.6.0 unpin: pinned rows %+v", got)
		}
	})
}

// The board gives a GitLab project's pinned numbers to its lister with the
// mount it chose them under (r1 F4), for the lister to send them only over
// a route of that mount.
func TestGitLabPinsGoToTheListerWithTheirMount(t *testing.T) {
	repo := model.GitLabRepo(glHost, "tools/group/app")
	gl := &pinLister{by: map[model.ForgeRepo]model.RepoIssues{repo: sampleIssues(repo, 1, 2)}}
	e, glab := newGitLabEnvWith(t, func(o *Options) {
		o.Issues = map[model.Forge]source.IssueLister{model.ForgeGitLab: gl}
	})
	glab.subs = map[string]string{glHost: "tools"}
	e.repos.set(alpha, model.Repo{Root: alpha, MainRoot: alpha, Remote: repo, Branch: model.Of("main")})
	e.board.mu.Lock()
	e.board.noteHostLocked(glHost, nil)
	e.board.mu.Unlock()
	if err := e.state.SetPin(state.PinKey("gitlab", glHost+"/tools", "group/app", 900), true, tNow); err != nil {
		t.Fatal(err)
	}
	lookAt(e, tNow)
	gl.mu.Lock()
	defer gl.mu.Unlock()
	if n := len(gl.asked); n == 0 || !slices.Equal(gl.asked[n-1][repo], []int{900}) || gl.mounts[n-1][repo] != "tools" {
		t.Fatalf("asked %v, mounts %v", gl.asked, gl.mounts)
	}
}

// servedKey is repo's RepoIssues.Key as GET /api/v1/issues serves it now.
func servedKey(t *testing.T, b *Board, repo model.ForgeRepo) string {
	t.Helper()
	l, err := b.Issues(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range l.Repos {
		if r.Repo == repo.Path {
			return r.Key
		}
	}
	t.Fatalf("no repository %s", repo.Path)
	return ""
}

// A pin or unpin carries the key of the list it was pressed on (r1 F5). The
// key of a GitLab project changes with its mount, the project's key on the
// board with it, so a press from a list served under /tools that arrives
// once GitLab is at the root (the address is then the root project
// tools/group/app) is refused and changes no pin: not the root project's,
// not the one under /tools. A press with the current key goes through.
func TestAStaleGitLabPinPressIsRefused(t *testing.T) {
	full := model.GitLabRepo(glHost, "tools/group/app")
	e, glab := glPinEnv(t, full, "tools", nil)
	underTools := servedKey(t, e.board, full)
	if err := e.board.SetIssuePin(full, 900, true, underTools, false); err != nil {
		t.Fatal(err)
	}
	setSub(e, glab, "")
	atRoot := servedKey(t, e.board, full)
	if atRoot == underTools {
		t.Fatalf("one key %q under /tools and at the root", atRoot)
	}
	snap := e.board.Snapshot()
	if len(snap.Projects) != 1 || snap.Projects[0].IssuesKey != atRoot {
		t.Fatalf("the project's key %+v, the list's %q", snap.Projects, atRoot)
	}
	if err := e.board.SetIssuePin(full, 900, true, atRoot, false); err != nil {
		t.Fatal(err)
	}
	before := e.state.Pins()
	for _, pinned := range []bool{false, true} {
		for _, key := range []string{underTools, ""} {
			if err := e.board.SetIssuePin(full, 900, pinned, key, false); !errors.Is(err, ErrStaleIssues) {
				t.Fatalf("pinned %v with key %q: %v", pinned, key, err)
			}
		}
	}
	if got := e.state.Pins(); len(got) != 2 || !maps.Equal(got, before) {
		t.Fatalf("a stale press changed the pins: %v, was %v", got, before)
	}
	if err := e.board.SetIssuePin(full, 900, false, atRoot, false); err != nil {
		t.Fatal(err)
	}
	mounted := state.PinKey("gitlab", state.GitLabPinHost(glHost, "tools"), "group/app", 900)
	if got := e.state.Pins(); len(got) != 1 || got[mounted].IsZero() {
		t.Fatalf("unpinned at the root: %v", got)
	}
}
