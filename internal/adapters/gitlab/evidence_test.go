package gitlab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

var (
	headFeat = strings.Repeat("a", 40)
	headNow  = strings.Repeat("c", 40)
)

// evNode is a merge request as the evidence query reads it; a merged one
// has its merge time.
func evNode(iid int, branch, state, target, head string, exists bool) string {
	n := node(iid, branch, 1000, 1000, state)
	if state == "merged" {
		n = strings.Replace(n, `"mergedAt":null`, `"mergedAt":"2026-11-19T13:00:00Z"`, 1)
	}
	return strings.Replace(n, `"headPipeline":null}`, fmt.Sprintf(`"headPipeline":null,"diffHeadSha":%q,"targetBranch":%q,"sourceBranchExists":%v}`, head, target, exists), 1)
}

// evAnswer is one evidence answer: b and t nil leave that list out, more
// says it has another page.
func evAnswerOf(root string, b []string, bMore bool, t []string, tMore bool) []byte {
	parts := []string{`"repository":{"rootRef":` + strconv.Quote(root) + `}`}
	page := func(more bool) string {
		if more {
			return `"pageInfo":{"hasNextPage":true,"endCursor":"cur"}`
		}
		return `"pageInfo":{"hasNextPage":false,"endCursor":null}`
	}
	if b != nil {
		parts = append(parts, `"b":{`+page(bMore)+`,"nodes":[`+strings.Join(b, ",")+`]}`)
	}
	if t != nil {
		var ns []string
		for _, x := range t {
			ns = append(ns, `{"targetBranch":`+strconv.Quote(x)+`}`)
		}
		parts = append(parts, `"t":{`+page(tMore)+`,"nodes":[`+strings.Join(ns, ",")+`]}`)
		// No locked merge request into them, unless a test adds one
		// (withLocked).
		parts = append(parts, `"l":{`+page(false)+`,"nodes":[]}`)
	}
	return []byte(`{"data":{"project":{` + strings.Join(parts, ",") + `}}}`)
}

// withLocked is evidence answer a with its locked list holding merge
// requests into targets.
func withLocked(a []byte, targets ...string) []byte {
	var ns []string
	for _, x := range targets {
		ns = append(ns, `{"targetBranch":`+strconv.Quote(x)+`}`)
	}
	return []byte(strings.Replace(string(a), `"l":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}`,
		`"l":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[`+strings.Join(ns, ",")+`]}`, 1))
}

// evWebURL is evidence node n with GitLab's webUrl set to u.
func evWebURL(n, u string) string {
	return strings.Replace(n, `"headPipeline":null,`, `"webUrl":`+strconv.Quote(u)+`,"headPipeline":null,`, 1)
}

func tipsAnswer(shas ...string) []byte {
	var parts []string
	for i, s := range shas {
		v := "null"
		if s != "" {
			v = `{"sha":` + strconv.Quote(s) + `}`
		}
		parts = append(parts, `"c`+strconv.Itoa(i)+`":`+v)
	}
	return []byte(`{"data":{"project":{"repository":{` + strings.Join(parts, ",") + `}}}}`)
}

// argsOf: the -f values of one call, and the GraphQL variables of its
// -F variables (a JSON object of strings), by name.
func argsOf(args []string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(args); i++ {
		switch k, v, _ := strings.Cut(args[i+1], "="); {
		case args[i] == "-f":
			m[k] = v
		case args[i] == "-F" && k == "variables":
			var vars map[string]string
			if json.Unmarshal([]byte(v), &vars) != nil {
				m["variables"] = v // not an object of strings: kept whole, so a test sees it
			}
			maps.Copy(m, vars)
		}
	}
	return m
}

// isGQL: the call is a GraphQL one, to glab's own routing ("graphql") or to
// a set endpoint (an address ending in /api/graphql).
func isGQL(args []string) bool {
	return len(args) > 1 && args[0] == "api" && (args[1] == "graphql" || strings.HasSuffix(args[1], "/api/graphql"))
}

// atEndpoint is answer a as GitLab at base (https, host, mount) gives it to
// a query that asks who and where it is: currentUser's webUrl and the
// project's, when a leaves them out. An answer that is not a JSON object, or
// whose project is not one, is left as it is.
func atEndpoint(a []byte, base, path string) []byte {
	var m map[string]any
	if json.Unmarshal(a, &m) != nil {
		return a
	}
	data, ok := m["data"].(map[string]any)
	if !ok {
		return a
	}
	if _, has := data["currentUser"]; !has {
		data["currentUser"] = map[string]any{"webUrl": base + "/sample-user"}
	}
	if pr, ok := data["project"].(map[string]any); ok {
		if _, has := pr["webUrl"]; !has {
			pr["webUrl"] = base + "/" + path
		}
	}
	out, err := json.Marshal(m)
	if err != nil {
		return a
	}
	return out
}

func isTips(args []string) bool { return strings.Contains(argsOf(args)["query"], "commit(ref:") }

// isBind: the call is Evidence's query for the project's own address.
func isBind(args []string) bool {
	return argsOf(args)["query"] == "query($path:ID!){currentUser{webUrl} project(fullPath:$path){webUrl isForked}}"
}

// projectURLAnswer is GitLab's answer to that query: the project at u, not
// a fork, and the login's account on the same instance (u without the
// project path).
func projectURLAnswer(u string) []byte {
	user := u
	if i := strings.Index(u, "/"+project); i >= 0 {
		user = u[:i]
	}
	return []byte(`{"data":{"currentUser":{"webUrl":` + strconv.Quote(user+"/sample-user") + `},"project":{"webUrl":` + strconv.Quote(u) + `,"isForked":false}}}`)
}

// GitLab lists a project's own merge requests only: one from a fork's
// branch into the project it was forked from is not among them. So the
// address check asks whether the project is a fork (isForked, GitLab 16.9),
// and Evidence says so; an answer without it is no answer (#188 review 1: 3).
func TestEvidenceTellsAFork(t *testing.T) {
	for name, c := range map[string]struct {
		forked   string // the answer's isForked; "" leaves it out
		fork, ok bool
	}{
		"a fork":       {"true", true, true},
		"not a fork":   {"false", false, true},
		"no fork flag": {"", false, false},
		"null":         {"null", false, false},
	} {
		p, f, _ := newAdapter(t, Options{})
		a := strings.Replace(string(projectURLAnswer("https://"+selfHosted+"/"+project)), `,"isForked":false`, "", 1)
		if c.forked != "" {
			a = strings.Replace(a, `"}}}`, `","isForked":`+c.forked+`}}}`, 1)
		}
		f.bind = ok([]byte(a))
		f.graphql = func(args []string) ([]byte, error) {
			if isTips(args) {
				return tipsAnswer(headFeat), nil
			}
			return evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", headFeat, true)}, false, []string{}, false), nil
		}
		ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
		if (err == nil) != c.ok || ev.Fork != c.fork || !c.ok && f.count("graphql") != 0 {
			t.Errorf("%s: %v %+v, %d calls", name, err, ev, f.count("graphql"))
		}
		// A fork's branch tips are not asked: none of its branches there is
		// listed (the core withholds them).
		if tips := slices.ContainsFunc(f.calls, isTips); c.ok && (tips == c.fork || len(ev.MRs) != 1 || (ev.MRs[0].HeadRefOID != "") != !c.fork) {
			t.Errorf("%s: tips asked %v, %+v", name, tips, ev.MRs)
		}
	}
}

// Evidence asks GitLab once for the merge requests of the branches and the
// open ones into them, branch names as variables only; a merged merge
// request into the default branch carries its head commit and, its branch
// still on GitLab, that branch's tip from one more call. A fork's merge
// request is left out; an open one into a branch makes it a base.
func TestEvidence(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.graphql = func(args []string) ([]byte, error) {
		if isTips(args) {
			return tipsAnswer(headNow), nil
		}
		return evAnswerOf("main", []string{
			evNode(5, "feat", "merged", "main", headFeat, true),
			strings.Replace(evNode(6, "feat", "merged", "main", headFeat, true), `"sourceProjectId":1000`, `"sourceProjectId":2000`, 1), // a fork's
			evNode(7, "old", "merged", "release", headFeat, false),
		}, false, []string{"stack"}, false), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat", "old", "stack"})
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.MRs) != 2 || len(ev.Incomplete) != 0 || !ev.Bases["stack"] || len(ev.Bases) != 1 {
		t.Fatalf("evidence %+v", ev)
	}
	feat, old := ev.MRs[0], ev.MRs[1]
	if feat.IID != 5 || feat.HeadOID != headFeat || feat.HeadRefOID != headNow || !feat.TargetDefault || feat.TargetBranch != "main" ||
		feat.URL != "https://"+selfHosted+"/"+project+"/-/merge_requests/5" {
		t.Errorf("feat %+v", feat)
	}
	if old.IID != 7 || old.TargetDefault || old.HeadRefOID != "" {
		t.Errorf("old %+v", old)
	}
	f.mu.Lock()
	var calls [][]string
	for _, c := range f.calls {
		if c[0] == "api" {
			calls = append(calls, c)
		}
	}
	f.mu.Unlock()
	if len(calls) != 3 {
		t.Fatalf("%d calls: %q", len(calls), calls)
	}
	// First the project's own address, with no branch name in the call.
	if bind := argsOf(calls[0]); !isBind(calls[0]) || bind["path"] != project || len(bind) != 2 {
		t.Errorf("first call %q", calls[0])
	}
	main := argsOf(calls[1])
	if main["path"] != project || main["b0"] != "feat" || main["b2"] != "stack" || strings.Contains(main["query"], "feat") ||
		!strings.Contains(main["query"], "t:mergeRequests(targetBranches:[$b0,$b1,$b2],state:opened,") ||
		!strings.Contains(main["query"], "l:mergeRequests(targetBranches:[$b0,$b1,$b2],state:locked,") {
		t.Errorf("evidence call %q", calls[1])
	}
	if tips := argsOf(calls[2]); tips["r0"] != "refs/heads/feat" || tips["r1"] != "" {
		t.Errorf("tips call %q", calls[2])
	}
	for _, c := range calls {
		if i := slices.Index(c, "--hostname"); i < 0 || c[i+1] != selfHosted {
			t.Errorf("call %q", c)
		}
	}
}

// A tip is asked only for a branch GitLab just said exists
// (sourceBranchExists true), so no commit for it (null; GitLab's lookup also
// answers so after a repository read error) is no answer, never a branch
// gone: only sourceBranchExists false says that (#188 review 1: 6).
func TestEvidenceNullTipIsNoAnswer(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.graphql = func(args []string) ([]byte, error) {
		if isTips(args) {
			return tipsAnswer(""), nil
		}
		return evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", headFeat, true)}, false, []string{}, false), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
	if err != nil || !ev.Incomplete["feat"] {
		t.Fatalf("%v %+v", err, ev)
	}
}

// No merged merge request whose branch still exists: no tips call.
func TestEvidenceNoTipsWhenNoBranchRemains(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.graphql = func(args []string) ([]byte, error) {
		if isTips(args) {
			t.Error("tips asked")
		}
		return evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", headFeat, false), evNode(8, "wip", "opened", "main", headFeat, true)}, false, []string{}, false), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat", "wip"})
	if err != nil || len(ev.MRs) != 2 || ev.MRs[0].HeadRefOID != "" || ev.MRs[1].HeadRefOID != "" || f.count("graphql") != 1 {
		t.Fatalf("%v %+v, %d calls", err, ev, f.count("graphql"))
	}
}

// A list with more pages is asked again from its cursor, only that list;
// one still cut short after evidencePages calls makes every branch of its
// chunk incomplete.
func TestEvidencePages(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	var pages []map[string]string
	f.graphql = func(args []string) ([]byte, error) {
		a := argsOf(args)
		pages = append(pages, a)
		if len(pages) == 1 {
			return evAnswerOf("main", []string{evNode(9, "feat", "opened", "main", headFeat, true)}, true, []string{}, false), nil
		}
		// !9 again: a merge request made between the pages moved the boundary
		return evAnswerOf("main", []string{evNode(9, "feat", "opened", "main", headFeat, true), evNode(5, "feat", "closed", "main", headFeat, true)}, false, nil, false), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
	if err != nil || len(ev.MRs) != 2 || len(ev.Incomplete) != 0 {
		t.Fatalf("%v %+v", err, ev)
	}
	if len(pages) != 2 || pages[1]["ba"] != "cur" || strings.Contains(pages[1]["query"], "t:mergeRequests") || !strings.Contains(pages[1]["query"], "after:$ba") {
		t.Fatalf("pages %v", pages)
	}

	p, f, _ = newAdapter(t, Options{})
	f.graphql = ok(evAnswerOf("main", []string{evNode(9, "feat", "opened", "main", headFeat, true)}, true, []string{}, true))
	ev, err = p.Evidence(context.Background(), selfHosted, project, []string{"feat", "other"})
	if err != nil || !ev.Incomplete["feat"] || !ev.Incomplete["other"] || f.count("graphql") != evidencePages {
		t.Fatalf("cut short: %v %+v, %d calls", err, ev, f.count("graphql"))
	}
}

// More than 50 branch names go in chunks of 50, one call each.
func TestEvidenceChunks(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	var sizes []int
	f.graphql = func(args []string) ([]byte, error) {
		n := 0
		for k := range argsOf(args) {
			if strings.HasPrefix(k, "b") && k != "ba" {
				n++
			}
		}
		sizes = append(sizes, n)
		return evAnswerOf("main", []string{}, false, []string{}, false), nil
	}
	var brs []string
	for i := range 100 {
		brs = append(brs, "b"+strconv.Itoa(i))
	}
	if _, err := p.Evidence(context.Background(), selfHosted, project, brs); err != nil || !slices.Equal(sizes, []int{50, 50}) {
		t.Fatalf("%v, chunks %v", err, sizes)
	}
}

// What cannot be read is never evidence: an entry without its fork flag,
// one of an unknown state, one on a branch not asked for, or a head commit
// of the wrong form marks its branch (or its chunk) incomplete; a tip that
// cannot be read too. Any error GitLab reports, a part missing, or a page
// without its cursor fails the whole answer; a project GitLab does not show
// is not found.
func TestEvidenceRefusesWhatItCannotRead(t *testing.T) {
	ctx := context.Background()
	inc := func(t *testing.T, body []byte, brs []string, want ...string) {
		t.Helper()
		p, f, _ := newAdapter(t, Options{})
		f.graphql = func(args []string) ([]byte, error) {
			if isTips(args) {
				return []byte(`{"data":{"project":{"repository":{"c0":{"sha":"nope"}}}}}`), nil
			}
			return body, nil
		}
		ev, err := p.Evidence(ctx, selfHosted, project, brs)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range want {
			if !ev.Incomplete[b] {
				t.Errorf("%s not incomplete: %+v", b, ev)
			}
		}
	}
	inc(t, evAnswerOf("main", []string{strings.Replace(evNode(5, "feat", "merged", "main", headFeat, false), `"sourceProjectId":1000`, `"sourceProjectId":null`, 1)}, false, []string{}, false), []string{"feat"}, "feat")
	inc(t, evAnswerOf("main", []string{evNode(5, "feat", "frozen", "main", headFeat, false)}, false, []string{}, false), []string{"feat"}, "feat")
	inc(t, evAnswerOf("main", []string{evNode(5, "elsewhere", "merged", "main", headFeat, false)}, false, []string{}, false), []string{"feat", "x"}, "feat", "x")
	inc(t, evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", "XYZ", false)}, false, []string{}, false), []string{"feat"}, "feat")
	inc(t, evAnswerOf("main", []string{}, false, []string{"elsewhere"}, false), []string{"feat"}, "feat")
	inc(t, evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", headFeat, true)}, false, []string{}, false), []string{"feat"}, "feat") // its tip cannot be read

	for name, body := range map[string]string{
		"errors":       `{"errors":[{"message":"x"}],"data":{"project":null}}`,
		"errors too":   `{"errors":[{"message":"x"}],"data":{"project":{"repository":{"rootRef":"main"},"b":{"pageInfo":{"hasNextPage":false},"nodes":[]},"t":{"pageInfo":{"hasNextPage":false},"nodes":[]},"l":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`,
		"no b":         `{"data":{"project":{"repository":{"rootRef":"main"},"t":{"pageInfo":{"hasNextPage":false},"nodes":[]},"l":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`,
		"no page info": `{"data":{"project":{"repository":{"rootRef":"main"},"b":{"nodes":[]},"t":{"pageInfo":{"hasNextPage":false},"nodes":[]},"l":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`,
		"no cursor":    `{"data":{"project":{"repository":{"rootRef":"main"},"b":{"pageInfo":{"hasNextPage":true,"endCursor":null},"nodes":[]},"t":{"pageInfo":{"hasNextPage":false},"nodes":[]},"l":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`,
		"no repo":      `{"data":{"project":{"b":{"pageInfo":{"hasNextPage":false},"nodes":[]},"t":{"pageInfo":{"hasNextPage":false},"nodes":[]},"l":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`,
		"no next flag": `{"data":{"project":{"repository":{"rootRef":"main"},"b":{"pageInfo":{},"nodes":[]},"t":{"pageInfo":{"hasNextPage":false},"nodes":[]},"l":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`,
		"not json":     `<html>`,
	} {
		p, f, _ := newAdapter(t, Options{})
		f.graphql = ok([]byte(body))
		if _, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); err == nil || errors.Is(err, source.ErrRepoNotFound) {
			t.Errorf("%s: %v, want an error", name, err)
		}
	}
	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok([]byte(`{"data":{"project":null}}`))
	if _, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); !errors.Is(err, source.ErrRepoNotFound) {
		t.Errorf("project null: %v", err)
	}
	// An error GitLab reports with the tips is no tip either.
	p, f, _ = newAdapter(t, Options{})
	f.graphql = func(args []string) ([]byte, error) {
		if isTips(args) {
			return []byte(`{"errors":[{"message":"x"}],"data":{"project":{"repository":{"c0":{"sha":"` + headNow + `"}}}}}`), nil
		}
		return evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", headFeat, true)}, false, []string{}, false), nil
	}
	if _, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); err == nil {
		t.Error("tips with an error are evidence")
	}
	p, f, _ = newAdapter(t, Options{})
	f.graphql = func([]string) ([]byte, error) {
		return nil, &runner.ExitError{Code: 1, Stderr: []byte("glab: 429 Too Many Requests")}
	}
	if _, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); err == nil {
		t.Error("a failed call is evidence")
	}
}

// Evidence never answers from a cache: each call asks again.
func TestEvidenceIsAlwaysFresh(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok(evAnswerOf("main", []string{}, false, []string{}, false))
	for range 2 {
		if _, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"}); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count("graphql"); n != 2 {
		t.Fatalf("%d calls, want 2", n)
	}
}

// Under a subfolder the API is asked without it and the merge requests keep
// the web path; with a web port glab gets the host name and only a merge
// request GitLab confirms at that port counts.
func TestEvidenceSubfolderAndPort(t *testing.T) {
	p, f, _ := newUnchecked(t)
	site := selfHosted + ":8443"
	f.sub = map[string]string{selfHosted: "gitlab"}
	f.setRoute(selfHosted, site, "https")
	approve(t, p, selfHosted)
	own := "https://" + site + "/gitlab/" + project + "/-/merge_requests/5"
	f.bind = ok(projectURLAnswer("https://" + site + "/gitlab/" + project))
	f.graphql = ok(evAnswerOf("main", []string{
		evWebURL(evNode(5, "feat", "merged", "main", headFeat, false), own),
		evWebURL(evNode(6, "other", "merged", "main", headFeat, false), "https://"+selfHosted+"/gitlab/"+project+"/-/merge_requests/6"),
	}, false, []string{}, false))
	ev, err := p.Evidence(context.Background(), site, "gitlab/"+project, []string{"feat", "other"})
	if err != nil || len(ev.MRs) != 1 || ev.MRs[0].URL != own || ev.MRs[0].Path != "gitlab/"+project || !ev.Incomplete["other"] || ev.Incomplete["feat"] {
		t.Fatalf("%v %+v", err, ev)
	}
	// The project's own address, then the evidence: both by the host name,
	// about the path without the subfolder.
	if hosts, paths := f.graphqlArgs(); !slices.Equal(hosts, []string{selfHosted, selfHosted}) || !slices.Equal(paths, []string{project, project}) {
		t.Errorf("asked %q about %q", hosts, paths)
	}
	if _, err := p.Evidence(context.Background(), site, project, []string{"feat"}); !errors.Is(err, source.ErrRepoNotFound) {
		t.Errorf("a path without the subfolder: %v", err)
	}
}

// Source.Evidence gives the core pull requests with their head, base and
// tip, refuses another forge, and asks nothing about a host glab is not
// logged in to.
func TestSourceEvidence(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	s := &Source{p: p}
	f.graphql = func(args []string) ([]byte, error) {
		if isTips(args) {
			return tipsAnswer(headFeat), nil
		}
		merged := strings.Replace(evNode(5, "feat", "merged", "main", headFeat, true), `"mergedAt":null`, `"mergedAt":"2026-11-20T10:00:00Z"`, 1)
		return evAnswerOf("main", []string{merged}, false, []string{}, false), nil
	}
	repo := model.GitLabRepo(selfHosted, project)
	ev, err := s.Evidence(context.Background(), repo, []string{"feat"})
	if err != nil || len(ev.PRs) != 1 {
		t.Fatalf("%v %+v", err, ev)
	}
	pr := ev.PRs[0]
	if pr.Repo != repo || pr.Number != 5 || pr.State != model.PRStateMerged || pr.HeadBranch != "feat" || pr.HeadOID != headFeat ||
		pr.HeadRefOID != headFeat || pr.BaseBranch != "main" || !pr.BaseIsDefault || pr.URL != model.ChangeRequestURL(repo, 5) || pr.ClosedAt.IsZero() {
		t.Errorf("pull request %+v", pr)
	}
	if _, err := s.Evidence(context.Background(), model.GitHubRepo("example-org/example-repo"), []string{"feat"}); err == nil {
		t.Error("a GitHub repo answered")
	}
	n := f.count("graphql")
	if _, err := s.Evidence(context.Background(), model.GitLabRepo("other.example.com", project), []string{"feat"}); !errors.Is(err, source.ErrNotLoggedIn) && !errors.Is(err, source.ErrNotChecked) {
		t.Errorf("unknown host: %v", err)
	}
	if f.count("graphql") != n {
		t.Error("a host glab is not logged in to was asked")
	}
}

// Evidence asks nothing, and answers an error, when it is switched off, when
// the site or the project path is not valid, when the host has not been
// checked or glab is not logged in to it, and while the host is in its
// backoff after a rate limit.
func TestEvidenceAsksNothingItShouldNot(t *testing.T) {
	ctx := context.Background()
	br := []string{"feat"}

	off, fo, _ := newAdapter(t, Options{Off: true})
	if _, err := off.Evidence(ctx, selfHosted, project, br); !errors.Is(err, errNotAsked) || len(fo.calls) != 0 {
		t.Errorf("off: %v, %q", err, fo.calls)
	}

	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok(evAnswerOf("main", []string{}, false, []string{}, false))
	for name, c := range map[string][2]string{"site": {"not a site", project}, "path": {selfHosted, "../x"}} {
		if _, err := p.Evidence(ctx, c[0], c[1], br); !errors.Is(err, errInvalidArg) {
			t.Errorf("invalid %s: %v", name, err)
		}
	}
	if len(f.calls) != 0 {
		t.Errorf("invalid arguments were asked: %q", f.calls)
	}

	// no branch names: an empty answer, no call
	if ev, err := p.Evidence(ctx, selfHosted, project, nil); err != nil || len(ev.MRs) != 0 || len(f.calls) != 0 {
		t.Errorf("no branches: %v %+v %q", err, ev, f.calls)
	}

	// a host checked and not logged in to
	p, f, _ = newAdapter(t, Options{})
	f.graphql = ok(evAnswerOf("main", []string{}, false, []string{}, false))
	p.mu.Lock()
	p.hosts[selfHosted] = hostAnswer{at: p.now(), known: false}
	p.mu.Unlock()
	if _, err := p.Evidence(ctx, selfHosted, project, br); !errors.Is(err, errNotKnown) || len(f.calls) != 0 {
		t.Errorf("not logged in: %v, %q", err, f.calls)
	}

	// a rate limit: the next call is not made until the wait is over
	p, f, c := newAdapter(t, Options{})
	f.graphql = func([]string) ([]byte, error) {
		return nil, &runner.ExitError{Code: 1, Stderr: []byte("glab: 429 Too Many Requests (HTTP 429)\n")}
	}
	if _, err := p.Evidence(ctx, selfHosted, project, br); err == nil {
		t.Fatal("a rate limit is evidence")
	}
	c.add(time.Second)
	if _, err := p.Evidence(ctx, selfHosted, project, br); !errors.Is(err, errRateLimited) || f.count("graphql") != 1 {
		t.Errorf("in backoff: %v, %d calls", err, f.count("graphql"))
	}
}

// A project with no default branch yet (rootRef null) has no merge request
// into its default branch, even one with no target.
func TestEvidenceEmptyProjectHasNoDefaultBranch(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok([]byte(`{"data":{"project":{"repository":{"rootRef":null},"b":{"pageInfo":{"hasNextPage":false},"nodes":[` +
		evNode(5, "feat", "closed", "", headFeat, false) + `]},"t":{"pageInfo":{"hasNextPage":false},"nodes":[]},"l":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`))
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
	if err != nil || len(ev.MRs) != 1 || ev.MRs[0].TargetDefault {
		t.Fatalf("%v %+v", err, ev)
	}
}

// Every call of a look goes to one endpoint: https at the clone's own site
// under the subfolder glab had at the host's yes, /api/graphql (#160 review
// 3: 1), which is glab's own for the host's API (api_host and api_protocol in
// its config, #188 review 1: 1): --hostname only picks the login glab sends. Branch names, refs and cursors go as
// GraphQL variables in one JSON object, never in the query text, and the
// address check carries none of them.
func TestEvidenceGoesToOnePinnedEndpoint(t *testing.T) {
	for _, c := range []struct{ site, sub, want string }{
		{selfHosted, "", "https://" + selfHosted + "/api/graphql"},
		{selfHosted + ":8443", "apps/gitlab", "https://" + selfHosted + ":8443/apps/gitlab/api/graphql"},
	} {
		p, f, _ := newUnchecked(t)
		f.sub = map[string]string{selfHosted: c.sub}
		f.setRoute(selfHosted, c.site, "https")
		approve(t, p, selfHosted)
		web := project
		if c.sub != "" {
			web = c.sub + "/" + project
		}
		f.graphql = func(args []string) ([]byte, error) {
			if isTips(args) {
				return tipsAnswer(headNow), nil
			}
			more := argsOf(args)["ba"] == ""
			return evAnswerOf("main", []string{evWebURL(evNode(5, "feat", "merged", "main", headFeat, true), "https://"+c.site+"/"+web+"/-/merge_requests/5")}, more, []string{}, false), nil
		}
		ev, err := p.Evidence(context.Background(), c.site, web, []string{"feat", "wip"})
		if err != nil || len(ev.MRs) != 1 || ev.MRs[0].HeadRefOID != headNow {
			t.Fatalf("%s: %v %+v", c.want, err, ev)
		}
		f.mu.Lock()
		calls := slices.Clone(f.calls)
		f.mu.Unlock()
		n := 0
		for _, call := range calls {
			if call[0] != "api" {
				continue
			}
			n++
			a := argsOf(call)
			if call[1] != c.want || call[slices.Index(call, "--hostname")+1] != selfHosted || a["path"] != project || a["variables"] != "" {
				t.Errorf("%s: call %q", c.want, call)
			}
			for _, v := range []string{"feat", "wip", "refs/heads", `"`} {
				if strings.Contains(a["query"], v) {
					t.Errorf("%s: %q in the query text %q", c.want, v, a["query"])
				}
			}
			if isBind(call) && len(a) != 2 {
				t.Errorf("%s: the address check carries more than the path: %q", c.want, call)
			}
		}
		if n != 4 || f.count("bind") != 1 {
			t.Errorf("%s: %d calls, %d address checks: %q", c.want, n, f.count("bind"), calls)
		}
	}
}

// glab sends the host's token with every call, wherever its address points.
// So a look makes no call at all unless the clone's https site (name and
// port) is the one glab's config gives for the host's API (api_host, the
// host name when unset; api_protocol https): another service on another
// port of the same name, or plain http, gets nothing, and the clone is not
// checked (#188 review 1: 1). An api_host GitLab would not write (capitals,
// ":443") gets nothing either, as the issue lister's pins read it: one
// reader, one answer (#189).
func TestEvidenceCallsOnlyGlabsOwnEndpoint(t *testing.T) {
	for name, c := range map[string]struct {
		site, apiHost, apiProto string
		asked                   bool
	}{
		"the host name, as glab's default":  {selfHosted, "", "", true},
		"the same port":                     {selfHosted + ":8443", selfHosted + ":8443", "https", true},
		"https's own port written out":      {selfHosted, selfHosted + ":443", "", false},         // as the pins read it (#189)
		"glab's capitals":                   {selfHosted, strings.ToUpper(selfHosted), "", false}, // as the pins read it (#189)
		"another port than glab's default":  {selfHosted + ":8443", "", "", false},
		"glab's other port":                 {selfHosted, selfHosted + ":8443", "", false},
		"another port than glab's":          {selfHosted + ":8443", selfHosted + ":9443", "", false},
		"another name in glab's config":     {selfHosted, "api.example.org", "", false},
		"plain http in glab's config":       {selfHosted, "", "http", false},
		"an address glab's config can't be": {selfHosted, selfHosted + "/x", "", false},
	} {
		p, f, _ := newUnchecked(t)
		f.setRoute(selfHosted, c.apiHost, cmp.Or(c.apiProto, "https"))
		approve(t, p, selfHosted)
		f.graphql = func(args []string) ([]byte, error) {
			if isTips(args) {
				return tipsAnswer(headNow), nil
			}
			more := argsOf(args)["ba"] == ""
			return evAnswerOf("main", []string{evWebURL(evNode(5, "feat", "merged", "main", headFeat, true), "https://"+c.site+"/"+project+"/-/merge_requests/5")}, more, []string{}, false), nil
		}
		ev, err := p.Evidence(context.Background(), c.site, project, []string{"feat"})
		switch {
		case c.asked && (err != nil || len(ev.MRs) != 1):
			t.Errorf("%s: %v %+v", name, err, ev)
		case !c.asked && (!errors.Is(err, source.ErrNotChecked) || f.count("bind")+f.count("graphql") != 0):
			t.Errorf("%s: %v, %d calls", name, err, f.count("bind")+f.count("graphql"))
		}
	}
}

// Every answer must come from the instance and the account the address check
// found: GitLab's currentUser and project addresses come with each one. One
// that names another instance or mount, another project, no account (a lost
// login), or another account than the check's stops the look, and nothing
// more is asked (#160 review 3: 1).
func TestEvidenceChecksEveryAnswersInstance(t *testing.T) {
	base := "https://" + selfHosted
	for name, c := range map[string]struct {
		user, project string // the evidence answer's currentUser and project webUrl; "-" leaves it null
		want          error
	}{
		"another mount":   {base + "/gitlab/sample-user", base + "/" + project, errOtherInstance},
		"another port":    {"https://" + selfHosted + ":8443/sample-user", base + "/" + project, errOtherInstance},
		"another project": {base + "/sample-user", base + "/example-org/renamed", errOtherInstance},
		"no account":      {"-", base + "/" + project, source.ErrLoginChanged}, // after the address check's account (#188 final check: 5)
		"another account": {base + "/someone-else", base + "/" + project, source.ErrLoginChanged},
	} {
		p, f, _ := newAdapter(t, Options{})
		f.graphql = func(args []string) ([]byte, error) {
			if isTips(args) {
				t.Errorf("%s: asked on", name)
			}
			a := strings.Replace(string(evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", headFeat, true)}, false, []string{}, false)),
				`{"data":{"project":{`, `{"data":{"currentUser":{"webUrl":"`+c.user+`"},"project":{"webUrl":"`+c.project+`",`, 1)
			return []byte(strings.Replace(a, `{"webUrl":"-"}`, `null`, 1)), nil
		}
		ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
		if !errors.Is(err, c.want) || f.count("graphql") != 1 {
			t.Errorf("%s: %v %+v, %d calls", name, err, ev, f.count("graphql"))
		}
	}
}

// An answer that says outright that no one is logged in (currentUser null,
// no error), after one that named the host's account, is a lost login, as
// for the issue lister (sameAccount): a new login, never "not checked"
// while the old account's rows stay. An answer that leaves the account out
// says nothing about the login (#188 final check: 5).
func TestEvidenceAnonymousAfterAnAccountIsANewLogin(t *testing.T) {
	answer := func(user string) []byte {
		return []byte(`{"data":{` + user + `"project":{"webUrl":` + strconv.Quote("https://"+selfHosted+"/"+project) + `,"isForked":false}}}`)
	}
	for name, c := range map[string]struct {
		user string
		want error
	}{
		"currentUser null":    {`"currentUser":null,`, source.ErrLoginChanged},
		"no currentUser":      {``, source.ErrNotChecked},
		"currentUser no addr": {`"currentUser":{},`, source.ErrNotChecked},
	} {
		p, f, _ := newAdapter(t, Options{})
		f.graphql = func(args []string) ([]byte, error) {
			return evAnswerOf("main", []string{evNode(5, "feat", "opened", "main", headFeat, true)}, false, []string{}, false), nil
		}
		if _, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"}); err != nil {
			t.Fatalf("%s: the account's own answer: %v", name, err)
		}
		f.bind = ok(answer(c.user))
		if _, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"}); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// A value glab would read as a placeholder (":branch", ":repo"... in a -F
// value) never goes out: git allows no colon in a branch name, so such a
// name is not sent (incomplete), and a cursor with one ends its chunk
// incomplete.
func TestEvidenceSendsNoColon(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.graphql = func(args []string) ([]byte, error) {
		for _, a := range args {
			if strings.Contains(a, ":b") && !strings.HasPrefix(a, "query=") {
				t.Errorf("sent %q", a)
			}
		}
		a := evAnswerOf("main", []string{evNode(5, "feat", "opened", "main", headFeat, true)}, true, []string{}, false)
		return []byte(strings.Replace(string(a), `"endCursor":"cur"`, `"endCursor":"x:branch"`, 1)), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat", "a:branch"})
	if err != nil || !ev.Incomplete["a:branch"] || !ev.Incomplete["feat"] || f.count("graphql") != 1 {
		t.Fatalf("%v %+v, %d calls", err, ev, f.count("graphql"))
	}
}

// A merged merge request whose sourceBranchExists GitLab left out or gave
// as null says nothing about the branch on GitLab: its branch is incomplete
// and no tip is asked. An explicit false (the branch is gone) is an answer.
func TestEvidenceUnknownBranchExistsIsIncomplete(t *testing.T) {
	for name, c := range map[string]struct {
		field      string
		incomplete bool
	}{
		"left out": {"", true},
		"null":     {`,"sourceBranchExists":null`, true},
		"false":    {`,"sourceBranchExists":false`, false},
	} {
		p, f, _ := newAdapter(t, Options{})
		n := strings.Replace(evNode(5, "feat", "merged", "main", headFeat, true), `,"sourceBranchExists":true`, c.field, 1)
		tips := 0
		f.graphql = func(args []string) ([]byte, error) {
			if isTips(args) {
				tips++
				return tipsAnswer(headNow), nil
			}
			return evAnswerOf("main", []string{n}, false, []string{}, false), nil
		}
		ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
		if err != nil || ev.Incomplete["feat"] != c.incomplete || tips != 0 {
			t.Errorf("%s: %v %+v, %d tip calls", name, err, ev, tips)
		}
		if !c.incomplete && (len(ev.MRs) != 1 || ev.MRs[0].HeadRefOID != "") {
			t.Errorf("%s: %+v", name, ev.MRs)
		}
	}
}

// The default branch GitLab gives must be there: left out, empty or not a
// string, the answer is no answer. null is an empty project's own answer.
func TestEvidenceRootRefMustBeAnswered(t *testing.T) {
	for name, repo := range map[string]string{
		"left out":      `"repository":{}`,
		"empty":         `"repository":{"rootRef":""}`,
		"a number":      `"repository":{"rootRef":5}`,
		"no repository": `"repository":null`,
		"null":          `"repository":{"rootRef":null}`, // an answer
		"main":          `"repository":{"rootRef":"main"}`,
	} {
		p, f, _ := newAdapter(t, Options{})
		a := strings.Replace(string(evAnswerOf("main", []string{}, false, []string{}, false)), `"repository":{"rootRef":"main"}`, repo, 1)
		f.graphql = ok([]byte(a))
		_, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
		if answered := name == "null" || name == "main"; (err == nil) != answered {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Before any branch name goes out, GitLab must give the clone's own address
// for the project: one on another web port or subfolder, another path, none
// at all, or an answer that cannot be read stops Evidence with no branch
// name sent. A project GitLab does not show is not found.
func TestEvidenceBindsTheProjectFirst(t *testing.T) {
	ctx := context.Background()
	site := selfHosted + ":8443"
	user := `"currentUser":{"webUrl":"https://` + selfHosted + `/sample-user"},`
	for name, c := range map[string]struct {
		site, web, answer string
	}{
		"another port":             {site, project, string(projectURLAnswer("https://" + selfHosted + ":9443/" + project))},
		"no port":                  {site, project, string(projectURLAnswer("https://" + selfHosted + "/" + project))},
		"a port the clone has not": {selfHosted, project, string(projectURLAnswer("https://" + site + "/" + project))},
		"another subfolder":        {selfHosted, project, string(projectURLAnswer("https://" + selfHosted + "/gitlab/" + project))},
		"another path":             {selfHosted, project, string(projectURLAnswer("https://" + selfHosted + "/example-org/renamed"))},
		"http":                     {selfHosted, project, `{"data":{` + user + `"project":{"webUrl":"http://` + selfHosted + `/` + project + `"}}}`},
		"no address":               {selfHosted, project, `{"data":{` + user + `"project":{"webUrl":null}}}`},
		"errors":                   {selfHosted, project, `{"errors":[{"message":"x"}],"data":{` + user + `"project":{"webUrl":"https://` + selfHosted + `/` + project + `"}}}`},
		"not json":                 {selfHosted, project, `<html>`},
	} {
		p, f, _ := newAdapter(t, Options{})
		apiAt(p, f, c.site)
		f.bind = ok([]byte(c.answer))
		f.graphql = func([]string) ([]byte, error) {
			t.Errorf("%s: branch names were sent", name)
			return evAnswerOf("main", []string{}, false, []string{}, false), nil
		}
		ev, err := p.Evidence(ctx, c.site, c.web, []string{"feat"})
		if err == nil || errors.Is(err, source.ErrRepoNotFound) || f.count("bind") != 1 {
			t.Errorf("%s: %v %+v, %d project calls", name, err, ev, f.count("bind"))
		}
	}
	p, f, _ := newAdapter(t, Options{})
	f.bind = ok([]byte(`{"data":{` + user + `"project":null}}`))
	if _, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); !errors.Is(err, source.ErrRepoNotFound) || f.count("graphql") != 0 {
		t.Errorf("project null: %v, %d calls", err, f.count("graphql"))
	}
}

// Every list asked for must come with its nodes: a list GitLab left out or
// answered null is no answer (an empty one is), whichever list it is.
func TestEvidenceNeedsEveryListsNodes(t *testing.T) {
	ctx := context.Background()
	whole := string(evAnswerOf("main", []string{}, false, []string{}, false))
	for _, conn := range []string{"b", "t", "l"} {
		for name, nodes := range map[string]string{"null": `,"nodes":null`, "missing": ``} {
			body := strings.Replace(whole, `"`+conn+`":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]}`,
				`"`+conn+`":{"pageInfo":{"hasNextPage":false,"endCursor":null}`+nodes+`}`, 1)
			if body == whole {
				t.Fatalf("%s: no %s list to change", name, conn)
			}
			p, f, _ := newAdapter(t, Options{})
			f.graphql = ok([]byte(body))
			if ev, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); err == nil {
				t.Errorf("%s nodes %s: %+v", conn, name, ev)
			}
		}
	}
	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok([]byte(whole))
	if ev, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); err != nil || len(ev.Incomplete) != 0 || len(ev.MRs) != 0 {
		t.Errorf("empty lists: %v %+v", err, ev)
	}
}

// A merge request whose project ids or times cannot be read decides
// nothing: its branch is incomplete, never one with an older merge request
// that seems the newest, nor one whose only open merge request was taken for
// a fork's.
func TestEvidenceUnreadableMergeRequestIsIncomplete(t *testing.T) {
	ctx := context.Background()
	merged := evNode(5, "feat", "merged", "main", headFeat, false)
	open := evNode(6, "feat", "opened", "main", headFeat, true)
	for name, n := range map[string]string{
		"no project id":          strings.Replace(open, `"projectId":1000,`, ``, 1),
		"project id zero":        strings.Replace(open, `"projectId":1000,`, `"projectId":0,`, 1),
		"source project id zero": strings.Replace(open, `"sourceProjectId":1000`, `"sourceProjectId":0`, 1),
		"no creation time":       strings.Replace(open, `"createdAt":"2026-11-19T12:00:00Z"`, `"createdAt":"yesterday"`, 1),
		"merged without a time":  strings.Replace(merged, `"mergedAt":"2026-11-19T13:00:00Z"`, `"mergedAt":null`, 1),
		// What decides a merged one (#160 review 3: 23): the head GitLab
		// merged, and the branch it merged into.
		"merged, no diff head":      strings.Replace(merged, `"diffHeadSha":"`+headFeat+`",`, ``, 1),
		"merged, diff head null":    strings.Replace(merged, `"diffHeadSha":"`+headFeat+`"`, `"diffHeadSha":null`, 1),
		"merged, diff head empty":   strings.Replace(merged, `"diffHeadSha":"`+headFeat+`"`, `"diffHeadSha":""`, 1),
		"merged, diff head invalid": strings.Replace(merged, `"diffHeadSha":"`+headFeat+`"`, `"diffHeadSha":"HEAD"`, 1),
		"merged, no target":         strings.Replace(merged, `"targetBranch":"main",`, ``, 1),
		"merged, target null":       strings.Replace(merged, `"targetBranch":"main"`, `"targetBranch":null`, 1),
		"merged, target empty":      strings.Replace(merged, `"targetBranch":"main"`, `"targetBranch":""`, 1),
	} {
		if n == merged || n == open {
			t.Fatalf("%s: the fixture did not change", name)
		}
		p, f, _ := newAdapter(t, Options{})
		f.graphql = ok(evAnswerOf("main", []string{n, merged}, false, []string{}, false))
		ev, err := p.Evidence(ctx, selfHosted, project, []string{"feat", "other"})
		if err != nil || !ev.Incomplete["feat"] || ev.Incomplete["other"] {
			t.Errorf("%s: %v %+v", name, err, ev)
		}
	}
	// A merged one without its merge time but with its closing time is read.
	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok(evAnswerOf("main", []string{strings.Replace(strings.Replace(merged, `"mergedAt":"2026-11-19T13:00:00Z"`, `"mergedAt":null`, 1),
		`"closedAt":null`, `"closedAt":"2026-11-19T13:00:00Z"`, 1)}, false, []string{}, false))
	if ev, err := p.Evidence(ctx, selfHosted, project, []string{"feat"}); err != nil || len(ev.Incomplete) != 0 || len(ev.MRs) != 1 {
		t.Errorf("closing time: %v %+v", err, ev)
	}
}

// A locked merge request (being merged now) into a branch makes it a base,
// like an open one; its list goes on over pages on its own cursor.
func TestEvidenceLockedTargetIsABase(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	var pages []map[string]string
	f.graphql = func(args []string) ([]byte, error) {
		a := argsOf(args)
		pages = append(pages, a)
		first := evAnswerOf("main", []string{evNode(5, "feat", "merged", "main", headFeat, false)}, false, []string{}, false)
		if len(pages) == 1 {
			return []byte(strings.Replace(string(first), `"l":{"pageInfo":{"hasNextPage":false,"endCursor":null}`,
				`"l":{"pageInfo":{"hasNextPage":true,"endCursor":"lcur"}`, 1)), nil
		}
		return []byte(`{"data":{"project":{"repository":{"rootRef":"main"},"l":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[{"targetBranch":"feat"}]}}}}`), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
	if err != nil || !ev.Bases["feat"] || len(ev.Incomplete) != 0 {
		t.Fatalf("%v %+v", err, ev)
	}
	if len(pages) != 2 || pages[1]["la"] != "lcur" || !strings.Contains(pages[1]["query"], "l:mergeRequests(") ||
		!strings.Contains(pages[1]["query"], "after:$la") || strings.Contains(pages[1]["query"], "b:mergeRequests") ||
		strings.Contains(pages[1]["query"], "t:mergeRequests") {
		t.Fatalf("pages %v", pages)
	}
	p, f, _ = newAdapter(t, Options{})
	f.graphql = ok(withLocked(evAnswerOf("main", []string{}, false, []string{}, false), "stack"))
	if ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"stack"}); err != nil || !ev.Bases["stack"] {
		t.Fatalf("locked: %v %+v", err, ev)
	}
}

// A name Evidence does not send is incomplete, also when no name is left to
// send: never a branch without merge requests.
func TestEvidenceNamesNotSentAreIncomplete(t *testing.T) {
	long := strings.Repeat("x/", 128) // 256 bytes: a valid git branch name
	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok(evAnswerOf("main", []string{}, false, []string{}, false))
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{long, "two\nlines"})
	if err != nil || !ev.Incomplete[long] || !ev.Incomplete["two\nlines"] || len(f.calls) != 0 {
		t.Fatalf("none sent: %v %+v, %d calls", err, ev, len(f.calls))
	}
	ev, err = p.Evidence(context.Background(), selfHosted, project, []string{long, "feat"})
	if err != nil || !ev.Incomplete[long] || ev.Incomplete["feat"] || argsOf(f.calls[len(f.calls)-1])["b0"] != "feat" {
		t.Fatalf("one sent: %v %+v", err, ev)
	}
}

// recheck keeps selfHosted's yes from a check that found glab's API at api.
func recheck(t *testing.T, p *Provider, api string) {
	t.Helper()
	p.mu.Lock()
	st := p.stampLocked(selfHosted)
	p.mu.Unlock()
	if _, err := p.keepYes(selfHosted, hostAnswer{at: p.now(), known: true, api: api}, st); err != nil {
		t.Error(err)
	}
}

// A check that finds glab's API at the same address again is no new login.
func TestRecheckAtTheSameAPIKeepsTheLogin(t *testing.T) {
	p, _, _ := newAdapter(t, Options{})
	p.mu.Lock()
	st := p.stampLocked(selfHosted)
	p.mu.Unlock()
	recheck(t, p, selfHosted)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stampLocked(selfHosted) != st {
		t.Fatal("a new login")
	}
}

// A host answer is kept up to ten minutes; glab can be pointed elsewhere and
// logged in again meanwhile. Before a look's first call to a host, glab's
// route for it is read again, once per look, and no call goes unless it is
// the one kept. Another API site or subfolder is a new login, as at a host
// check (keepYes): the generation moves, the answer goes, and Evidence says
// ErrLoginChanged, so the board drops that site's rows at once. A route that
// cannot be read leaves the host not checked in this look and keeps the
// answer, so a later read still compares with it (#188 final check: 1).
func TestEvidenceRereadsTheRouteOncePerLook(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *fakeGlab)
		want   error // nil: asked
	}{
		"the same route":    {func(*fakeGlab) {}, nil},
		"another api port":  {func(f *fakeGlab) { f.setRoute(selfHosted, selfHosted+":8443", "https") }, source.ErrLoginChanged},
		"another subfolder": {func(f *fakeGlab) { f.mu.Lock(); f.sub = map[string]string{selfHosted: "gitlab"}; f.mu.Unlock() }, source.ErrLoginChanged},
		"unreadable":        {func(f *fakeGlab) { f.configFails = map[string]bool{"api_host": true} }, source.ErrNotChecked},
	} {
		p, f, _ := newAdapter(t, Options{})
		f.graphql = func(args []string) ([]byte, error) {
			return evAnswerOf("main", []string{evNode(5, "feat", "opened", "main", headFeat, true)}, false, []string{}, false), nil
		}
		reads := f.countConfig("api_host")
		p.mu.Lock()
		st := p.stampLocked(selfHosted)
		p.mu.Unlock()
		c.change(f)
		look := source.WithLook(context.Background())
		for clone := range 2 {
			_, err := p.Evidence(look, selfHosted, project, []string{"feat"})
			want := c.want
			if clone > 0 && errors.Is(want, source.ErrLoginChanged) {
				want = source.ErrNotChecked // the answer went with the first: told once
			}
			if want == nil && err != nil || want != nil && !errors.Is(err, want) {
				t.Errorf("%s: clone %d: %v", name, clone, err)
			}
		}
		if n := f.countConfig("api_host") - reads; n != 1 {
			t.Errorf("%s: route read %d times in one look", name, n)
		}
		p.mu.Lock()
		_, kept := p.answerLocked(selfHosted, knownFor)
		moved := p.stampLocked(selfHosted) != st
		p.mu.Unlock()
		changed := errors.Is(c.want, source.ErrLoginChanged)
		if c.want != nil && f.count("bind") != 0 || kept == changed || moved != changed {
			t.Errorf("%s: %d calls, answer kept %v, new login %v", name, f.count("bind"), kept, moved)
		}
	}
}

// A lost login found by any call, or a new login with another subfolder,
// stops Evidence before its next call: no more branch names go out.
func TestEvidenceStopsWhenTheLoginChanges(t *testing.T) {
	var brs []string
	for i := range 60 {
		brs = append(brs, "b"+strconv.Itoa(i))
	}
	for name, change := range map[string]func(p *Provider){
		"logged out": func(p *Provider) { p.loggedOut(selfHosted) },
		"another subfolder": func(p *Provider) {
			p.mu.Lock()
			h := p.hosts[selfHosted]
			h.subfolder = "gitlab"
			p.hosts[selfHosted] = h
			p.mu.Unlock()
		},
		// Logged out and in again meanwhile: a yes is kept, but under another
		// login generation than the one the look started with.
		"logged out and in again": func(p *Provider) {
			p.loggedOut(selfHosted)
			p.mu.Lock()
			p.hosts[selfHosted] = hostAnswer{at: p.now(), known: true}
			p.mu.Unlock()
		},
		// The yes is gone with no logout seen (no generation changed).
		"yes lost": func(p *Provider) {
			p.mu.Lock()
			p.hosts[selfHosted] = hostAnswer{at: p.now()}
			p.mu.Unlock()
		},
		// glab said it is logged in nowhere, with no generation changed.
		"nowhere": func(p *Provider) {
			p.mu.Lock()
			p.nowhere = p.now()
			p.mu.Unlock()
		},
		// A check found glab's API for the host at another address (#188
		// review 1: 1): the look asked the old one.
		"glab's API moved": func(p *Provider) { recheck(t, p, selfHosted+":8443") },
	} {
		p, f, _ := newAdapter(t, Options{})
		f.graphql = func([]string) ([]byte, error) {
			change(p)
			return evAnswerOf("main", []string{}, false, []string{}, false), nil
		}
		if _, err := p.Evidence(context.Background(), selfHosted, project, brs); err == nil || f.count("graphql") != 1 {
			t.Errorf("%s: %v, %d calls", name, err, f.count("graphql"))
		}
	}
	// One between the project's address and the first branch names.
	p, f, _ := newAdapter(t, Options{})
	f.bind = func(args []string) ([]byte, error) {
		p.loggedOut(selfHosted)
		return projectURLAnswer("https://" + selfHosted + "/" + project), nil
	}
	if _, err := p.Evidence(context.Background(), selfHosted, project, brs); !errors.Is(err, source.ErrNotLoggedIn) || f.count("graphql") != 0 {
		t.Errorf("after the address: %v, %d calls", err, f.count("graphql"))
	}
}

// A logout recorded after Evidence's own last look at the login but before
// glab starts (by a host check or a lookup) keeps the branch names in: every
// call starts through the issue lister's gate (admit), which looks again
// with the start held.
func TestEvidenceGateHoldsTheStart(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.beforeStart = func(args []string) {
		if isGQL(args) && !isBind(args) {
			p.loggedOut(selfHosted)
		}
	}
	f.graphql = func([]string) ([]byte, error) {
		t.Error("branch names were sent")
		return evAnswerOf("main", []string{}, false, []string{}, false), nil
	}
	if _, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"}); !errors.Is(err, source.ErrNotLoggedIn) || f.count("graphql") != 0 {
		t.Fatalf("%v, %d calls", err, f.count("graphql"))
	}
}

// GitLab finds a project by its path in any case and answers with the path
// as it is written there: a clone whose address spells it otherwise keeps
// its merge requests, which are checked against GitLab's own spelling (the
// site, mount and number still exactly), and shown at GitLab's address
// (#188 review 1: 12).
func TestEvidenceTakesGitLabsSpellingOfTheProject(t *testing.T) {
	const canonical = "Example-Org/Example-Repo"
	for name, c := range map[string]struct {
		web   string // the merge request's webUrl
		shown bool
	}{
		"GitLab's spelling": {"https://" + selfHosted + "/" + canonical + "/-/merge_requests/5", true},
		"the clone's":       {"https://" + selfHosted + "/" + project + "/-/merge_requests/5", false},
		"another number":    {"https://" + selfHosted + "/" + canonical + "/-/merge_requests/6", false},
		"another site":      {"https://" + selfHosted + ":8443/" + canonical + "/-/merge_requests/5", false},
		"another mount":     {"https://" + selfHosted + "/gitlab/" + canonical + "/-/merge_requests/5", false},
	} {
		t.Run(name, func(t *testing.T) {
			p, f, _ := newAdapter(t, Options{})
			f.bind = func([]string) ([]byte, error) {
				return []byte(`{"data":{"currentUser":{"webUrl":"https://` + selfHosted + `/sample-user"},"project":{"webUrl":"https://` + selfHosted + `/` + canonical + `","isForked":false}}}`), nil
			}
			f.graphql = func(args []string) ([]byte, error) {
				if isTips(args) {
					return tipsAnswer(headNow), nil
				}
				return evAnswerOf("main", []string{evWebURL(evNode(5, "feat", "merged", "main", headFeat, true), c.web)}, false, []string{}, false), nil
			}
			ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"})
			if err != nil {
				t.Fatal(err)
			}
			if !c.shown {
				if len(ev.MRs) != 0 || !ev.Incomplete["feat"] {
					t.Fatalf("evidence %+v", ev)
				}
				return
			}
			if len(ev.MRs) != 1 || len(ev.Incomplete) != 0 || ev.MRs[0].URL != c.web || ev.MRs[0].Path != canonical {
				t.Fatalf("evidence %+v", ev)
			}
		})
	}
}

// Leftovers' calls send their GraphQL body, branch names and refs in it, on
// glab's standard input: no name is in glab's arguments, which other users'
// process lists can read (#188 review 1: 13).
func TestEvidenceKeepsBranchNamesOutOfTheArguments(t *testing.T) {
	p, f, _ := newAdapter(t, Options{})
	f.graphql = func(args []string) ([]byte, error) {
		if isTips(args) {
			return tipsAnswer(headNow), nil
		}
		return evAnswerOf("main", []string{evNode(5, "secret-feat", "merged", "main", headFeat, true)}, false, []string{}, false), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"secret-feat", "never-pushed"})
	if err != nil || len(ev.MRs) != 1 {
		t.Fatalf("evidence %+v, %v", ev, err)
	}
	f.mu.Lock()
	raw := slices.Clone(f.raw)
	f.mu.Unlock()
	asked := 0
	for _, c := range raw {
		if c.argv[0] != "api" {
			continue
		}
		asked++
		want := []string{"api", "https://" + selfHosted + "/api/graphql", "--hostname", selfHosted, "--method", "POST", "--input", "-"}
		if !slices.Equal(c.argv, want) {
			t.Errorf("arguments %q, want %q", c.argv, want)
		}
		var body struct {
			Query     string            `json:"query"`
			Variables map[string]string `json:"variables"`
		}
		if err := json.Unmarshal(c.in, &body); err != nil || body.Query == "" || body.Variables["path"] != project {
			t.Errorf("standard input %q: %v", c.in, err)
		}
	}
	if asked != 3 {
		t.Fatalf("%d calls, want the project, the lists and the tips", asked)
	}
}

// A branch name that is not valid UTF-8 cannot be sent as it is: JSON would
// change its bytes, so GitLab would be asked about another name. It is not
// sent, and it is incomplete, never a branch without merge requests
// (#188 review 1: 14).
func TestEvidenceSendsNoInvalidUTF8(t *testing.T) {
	bad := "feat-\xff"
	p, f, _ := newAdapter(t, Options{})
	f.graphql = func(args []string) ([]byte, error) {
		for _, a := range args {
			if strings.Contains(a, "feat-") {
				t.Errorf("sent %q", a)
			}
		}
		return evAnswerOf("main", []string{}, false, []string{}, false), nil
	}
	ev, err := p.Evidence(context.Background(), selfHosted, project, []string{"other", bad})
	if err != nil || !ev.Incomplete[bad] || ev.Incomplete["other"] || f.count("graphql") != 1 {
		t.Fatalf("%v %+v, %d calls", err, ev, f.count("graphql"))
	}
}
