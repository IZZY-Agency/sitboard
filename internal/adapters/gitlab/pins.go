package gitlab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/model"
)

// Pinned issues asked by number on GitLab (#182). A project's pinned
// numbers are asked in its own alias of the issue call, as a second issues
// connection ("pins", buildIssuesQuery), and only to an endpoint verified in
// the same login generation:
//
//   - The call's glab is pinned to a route: the api_host and api_protocol
//     glab's config gives the host now (readRoute: two local `glab config
//     get` calls, made only for a host with pins), and the mount of the
//     host's login check (GITLAB_SUBFOLDER, "/" for none). glab takes these
//     from its environment over its config, so a config changed after the
//     read cannot send the call elsewhere.
//   - The numbers go only when an answer of an earlier call pinned to that
//     same route, in the same login generation (authStamp), came for an
//     account at the project's site and mount (currentUser's webUrl:
//     routeIs) and the route is https (routeSeen, verifiedFor). Until then,
//     and after api_host or api_protocol changed, a new login, or a logout,
//     the call goes out with no number; its answer can verify the route for
//     the next one.
//   - A number GitLab leaves out is unseen, never gone (parsePinned): the
//     pin stays and its row has its number and link only.
//   - Pins never add a call nor change which projects share one: a call
//     carries what fits the complexity its projects leave, and at most 100
//     of a project (fitPins); the rest wait for later looks, in turn. When
//     GitLab refuses a call with pins as too complex, that host's calls
//     carry half as much from then on (lowerPinRoom).
//
// A host with no pin is asked as before: no route read, glab not pinned,
// the query byte for byte what it was.

// glabRoute is where glab sends a host's API calls, as its config writes it
// (readRoute): api_protocol, and api_host (the host itself when the config
// has none), each trimmed and nothing else. The issue lister's route
// (pinnable) and Leftovers' API site (site) are two views of it, so the two
// never disagree about where a call carrying the token may go (#189).
type glabRoute struct{ apiHost, proto string }

// verified is a route an issue answer showed to reach a site and mount, and
// the login generation it did so in.
type verified struct {
	route glabRoute
	st    authStamp
}

// readRoute is the one reader of host's route in glab's config: its
// api_protocol, then, for https or http, its api_host (local `glab config
// get` calls, nothing contacted; glab 1.133 answers "https" and "" when
// they are not set, and then calls the host name). err is a read that failed: nothing is
// learned about the route. A protocol glab does not know is read with no
// api host; so is plain http whose api_host does not read, for nothing that
// needs one goes over http (no pins, no Leftovers).
func (p *Provider) readRoute(ctx context.Context, host string) (glabRoute, error) {
	get := func(key string) (string, error) {
		out, err := p.exec(ctx, "config", "get", "--host", host, key)
		return strings.TrimSpace(string(out)), err
	}
	proto, err := get("api_protocol")
	if err != nil {
		return glabRoute{}, err
	}
	if proto != "https" && proto != "http" {
		return glabRoute{proto: proto}, nil
	}
	api, err := get("api_host")
	switch {
	case err != nil && proto == "https":
		return glabRoute{}, err
	case err != nil:
		return glabRoute{proto: proto}, nil
	case api == "":
		api = host
	}
	return glabRoute{apiHost: api, proto: proto}, nil
}

// pinnable: glab may be pinned to r (env) for the issue lister's calls: a
// protocol glab knows and an api host that is a host with an optional web
// port, written as GitLab writes one (no capitals, no ":443"). Otherwise
// no pin goes, and the calls go unpinned.
func (r glabRoute) pinnable() bool {
	return (r.proto == "https" || r.proto == "http") && model.ValidGitLabSite(r.apiHost)
}

// site is the https site r sends calls to, its token with them, as glab's
// config writes it; "" when r is not https. A call goes only to a valid
// site equal to it (Evidence, verifiedFor), so an api host GitLab would
// not write (capitals, ":443", a path) is reached by none.
func (r glabRoute) site() string {
	if r.proto != "https" {
		return ""
	}
	return r.apiHost
}

// env pins glab to r under the mount sub ("" for none): what a call that
// may carry pinned numbers adds to glab's environment.
func (r glabRoute) env(sub string) []string {
	return []string{"GITLAB_API_HOST=" + r.apiHost, "GLAB_API_PROTOCOL=" + r.proto, "GITLAB_SUBFOLDER=/" + sub}
}

// routeKey names a site and mount as routeIs checks them.
func routeKey(w where) string { return w.site + mountOf(w) }

// routeSeen records, for each of asks whose route the answer for account
// showed (routeIs), that route reaches its site and mount in login
// generation st. An answer read under an older stamp records nothing.
func (p *Provider) routeSeen(st authStamp, route glabRoute, account string, asks []issueAsk) {
	if account == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, a := range asks {
		if p.stampLocked(a.w.host) != st || !routeIs(&account, a.w) {
			continue
		}
		if _, seen := p.routes[routeKey(a.w)]; !seen && len(p.routes) >= 256 {
			clear(p.routes)
		}
		p.routes[routeKey(a.w)] = verified{route: route, st: st}
	}
}

// verifiedFor says whether pinned numbers may go to w's site and mount over
// route in login generation st: route is https to the project's own site
// (api host and port exactly the site's: another api host, such as a
// restored copy of the instance that still answers with the site's
// addresses, is asked for lists only), and an earlier answer in st verified
// it (routeSeen).
func (p *Provider) verifiedFor(st authStamp, route glabRoute, w where) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return route.proto == "https" && route.apiHost == w.site && p.stampLocked(w.host) == st && p.routes[routeKey(w)] == verified{route: route, st: st}
}

// issueCallBudget is the complexity a call may be estimated at
// (issueCallCost): 10 points under the limit GitLab gives a call without a
// login (200). A full call of 8 projects without pins is 157.
const issueCallBudget = 190

// pinsCost is what a project's connection for k pinned numbers adds to a
// call: GitLab scores it by its page size (first: k), measured 14 for one
// pin and 79 for 100 on gitlab.com (27 Nov 2026); this is never below that.
func pinsCost(k int) int { return 14 + (2*k+1)/3 }

// issueCallCost is a call's estimated complexity: 5, 19 a project, and its
// pins' connection (pinsCost).
func issueCallCost(asks []issueAsk) int {
	cost := 5 + 19*len(asks)
	for _, a := range asks {
		if k := len(a.pins); k > 0 {
			cost += pinsCost(k)
		}
	}
	return cost
}

// pinsPage is the most pinned numbers one project's connection asks:
// GitLab lists at most 100 nodes a connection (its GraphQL page size), and
// 100 is the most measured (pinsCost).
const pinsPage = 100

// fitPins keeps, of the pins of chunk (one call's projects), what fits the
// complexity issueCallBudget leaves once the projects are counted, and no
// more than host's pin room (lowerPinRoom): pins never change which
// projects share a call, nor add one. What does not fit waits for later
// looks, in turn: the room goes first to the project least recently given
// pins (pinServed), whatever call it is in (the board's projects of a call
// change from look to look past its 100 a look), and each project's turn
// starts at the pin after the last it asked, at most pinsPage of them, so
// every pin is asked within a few looks.
func (p *Provider) fitPins(host string, chunk []issueAsk) {
	room := issueCallBudget - issueCallCost(withoutPins(chunk))
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, ok := p.pinRoom[host]; ok {
		room = min(room, r)
	}
	order := make([]int, len(chunk))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(x, y int) int {
		return cmp.Compare(p.pinServed[chunk[x].repo], p.pinServed[chunk[y].repo])
	})
	for _, i := range order {
		a := &chunk[i]
		all := a.pins
		a.pins = nil
		k := min(len(all), pinsPage)
		for k > 0 && pinsCost(k) > room {
			k--
		}
		if k == 0 {
			continue
		}
		if _, seen := p.pinFrom[a.repo]; !seen && len(p.pinFrom) >= 4096 {
			clear(p.pinFrom)
		}
		if _, seen := p.pinServed[a.repo]; !seen && len(p.pinServed) >= 4096 {
			clear(p.pinServed)
		}
		from := p.pinFrom[a.repo] % len(all)
		a.pins = append(slices.Clone(all[from:]), all[:from]...)[:k]
		p.pinFrom[a.repo] = (from + k) % len(all)
		p.pinTurns++
		p.pinServed[a.repo] = p.pinTurns
		room -= pinsCost(k)
	}
}

// pinsCarried is what the pins of chunk add to its call (issueCallCost).
func pinsCarried(chunk []issueAsk) int {
	return issueCallCost(chunk) - issueCallCost(withoutPins(chunk))
}

// complexityRe is GitLab's message for a query over its complexity limit
// (graphql-ruby's; testdata/fixtures/glab/1.131.0/complexity-error.json).
var complexityRe = regexp.MustCompile(`^Query has complexity of [0-9]+, which exceeds max complexity of [0-9]+$`)

// complexityRefused says whether out, what glab printed for a call, is
// GitLab refusing the whole query as too complex: no data, and that error.
func complexityRefused(out []byte) bool {
	var r struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.Unmarshal(out, &r) != nil || (len(r.Data) > 0 && string(r.Data) != "null") {
		return false
	}
	for _, e := range r.Errors {
		if complexityRe.MatchString(e.Message) {
			return true
		}
	}
	return false
}

// stdoutOf is what glab printed for a call: raw, or, for a call that
// failed, its standard output.
func stdoutOf(raw []byte, err error) []byte {
	if ee := (*runner.ExitError)(nil); errors.As(err, &ee) {
		return ee.Stdout
	}
	return raw
}

// lowerPinRoom halves the pin room of host's calls after GitLab refused one
// whose pins added carried to it as too complex: GitLab scores pins higher
// than pinsCost says, so from then on, for the run, a call of host carries
// pins adding at most half that (none once half is less than one pin costs,
// 15). The projects' own part is never cut: it is what a call without pins
// scores (measured). A late refusal, of a call fitted before the room was
// lowered, never raises it again.
func (p *Provider) lowerPinRoom(host string, carried int) {
	room := carried / 2
	p.mu.Lock()
	defer p.mu.Unlock()
	if r, ok := p.pinRoom[host]; ok {
		room = min(room, r)
	} else if len(p.pinRoom) >= 256 {
		clear(p.pinRoom)
	}
	p.pinRoom[host] = room
}

// withoutPins is asks with no pins.
func withoutPins(asks []issueAsk) []issueAsk {
	out := slices.Clone(asks)
	for i := range out {
		out[i].pins = nil
	}
	return out
}

// pinFields are asked for each pinned issue: what a listed one has, and its
// state.
var pinFields = `iid state title updatedAt milestone{title dueDate} labels(first:` + strconv.Itoa(model.MaxIssueLabels) + `){nodes{title}}`

// parsePinned reads raw, the pins connection of one project's answer, asked
// for pins: an issue it lists is open or closed as GitLab says. Only a
// connection that came whole counts: its nodes, each a valid iid asked, none
// twice (so no more of them than asked); anything else answers nothing. An
// iid a whole connection leaves out is model.PinUnseen: GitLab lists no
// issue the login cannot see (a confidential one, to a guest) and says
// nothing of it, so it is never taken for gone.
func parsePinned(raw json.RawMessage, pins []int) []model.PinnedIssue {
	var c *struct {
		Nodes *[]*glIssue `json:"nodes"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &c) != nil || c == nil || c.Nodes == nil {
		return nil
	}
	found := map[int]model.PinnedIssue{}
	for _, n := range *c.Nodes {
		if n == nil {
			return nil
		}
		is, ok := n.openIssue()
		if _, twice := found[is.Number]; !ok || twice || !slices.Contains(pins, is.Number) {
			return nil
		}
		switch n.State {
		case "opened", "locked":
			found[is.Number] = model.PinnedIssue{OpenIssue: is, State: model.PinOpen}
		case "closed":
			found[is.Number] = model.PinnedIssue{OpenIssue: is, State: model.PinClosed}
		default:
			found[is.Number] = model.PinnedIssue{} // a state this build does not know: no answer
		}
	}
	var out []model.PinnedIssue
	for _, n := range pins {
		pi, ok := found[n]
		switch {
		case !ok:
			out = append(out, model.PinnedIssue{OpenIssue: model.OpenIssue{Number: n}, State: model.PinUnseen})
		case pi.State != "":
			out = append(out, pi)
		}
	}
	return out
}
