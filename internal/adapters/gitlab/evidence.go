package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

const (
	// evidenceBranches is how many branch names go in one evidence call;
	// Leftovers sends at most 100 per clone, so at most two chunks.
	evidenceBranches = 50
	// evidenceFirst is one page of merge requests: the size 0.4.0's lookup
	// asks for over a list of branches, tried against a real instance.
	evidenceFirst = 50
	// evidencePages bounds the calls one chunk may make for its lists; a
	// chunk still cut short after them is incomplete, every branch in it.
	evidencePages = 4
)

// EvidenceMR is one merge request from evidence, with what Leftovers
// weighs besides its state.
type EvidenceMR struct {
	MergeRequest
	HeadOID      string // the head commit GitLab last diffed (diffHeadSha); "" when unknown
	HeadRefOID   string // where the source branch on GitLab points now; "" when gone or unknown
	branchExists bool   // GitLab said the source branch exists (sourceBranchExists)
}

// Evidence is GitLab's fresh answer about source branch names.
type Evidence struct {
	MRs []EvidenceMR
	// Incomplete names the branches whose merge requests may not all be in
	// MRs: a list cut short, or an entry that could not be read.
	Incomplete map[string]bool
	// Bases names the branches an open merge request targets: the branch on
	// GitLab is still in use.
	Bases map[string]bool
	// Fork: the project is a fork. GitLab lists a project's own merge
	// requests only, so an open one from its branch into the project it was
	// forked from is not in MRs: its branches on GitLab are not known to be
	// free (#188 review 1: 3).
	Fork bool
}

// Evidence asks GitLab, now, about every merge request into the project
// (site and web as its addresses carry them, like Lookup) from each of
// branches, and which of them an open merge request targets. It never
// answers from the cache: a rate limit, a backoff or any error in GitLab's
// answer is an error, so Leftovers has no evidence rather than old evidence.
// A merge request from a fork is left out (its branch is another project's);
// one whose fork flag is missing, whose state is unknown, or whose list may
// be cut short marks its branch, or its whole chunk, incomplete.
//
// Calls: one project-only address check, then one per 50 branch names
// (branch names go as variables, never in the query text), one more per
// further page of either list (at most evidencePages per chunk), and one per
// chunk that has a merged merge request whose source branch still exists, for
// that branch's tip. Every one of them goes to one endpoint (endpointOf):
// https at the clone's own site, under the subfolder glab had at the host's
// yes, and only when that site is where glab sends the host's calls (readRoute;
// glab sends its token wherever a call goes, #188 review 1: 1). A change to
// glab's routing is a new login (keepYes), so it cannot move a call that
// carries branch names (#160 review 3: 1).
func (p *Provider) Evidence(ctx context.Context, site, web string, branches []string) (Evidence, error) {
	if p.off {
		return Evidence{}, errNotAsked
	}
	if !model.ValidGitLabSite(site) || !ValidPath(web) {
		return Evidence{}, errInvalidArg
	}
	// git allows no colon in a branch name; glab would read one in a field
	// as a placeholder (":branch") and change it. A name that is not valid
	// UTF-8 would be changed by JSON, and GitLab asked about another one
	// (#188 review 1: 14).
	brs := slices.DeleteFunc(cleanBranches(branches), func(b string) bool { return strings.ContainsRune(b, ':') || !utf8.ValidString(b) })
	ev := Evidence{Incomplete: map[string]bool{}, Bases: map[string]bool{}}
	// A name this adapter does not send (too long for GitLab, not one line,
	// a colon in it, not UTF-8) is not checked: it is incomplete, never a branch
	// without merge requests.
	for _, b := range branches {
		if _, sent := slices.BinarySearch(brs, b); !sent {
			ev.Incomplete[b] = true
		}
	}
	if len(brs) == 0 {
		return ev, nil
	}
	if p.glab() == "" {
		p.setHealth(source.StateMissing, "glab not found")
		return Evidence{}, errNoGlab
	}
	host := model.GitLabHostname(site)
	p.mu.Lock()
	h, current := p.answerLocked(host, knownFor)
	st := p.stampLocked(host)
	p.mu.Unlock()
	switch {
	case !current:
		return Evidence{}, errNotChecked
	case h.nowhere:
		return Evidence{}, errNowhere
	case !h.known:
		return Evidence{}, errNotKnown
	case h.api != site:
		// glab sends the host's token with every call, wherever it goes:
		// only glab's own https address for the host's API is asked, never
		// another port or service of the name (#188 review 1: 1).
		return Evidence{}, errNotChecked
	}
	path, ok := apiPath(web, h.subfolder)
	if !ok {
		return Evidence{}, fmt.Errorf("gitlab: %w", source.ErrRepoNotFound)
	}
	if err := p.stillAsk(host, st, h.subfolder); err != nil {
		return Evidence{}, err
	}
	// The answer kept may be minutes old, and glab pointed elsewhere and
	// logged in again since: its route is read again before the look's
	// first call to the host, once per look (#188 final check: 1).
	if err := source.OncePerLook(ctx, "gitlab route "+host, func() error { return p.sameRoute(ctx, host, h) }); err != nil {
		return Evidence{}, err
	}
	w := bound{where: where{host: host, path: path, site: site, web: web}, st: st, sub: h.subfolder, endpoint: endpointOf(site, h.subfolder)}
	// Every glab process of this look starts through the same gate as the
	// issue lister's (admit): a logout, a new login, a moved mount or a 429
	// recorded up to the start keeps the branch names in.
	ctx = runner.WithGate(ctx, p.admit(ctx, host, st, h.subfolder))
	fork, canonical, err := p.bindProject(ctx, w)
	if err != nil {
		return Evidence{}, err
	}
	ev.Fork, w.fork = fork, fork
	// GitLab finds the project by its path in any case and writes its
	// addresses with the path as it is spelt there: from here on that
	// spelling is the one asked about and checked (#188 review 1: 12).
	w.web, w.path = strings.TrimSuffix(w.web, w.path)+canonical, canonical
	for k := 0; k*evidenceBranches < len(brs); k++ {
		if err := p.evidenceChunk(ctx, w, chunk(brs, k, evidenceBranches), &ev); err != nil {
			return Evidence{}, err
		}
	}
	// A login found gone, or a new one, while the last call ran: what was
	// read with it is not passed on.
	p.mu.Lock()
	moved := p.stampLocked(host) != st
	p.mu.Unlock()
	if moved {
		return Evidence{}, errNotChecked
	}
	p.setHostHealth(host, "")
	p.setHealth(source.StateOK, "")
	return ev, nil
}

// sameRoute reads glab's subfolder and API site for host again (local
// config reads, nothing contacted) and says whether they are still the
// ones h was kept with. Read and different: a new login, as at a host check
// (keepYes): the generation moves, h goes, and the host's evidence is
// errLoginChanged. Not read: the host is not checked now (errNotChecked),
// and h stays, so a later read still compares with it.
func (p *Provider) sameRoute(ctx context.Context, host string, h hostAnswer) error {
	out, err := p.exec(ctx, "config", "get", "--host", host, "subfolder")
	api := ""
	if err == nil {
		var route glabRoute
		route, err = p.readRoute(ctx, host)
		api = route.site()
	}
	switch {
	case err != nil:
		return errNotChecked
	case strings.Trim(strings.TrimSpace(string(out)), "/") == h.subfolder && api == h.api:
		return nil
	}
	defer p.lockAuth()()
	if p.hosts[host] == h {
		p.newLoginLocked(host)
		delete(p.hosts, host)
	}
	return errLoginChanged
}

// endpointOf is the one address an evidence look's calls go to: GitLab's
// GraphQL API over https at site (the clone's host and web port), under
// sub, glab's subfolder for the host at its yes.
func endpointOf(site, sub string) string {
	if sub != "" {
		sub += "/"
	}
	return "https://" + site + "/" + sub + "api/graphql"
}

// bound is a project as Evidence asks about it, with the login it was
// checked under: glab's login generation for its host, the subfolder that
// login's config gave, and the endpoint every call goes to.
type bound struct {
	where
	st       authStamp
	sub      string
	endpoint string
	fork     bool // the project is a fork (Evidence.Fork)
}

// errOtherInstance: GitLab's own address for the project, or for the
// account that answered, is not the one the clone's origin names (another
// web port or subfolder, another project path): the instance at the
// endpoint may not be the clone's.
var errOtherInstance = errors.New("gitlab: the instance glab reaches does not give this clone's address for the project")

// bindQuery asks for the account's and the project's own addresses only,
// and whether the project is a fork (isForked: GitLab 16.9 and later; an
// older one answers with an error, and the clone is not checked).
const bindQuery = "query($path:ID!){currentUser{webUrl} project(fullPath:$path){webUrl isForked}}"

// bindProject asks GitLab at the endpoint for the project's own web address
// and the account's, with no branch name in the call, and requires both to
// be exactly the clone's (instanceOf). Only then do branch names go there.
// fork: the project is a fork (Evidence.Fork). canonical: the project's path
// as GitLab spells it, below the mount.
func (p *Provider) bindProject(ctx context.Context, w bound) (fork bool, canonical string, err error) {
	out, err := p.evidenceCall(ctx, w, bindQuery, nil)
	if err != nil {
		return false, "", err
	}
	var a struct {
		Data *struct {
			Project *struct {
				WebURL   *string `json:"webUrl"`
				IsForked *bool   `json:"isForked"`
			} `json:"project"`
		} `json:"data"`
	}
	if json.Unmarshal(out, &a) != nil || a.Data == nil || a.Data.Project == nil || a.Data.Project.WebURL == nil || a.Data.Project.IsForked == nil {
		return false, "", errUnexpected // instanceOf has read the addresses; this is the shape
	}
	// instanceOf found it the clone's project (sameProject): the same site
	// and mount, and the path but for its case.
	_, path, _ := webAddress(a.Data.Project.WebURL)
	rest, ok := strings.CutPrefix(path, mountOf(w.where))
	if !ok || !asciiEqualFold(rest, w.path) {
		return false, "", errUnexpected
	}
	return *a.Data.Project.IsForked, rest, nil
}

// instanceOf checks an answer from GitLab at w's endpoint: no error in it, an
// account (currentUser) at the clone's instance and mount (routeIs), the same
// account as the host's answers before (sameAccount: another is a new login),
// and the project at the clone's own address (sameProject). A project GitLab
// does not show, at the clone's instance, is source.ErrRepoNotFound.
func (p *Provider) instanceOf(out []byte, w bound) error {
	var a struct {
		Errors []json.RawMessage `json:"errors"`
		Data   *struct {
			CurrentUser json.RawMessage `json:"currentUser"`
			Project     *struct {
				WebURL *string `json:"webUrl"`
			} `json:"project"`
		} `json:"data"`
	}
	var user struct {
		WebURL *string `json:"webUrl"`
	}
	switch {
	case json.Unmarshal(out, &a) != nil || len(a.Errors) > 0 || a.Data == nil:
		return errUnexpected
	case string(a.Data.CurrentUser) == "null" && !p.sameAccount(w.host, w.st, "", true):
		// GitLab says outright that no one is logged in, after an answer
		// for an account: the login is gone, as for the issue lister
		// (#188 final check: 5).
		return errLoginChanged
	case len(a.Data.CurrentUser) == 0 || json.Unmarshal(a.Data.CurrentUser, &user) != nil || user.WebURL == nil:
		// No account: glab's login was not taken. What GitLab shows anyone
		// is not what the login sees.
		return errNotChecked
	case !routeIs(user.WebURL, w.where):
		return errOtherInstance
	case !p.sameAccount(w.host, w.st, *user.WebURL, false):
		return errLoginChanged
	case a.Data.Project == nil:
		return fmt.Errorf("gitlab: %w", source.ErrRepoNotFound)
	case !sameProject(a.Data.Project.WebURL, w.where):
		return errOtherInstance
	}
	return nil
}

// evidenceChunk asks about one chunk of branches and adds the answer to ev.
func (p *Provider) evidenceChunk(ctx context.Context, w bound, brs []string, ev *Evidence) error {
	in := map[string]bool{}
	for _, b := range brs {
		in[b] = true
	}
	wholeChunk := func() {
		for _, b := range brs {
			ev.Incomplete[b] = true
		}
	}
	var mrs []EvidenceMR
	seen := map[int]bool{}
	var at cursors
	want := lists{b: true, t: true, l: true}
	defaultBranch, haveDefault := "", false
	for page := 0; want.any(); page++ {
		if page == evidencePages || strings.ContainsRune(at.b+at.t+at.l, ':') {
			// Cut short after evidencePages calls, or a cursor glab would
			// read as a placeholder: the rest of the lists is not asked.
			wholeChunk()
			break
		}
		vars := map[string]string{}
		for i, b := range brs {
			vars["b"+strconv.Itoa(i)] = b
		}
		for _, c := range []struct {
			name, at string
			want     bool
		}{{"ba", at.b, want.b}, {"ta", at.t, want.t}, {"la", at.l, want.l}} {
			if c.want && c.at != "" {
				vars[c.name] = c.at
			}
		}
		out, err := p.evidenceCall(ctx, w, buildEvidenceQuery(len(brs), want, at), vars)
		if err != nil {
			return err
		}
		a, err := parseEvidenceAnswer(out, want)
		if err != nil {
			return err
		}
		if !haveDefault {
			defaultBranch, haveDefault = a.root, true
		}
		if want.b {
			for _, g := range *a.b.Nodes {
				if g == nil || !in[g.SourceBranch] {
					wholeChunk() // an entry that cannot be placed: any branch may miss it
					continue
				}
				switch {
				case g.SourceProjectID == nil || *g.SourceProjectID <= 0 || g.ProjectID <= 0:
					// Whose branch it is cannot be told: neither kept nor
					// left out as a fork's.
					ev.Incomplete[g.SourceBranch] = true
					continue
				case *g.SourceProjectID != g.ProjectID:
					continue // a fork's branch of the same name says nothing about this one
				}
				mr, v := toMR(&g.glMR, w.where, false)
				if v != shown || mr.OpenedAt.IsZero() || mr.State == model.PRStateMerged && mr.ClosedAt.IsZero() {
					// A state this adapter does not know, an address GitLab
					// does not confirm, or no time to rank it by (the newest
					// merge request from a branch decides).
					ev.Incomplete[g.SourceBranch] = true
					continue
				}
				head := g.DiffHeadSha != nil && commitRe.MatchString(*g.DiffHeadSha)
				if mr.State == model.PRStateMerged && (!head || mr.TargetBranch == "") {
					// What decides a merged one is not known: the head GitLab
					// merged, or the branch it merged into (#160 review 3: 23).
					ev.Incomplete[g.SourceBranch] = true
					continue
				}
				if seen[mr.IID] {
					continue // a page boundary moved under a new merge request
				}
				seen[mr.IID] = true
				mr.TargetDefault = defaultBranch != "" && mr.TargetBranch == defaultBranch
				e := EvidenceMR{MergeRequest: mr}
				if head {
					e.HeadOID = *g.DiffHeadSha
				} else if g.DiffHeadSha != nil && *g.DiffHeadSha != "" {
					ev.Incomplete[g.SourceBranch] = true
				}
				if g.SourceBranchExists == nil {
					// Left out or null: whether the branch is still on
					// GitLab is not known, so neither is its tip.
					ev.Incomplete[g.SourceBranch] = true
					continue
				}
				e.branchExists = *g.SourceBranchExists // its tip is asked below, when it matters
				mrs = append(mrs, e)
			}
			want.b, at.b = a.b.next()
		}
		// Open and locked (merging now) merge requests into the branches:
		// the branch on GitLab is still in use.
		for _, tl := range []struct {
			want *bool
			at   *string
			c    *targetConn
		}{{&want.t, &at.t, a.t}, {&want.l, &at.l, a.l}} {
			if !*tl.want {
				continue
			}
			for _, n := range *tl.c.Nodes {
				if n == nil || !in[n.TargetBranch] {
					wholeChunk()
					continue
				}
				ev.Bases[n.TargetBranch] = true
			}
			*tl.want, *tl.at = tl.c.next()
		}
	}
	if err := p.branchTips(ctx, w, mrs, ev); err != nil {
		return err
	}
	ev.MRs = append(ev.MRs, mrs...)
	return nil
}

// branchTips fills HeadRefOID for the merged merge requests whose source
// branch still exists on GitLab, in one call: where that branch points now;
// a branch with no tip in the answer is incomplete. Any other gets none, as
// on GitHub when the branch is gone.
func (p *Provider) branchTips(ctx context.Context, w bound, mrs []EvidenceMR, ev *Evidence) error {
	if w.fork {
		return nil // no branch of a fork's is listed: where it points is not asked
	}
	var ask []string
	for i := range mrs {
		if mrs[i].branchExists && mrs[i].State == model.PRStateMerged && mrs[i].HeadOID != "" && !slices.Contains(ask, mrs[i].SourceBranch) {
			ask = append(ask, mrs[i].SourceBranch)
		}
	}
	if len(ask) == 0 {
		return nil
	}
	vars := map[string]string{}
	for i, b := range ask {
		vars["r"+strconv.Itoa(i)] = "refs/heads/" + b
	}
	out, err := p.evidenceCall(ctx, w, buildTipsQuery(len(ask)), vars)
	if err != nil {
		return err
	}
	tips, err := parseTips(out, len(ask))
	if err != nil {
		return err
	}
	for i := range mrs {
		if j := slices.Index(ask, mrs[i].SourceBranch); j >= 0 && mrs[i].branchExists && mrs[i].State == model.PRStateMerged {
			if tips[j] == "-" {
				ev.Incomplete[ask[j]] = true
				continue
			}
			mrs[i].HeadRefOID = tips[j]
		}
	}
	return nil
}

// evidenceCall runs one query at w's endpoint, with vars (and w's path) as
// its GraphQL variables, in a body glab reads from its standard input, and
// checks that the answer is from the clone's instance and account
// (instanceOf). Branch
// names go as $b0…, refs as $r0… ("refs/heads/<name>", so a tag of the same
// name is never taken for the branch), cursors as $ba, $ta, $la. No value
// may hold a colon, which glab reads as a placeholder in a field: the rule
// stays with the body on standard input, so such a name is never sent.
func (p *Provider) evidenceCall(ctx context.Context, w bound, query string, vars map[string]string) ([]byte, error) {
	// The cheap way out before the call is built; the gate asks the same as
	// the process starts.
	if err := p.stillAsk(w.host, w.st, w.sub); err != nil {
		return nil, err
	}
	all := map[string]string{"path": w.path}
	for k, v := range vars {
		if strings.ContainsRune(v, ':') {
			return nil, errUnexpected
		}
		all[k] = v
	}
	// The body goes on glab's standard input, as the issue lister's with
	// pins does (issuesCall): no branch name is in glab's arguments, which
	// other users' process lists can read (#188 review 1: 13).
	body, err := json.Marshal(map[string]any{"query": query, "variables": all})
	if err != nil {
		return nil, errUnexpected
	}
	out, err := p.exec(runner.WithStdin(ctx, body), "api", w.endpoint, "--hostname", w.host, "--method", "POST", "--input", "-")
	if no := refusal(err); no != nil {
		return nil, no // the gate said no as the process was to start: nothing went out
	}
	if ee := (*runner.ExitError)(nil); err != nil && errors.As(err, &ee) && tokenRefused(ee.Stdout) {
		// GitLab refused the token: the host waits for a fresh login check.
		p.doubtLogin(w.host)
		p.setHostHealth(w.host, noteTokenRefused)
		return nil, errTokenRefused
	}
	if err != nil {
		// A partial answer is no answer here.
		_, ferr := p.failed(err, w.host)
		return nil, ferr
	}
	if err := p.instanceOf(out, w); err != nil {
		return nil, err
	}
	return out, nil
}

// lists says which of an evidence query's lists are asked for: the merge
// requests from the branches (b), and the open (t) and locked (l) ones into
// them.
type lists struct{ b, t, l bool }

func (w lists) any() bool { return w.b || w.t || w.l }

// cursors are where each list goes on; "" for its first page.
type cursors struct{ b, t, l string }

// buildEvidenceQuery: the merge requests from the branches (b), every state,
// newest first, and the open (t) and locked (l, being merged now) ones into
// them, each only while it has pages left; cursors are variables when set.
func buildEvidenceQuery(nBranches int, want lists, at cursors) string {
	var q, list strings.Builder
	q.WriteString("query($path:ID!")
	list.WriteString("[")
	for i := range nBranches {
		fmt.Fprintf(&q, ",$b%d:String!", i)
		if i > 0 {
			list.WriteString(",")
		}
		fmt.Fprintf(&list, "$b%d", i)
	}
	list.WriteString("]")
	conns := []struct {
		name, args, after, nodes string
		want                     bool
	}{
		{"b", fmt.Sprintf("sourceBranches:%s,first:%d,sort:CREATED_DESC", list.String(), evidenceFirst), at.b, "...F", want.b},
		{"t", fmt.Sprintf("targetBranches:%s,state:opened,first:%d", list.String(), evidenceFirst), at.t, "targetBranch", want.t},
		{"l", fmt.Sprintf("targetBranches:%s,state:locked,first:%d", list.String(), evidenceFirst), at.l, "targetBranch", want.l},
	}
	for _, c := range conns {
		if c.want && c.after != "" {
			fmt.Fprintf(&q, ",$%sa:String!", c.name)
		}
	}
	q.WriteString("){currentUser{webUrl} project(fullPath:$path){webUrl repository{rootRef} ")
	for _, c := range conns {
		if !c.want {
			continue
		}
		fmt.Fprintf(&q, "%s:mergeRequests(%s", c.name, c.args)
		if c.after != "" {
			fmt.Fprintf(&q, ",after:$%sa", c.name)
		}
		fmt.Fprintf(&q, "){pageInfo{hasNextPage endCursor} nodes{%s}} ", c.nodes)
	}
	q.WriteString("}}")
	if want.b {
		q.WriteString(" fragment F on MergeRequest{" + mrFields + " diffHeadSha sourceBranchExists}")
	}
	return q.String()
}

// buildTipsQuery: the commit each of $r0… names, in the project's repository.
func buildTipsQuery(n int) string {
	var q strings.Builder
	q.WriteString("query($path:ID!")
	for i := range n {
		fmt.Fprintf(&q, ",$r%d:String!", i)
	}
	q.WriteString("){currentUser{webUrl} project(fullPath:$path){webUrl repository{")
	for i := range n {
		fmt.Fprintf(&q, "c%d:commit(ref:$r%d){sha} ", i, i)
	}
	q.WriteString("}}}")
	return q.String()
}

// commitRe is a full commit id, SHA-1 or SHA-256.
var commitRe = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

type evMR struct {
	glMR
	DiffHeadSha        *string `json:"diffHeadSha"`
	SourceBranchExists *bool   `json:"sourceBranchExists"` // nil: left out or null, not known
}

type pageInfo struct {
	HasNextPage *bool   `json:"hasNextPage"`
	EndCursor   *string `json:"endCursor"`
}

// evConn and targetConn are one page of a list. Nodes is a pointer so that a
// list GitLab left out or answered null (no answer) is told from an empty
// one (the whole answer: none).
type evConn struct {
	PageInfo *pageInfo `json:"pageInfo"`
	Nodes    *[]*evMR  `json:"nodes"`
}

type targetConn struct {
	PageInfo *pageInfo `json:"pageInfo"`
	Nodes    *[]*struct {
		TargetBranch string `json:"targetBranch"`
	} `json:"nodes"`
}

// next: whether another page is to be asked, and from where.
func (c *evConn) next() (bool, string)     { return nextPage(c.PageInfo) }
func (c *targetConn) next() (bool, string) { return nextPage(c.PageInfo) }

func nextPage(pi *pageInfo) (bool, string) {
	if !*pi.HasNextPage {
		return false, ""
	}
	return true, *pi.EndCursor
}

type evAnswer struct {
	root string
	b    *evConn
	t, l *targetConn
}

// parseEvidenceAnswer reads one evidence answer. Any error GitLab reports,
// or a part asked for and missing, fails it whole; a project that is gone or
// not visible is source.ErrRepoNotFound.
func parseEvidenceAnswer(out []byte, want lists) (evAnswer, error) {
	var a struct {
		Errors []json.RawMessage `json:"errors"`
		Data   *struct {
			Project *struct {
				Repository *struct {
					// RootRef stays raw: left out (no answer) is told from
					// null (an empty project: no default branch yet).
					RootRef json.RawMessage `json:"rootRef"`
				} `json:"repository"`
				B *evConn     `json:"b"`
				T *targetConn `json:"t"`
				L *targetConn `json:"l"`
			} `json:"project"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &a); err != nil || len(a.Errors) > 0 || a.Data == nil {
		return evAnswer{}, errUnexpected
	}
	pr := a.Data.Project
	if pr == nil {
		return evAnswer{}, fmt.Errorf("gitlab: %w", source.ErrRepoNotFound)
	}
	if pr.Repository == nil || (want.b && !pr.B.whole()) || (want.t && !pr.T.whole()) || (want.l && !pr.L.whole()) {
		return evAnswer{}, errUnexpected
	}
	// The default branch: null for an empty project (nothing merged into
	// one); left out, empty or not a string is no answer.
	var root *string
	if len(pr.Repository.RootRef) == 0 || json.Unmarshal(pr.Repository.RootRef, &root) != nil || root != nil && *root == "" {
		return evAnswer{}, errUnexpected
	}
	res := evAnswer{b: pr.B, t: pr.T, l: pr.L}
	if root != nil {
		res.root = *root
	}
	return res, nil
}

// whole: the list came back with its nodes (an empty array counts) and
// page info that says whether, and from where, it goes on.
func (c *evConn) whole() bool     { return c != nil && c.Nodes != nil && pageWhole(c.PageInfo) }
func (c *targetConn) whole() bool { return c != nil && c.Nodes != nil && pageWhole(c.PageInfo) }

func pageWhole(pi *pageInfo) bool {
	return pi != nil && pi.HasNextPage != nil && (!*pi.HasNextPage || (pi.EndCursor != nil && *pi.EndCursor != ""))
}

// parseTips reads a tips answer: for each ref in order its commit, or "-"
// when there is none or it cannot be read.
func parseTips(out []byte, n int) ([]string, error) {
	var a struct {
		Errors []json.RawMessage `json:"errors"`
		Data   *struct {
			Project *struct {
				Repository map[string]json.RawMessage `json:"repository"`
			} `json:"project"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &a); err != nil || len(a.Errors) > 0 || a.Data == nil {
		return nil, errUnexpected
	}
	if a.Data.Project == nil {
		return nil, fmt.Errorf("gitlab: %w", source.ErrRepoNotFound)
	}
	if a.Data.Project.Repository == nil {
		return nil, errUnexpected
	}
	tips := make([]string, n)
	for i := range n {
		raw, ok := a.Data.Project.Repository["c"+strconv.Itoa(i)]
		if !ok {
			return nil, errUnexpected
		}
		var c *struct {
			Sha string `json:"sha"`
		}
		switch {
		case json.Unmarshal(raw, &c) != nil:
			tips[i] = "-"
		case c == nil:
			// Asked only for a branch GitLab just said exists, so no commit
			// is no answer (GitLab's lookup gives none after a repository read
			// error too); only sourceBranchExists false says the branch is
			// gone (#188 review 1: 6).
			tips[i] = "-"
		case commitRe.MatchString(c.Sha):
			tips[i] = c.Sha
		default:
			tips[i] = "-"
		}
	}
	return tips, nil
}
