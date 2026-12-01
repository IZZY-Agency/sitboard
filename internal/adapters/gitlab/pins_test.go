package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// pinCall is the last issue call's query and the route its environment
// pinned glab to.
type pinCall struct {
	query string
	env   []string
}

func lastIssueCall(t *testing.T, f *fakeGlab) pinCall {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.envs) - 1; i >= 0; i-- {
		c := f.envs[i]
		if len(c.args) > 1 && c.args[0] == "api" && c.args[1] == "graphql" {
			return pinCall{query: argValue(c.args, "query"), env: c.env}
		}
	}
	t.Fatal("no issue call")
	return pinCall{}
}

// pinsAt is numbers, each project's pinned numbers, as the board chose
// them under mount.
func pinsAt(mount string, numbers map[model.ForgeRepo][]int) map[model.ForgeRepo]model.PinsAsk {
	out := map[model.ForgeRepo]model.PinsAsk{}
	for r, ns := range numbers {
		out[r] = model.PinsAsk{Numbers: ns, Mount: mount}
	}
	return out
}

// pinsAsked is the pinned numbers a query asks of its first project, nil for
// none.
func pinsAsked(q string) []int {
	_, rest, ok := strings.Cut(q, "pins:issues(iids:[")
	if !ok {
		return nil
	}
	list, _, _ := strings.Cut(rest, "]")
	var out []int
	for _, s := range strings.Split(list, ",") {
		var n int
		if _, err := fmt.Sscanf(strings.Trim(s, `"`), "%d", &n); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// pinNode is one issue in a pins connection.
func pinNode(n int, state, title string) map[string]any {
	return map[string]any{"iid": fmt.Sprint(n), "state": state, "title": title, "updatedAt": "2026-11-20T10:00:00Z",
		"milestone": nil, "labels": map[string]any{"nodes": []any{}}}
}

// pinAnswer is GitLab's answer for one project at web (an https address
// without the scheme) listing listed, for the account at user ("" for no
// login), with pins as its pins connection (nil: no "pins" key).
func pinAnswer(user, web string, listed []int, pins []map[string]any) func([]string) ([]byte, error) {
	return func([]string) ([]byte, error) {
		nodes := []any{}
		for _, n := range listed {
			nodes = append(nodes, map[string]any{"iid": fmt.Sprint(n), "title": fmt.Sprintf("Sample issue %d", n), "updatedAt": "2026-11-20T10:00:00Z",
				"milestone": nil, "labels": map[string]any{"nodes": []any{}}})
		}
		p := map[string]any{"webUrl": "https://" + web, "issuesEnabled": true, "issues": map[string]any{"count": len(listed), "nodes": nodes}}
		if pins != nil {
			p["pins"] = map[string]any{"nodes": pins}
		}
		var cu any
		if user != "" {
			cu = map[string]any{"webUrl": "https://" + user}
		}
		return json.Marshal(map[string]any{"data": map[string]any{"currentUser": cu, "p0": p}})
	}
}

// The pinned numbers of a GitLab project go only to an endpoint verified in
// the same login generation (#182): glab is pinned to the route its config
// gives now (api_host, api_protocol, and the check's mount), and the call
// carries pins only when an answer of an earlier call pinned to that same
// route, in that login generation, came for an account at the project's
// site and mount (currentUser's webUrl). So the first look sends none, the
// next sends them; a changed api_host sends none until an answer verifies it
// again, and so does a new login.
func TestPinsGoOnlyToARouteAnAnswerVerified(t *testing.T) {
	repo := glRepo(selfHosted, project)
	pinned := map[model.ForgeRepo][]int{repo: {900, 901}}
	p, f, _ := newAdapter(t, Options{})
	f.graphql = pinAnswer(selfHosted+"/sample-user", selfHosted+"/"+project, []int{1}, []map[string]any{pinNode(900, "opened", "Pinned sample")})
	look := func() pinCall {
		t.Helper()
		if _, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt("", pinned)); err != nil {
			t.Fatal(err)
		}
		return lastIssueCall(t, f)
	}
	wantEnv := func(c pinCall, apiHost string) {
		t.Helper()
		want := []string{"GITLAB_API_HOST=" + apiHost, "GLAB_API_PROTOCOL=https", "GITLAB_SUBFOLDER=/"}
		if !slices.Equal(c.env, want) {
			t.Fatalf("env %q, want %q", c.env, want)
		}
	}
	c := look()
	wantEnv(c, selfHosted) // api_host unset: the host itself
	if got := pinsAsked(c.query); got != nil {
		t.Fatalf("pins before any answer verified the route: %v", got)
	}
	c = look()
	wantEnv(c, selfHosted)
	if got := pinsAsked(c.query); !slices.Equal(got, []int{900, 901}) {
		t.Fatalf("verified route: pins %v", got)
	}

	f.setRoute(selfHosted, selfHosted+":8443", "https") // glab's api_host moved to another port
	for range 2 {
		c = look()
		wantEnv(c, selfHosted+":8443")
		if got := pinsAsked(c.query); got != nil {
			t.Fatalf("pins went to an api host other than the project's site: %v", got)
		}
	}
	f.setRoute(selfHosted, selfHosted, "https") // back to the site: verified again first
	if got := pinsAsked(look().query); got != nil {
		t.Fatalf("pins went to a route not verified since it changed: %v", got)
	}
	if got := pinsAsked(look().query); !slices.Equal(got, []int{900, 901}) {
		t.Fatalf("the route, verified again: pins %v", got)
	}

	p.mu.Lock()
	p.newLoginLocked(selfHosted) // a new login: a new generation
	p.hosts[selfHosted] = hostAnswer{at: p.now(), known: true}
	p.mu.Unlock()
	if got := pinsAsked(look().query); got != nil {
		t.Fatalf("pins went out in a login generation no answer verified: %v", got)
	}
	if got := pinsAsked(look().query); !slices.Equal(got, []int{900, 901}) {
		t.Fatalf("verified again: pins %v", got)
	}
}

// What never verifies a route: an answer with no login (currentUser null),
// one for an account at another site (glab reached another instance) or
// under another mount, and a route over plain http. An api host other than
// the project's site (with its port) never carries pins, even when its
// answers name the site (a restored copy of the instance keeps its address).
// A route glab's config cannot be read for runs as before, unpinned, with
// no pins.
func TestPinsNeverGoWithoutAVerifiedHTTPSRoute(t *testing.T) {
	repo := glRepo(selfHosted, project)
	pinned := map[model.ForgeRepo][]int{repo: {900}}
	for name, c := range map[string]struct {
		user, proto, apiHost string
		noConfig             bool
	}{
		"no login":         {user: "", proto: "https"},
		"another port":     {user: selfHosted + ":8443/sample-user", proto: "https"},
		"another mount":    {user: selfHosted + "/gitlab/sample-user", proto: "https"},
		"plain http":       {user: selfHosted + "/sample-user", proto: "http"},
		"unreadable route": {user: selfHosted + "/sample-user", proto: "https", noConfig: true},
		"another api host": {user: selfHosted + "/sample-user", proto: "https", apiHost: "staging.example.org"},
	} {
		t.Run(name, func(t *testing.T) {
			p, f, _ := newAdapter(t, Options{})
			f.setRoute(selfHosted, c.apiHost, c.proto)
			f.configFails = map[string]bool{"api_host": c.noConfig} // api_protocol still reads "https"
			f.graphql = pinAnswer(c.user, selfHosted+"/"+project, []int{1}, nil)
			for range 3 {
				if _, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt("", pinned)); err != nil {
					t.Fatal(err)
				}
				call := lastIssueCall(t, f)
				if got := pinsAsked(call.query); got != nil {
					t.Fatalf("pins went out: %v", got)
				}
				if c.noConfig && len(call.env) != 0 {
					t.Fatalf("an unread route pinned glab: %q", call.env)
				}
			}
		})
	}
}

// A host whose api route glab's config cannot be read for is still logged
// in, checked cold: its issues are listed as on main, unpinned and with no
// pins (#187's fallback), and Leftovers, which needs that route, does not
// ask it (#188 final check: 7).
func TestUnreadableRouteKeepsTheLogin(t *testing.T) {
	for _, key := range []string{"api_host", "api_protocol"} {
		repo := glRepo(selfHosted, project)
		p, f, _ := newUnchecked(t)
		f.configFails = map[string]bool{key: true}
		approve(t, p, selfHosted)
		f.graphql = pinAnswer(selfHosted+"/sample-user", selfHosted+"/"+project, []int{1}, nil)
		got, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt("", map[model.ForgeRepo][]int{repo: {900}}))
		if err != nil || len(got) != 1 || got[0].State != model.RepoIssuesOK || len(got[0].List) != 1 {
			t.Fatalf("%s: %v %+v", key, err, got)
		}
		if call := lastIssueCall(t, f); pinsAsked(call.query) != nil || len(call.env) != 0 {
			t.Fatalf("%s: pins %v, env %q", key, pinsAsked(call.query), call.env)
		}
		if _, err := p.Evidence(context.Background(), selfHosted, project, []string{"feat"}); !errors.Is(err, source.ErrNotChecked) || f.count("bind") != 0 {
			t.Fatalf("%s: evidence %v, %d calls", key, err, f.count("bind"))
		}
		// Read again later: no look asked the unread route, so no login
		// changed with it.
		p.mu.Lock()
		st := p.stampLocked(selfHosted)
		p.mu.Unlock()
		f.configFails = nil
		recheck(t, p, selfHosted)
		p.mu.Lock()
		moved := p.stampLocked(selfHosted) != st
		p.mu.Unlock()
		if moved {
			t.Fatalf("%s: a route read at last is a new login", key)
		}
	}
}

// With no pins the call is main's, byte for byte, and glab is not pinned:
// no config is read for the route.
func TestNoPinsChangeNothing(t *testing.T) {
	other := "example-org/other-repo"
	repos := []model.ForgeRepo{glRepo(selfHosted, project), glRepo(selfHosted, other)}
	p, f, _ := newAdapter(t, Options{})
	f.graphql = ok(issuesAnswer(issuesProject(selfHosted+"/"+project, 1, issueNode(1, "Sample issue")), issuesProject(selfHosted+"/"+other, 0)))
	if _, err := (&Source{p: p}).OpenIssues(context.Background(), repos, nil); err != nil {
		t.Fatal(err)
	}
	c := lastIssueCall(t, f)
	if c.query != mainQuery2 || len(c.env) != 0 {
		t.Fatalf("query %q, env %q", c.query, c.env)
	}
	if n := f.countConfig("api_host") + f.countConfig("api_protocol"); n != 0 {
		t.Fatalf("%d route reads with no pin", n)
	}
}

// unseen is GitLab's answer for pinned number n left out of a whole pins
// connection.
func unseen(n int) model.PinnedIssue {
	return model.PinnedIssue{OpenIssue: model.OpenIssue{Number: n}, State: model.PinUnseen}
}

// verifiedAdapter is a provider whose route to selfHosted an answer has
// verified, answering with answer from then on.
func verifiedAdapter(t *testing.T, repo model.ForgeRepo, answer func([]string) ([]byte, error)) (*Provider, *fakeGlab) {
	t.Helper()
	p, f, _ := newAdapter(t, Options{})
	f.graphql = pinAnswer(selfHosted+"/sample-user", selfHosted+"/"+project, []int{1}, nil)
	if _, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt("", map[model.ForgeRepo][]int{repo: {900}})); err != nil {
		t.Fatal(err)
	}
	f.graphql = answer
	return p, f
}

// An issue GitLab lists in a project's pins connection is open or closed as
// it says, with its title; a number a whole connection leaves out is
// unseen (not found, or not visible to this login, as a confidential issue
// is to a guest): never gone, its row keeps only its number and link. Only a
// connection that came whole counts (each node a valid iid asked, none
// twice, no more than asked); an error under the pins, or a pins answer in
// another shape, answers no pin and costs the project's list nothing. (An
// answer with no login after a login is a login gone:
// TestAnAnswerWithNoLoginAfterOneForAnAccountIsALoginGone.)
func TestPinAnswersAreReadWhole(t *testing.T) {
	repo := glRepo(selfHosted, project)
	user, web := selfHosted+"/sample-user", selfHosted+"/"+project
	open, closed := pinNode(900, "opened", "Pinned sample"), pinNode(901, "closed", "Closed sample")
	withErr := func(f func([]string) ([]byte, error), path string) func([]string) ([]byte, error) {
		return func(args []string) ([]byte, error) {
			raw, _ := f(args)
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			m["errors"] = []any{map[string]any{"message": "sample", "path": strings.Split(path, "/")}}
			return json.Marshal(m)
		}
	}
	malformed := func([]string) ([]byte, error) {
		raw, _ := pinAnswer(user, web, []int{1}, nil)(nil)
		return []byte(strings.Replace(string(raw), `"issuesEnabled":true`, `"issuesEnabled":true,"pins":{"nodes":"sample"}`, 1)), nil
	}
	for name, c := range map[string]struct {
		answer func([]string) ([]byte, error)
		want   []model.PinnedIssue
	}{
		"open and closed": {pinAnswer(user, web, []int{1}, []map[string]any{closed, open}), []model.PinnedIssue{
			{OpenIssue: model.OpenIssue{Number: 900, Title: "Pinned sample"}, State: model.PinOpen},
			{OpenIssue: model.OpenIssue{Number: 901, Title: "Closed sample"}, State: model.PinClosed},
			unseen(902),
		}},
		"locked is open":       {pinAnswer(user, web, []int{1}, []map[string]any{pinNode(900, "locked", "Locked sample")}), []model.PinnedIssue{{OpenIssue: model.OpenIssue{Number: 900, Title: "Locked sample"}, State: model.PinOpen}, unseen(901), unseen(902)}},
		"a state not known":    {pinAnswer(user, web, []int{1}, []map[string]any{pinNode(900, "merged", "Odd sample"), closed}), []model.PinnedIssue{{OpenIssue: model.OpenIssue{Number: 901, Title: "Closed sample"}, State: model.PinClosed}, unseen(902)}},
		"none listed":          {pinAnswer(user, web, []int{1}, []map[string]any{}), []model.PinnedIssue{unseen(900), unseen(901), unseen(902)}},
		"an iid twice":         {pinAnswer(user, web, []int{1}, []map[string]any{open, open}), nil},
		"an iid not asked":     {pinAnswer(user, web, []int{1}, []map[string]any{open, pinNode(903, "opened", "Other")}), nil},
		"more than asked":      {pinAnswer(user, web, []int{1}, []map[string]any{open, closed, pinNode(902, "opened", "A"), pinNode(902, "opened", "B")}), nil},
		"not an iid":           {pinAnswer(user, web, []int{1}, []map[string]any{pinNode(0, "opened", "Zero")}), nil},
		"a null node":          {pinAnswer(user, web, []int{1}, []map[string]any{open, nil}), nil},
		"an error on the pins": {withErr(pinAnswer(user, web, []int{1}, []map[string]any{open}), "p0/pins/nodes/0"), nil},
		"in another shape":     {malformed, nil},
	} {
		t.Run(name, func(t *testing.T) {
			p, f := verifiedAdapter(t, repo, c.answer)
			got, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt("", map[model.ForgeRepo][]int{repo: {900, 901, 902}}))
			if err != nil || len(got) != 1 || got[0].State != model.RepoIssuesOK || len(got[0].List) != 1 {
				t.Fatalf("the list: %+v, %v", got, err)
			}
			if asked := pinsAsked(lastIssueCall(t, f).query); !slices.Equal(asked, []int{900, 901, 902}) {
				t.Fatalf("asked %v", asked)
			}
			var pins []model.PinnedIssue
			for _, pi := range got[0].Pinned {
				pi.UpdatedAt, pi.Labels = time.Time{}, nil
				pins = append(pins, pi)
			}
			if !reflect.DeepEqual(pins, c.want) {
				t.Fatalf("pinned %+v, want %+v", pins, c.want)
			}
		})
	}
}

// An answer with no login (currentUser null) after one for an account is a
// login gone (#182, r1 F7): nothing read in that look is passed on (the
// core drops what the old login brought, its pins' titles with it; the
// pins stay), and the route it verified carries no pin again until an
// answer for a login verifies it anew.
func TestAnAnswerWithNoLoginAfterOneForAnAccountIsALoginGone(t *testing.T) {
	repo := glRepo(selfHosted, project)
	pinned := map[model.ForgeRepo][]int{repo: {900}}
	withLogin := pinAnswer(selfHosted+"/sample-user", selfHosted+"/"+project, []int{1}, []map[string]any{pinNode(900, "opened", "Confidential sample")})
	p, f := verifiedAdapter(t, repo, withLogin)
	look := func() ([]model.RepoIssues, []int, error) {
		t.Helper()
		got, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt("", pinned))
		return got, pinsAsked(lastIssueCall(t, f).query), err
	}
	if _, asked, err := look(); err != nil || !slices.Equal(asked, []int{900}) {
		t.Fatalf("verified: pins %v, err %v", asked, err)
	}
	f.graphql = pinAnswer("", selfHosted+"/"+project, []int{1}, nil)
	if got, _, err := look(); !errors.Is(err, source.ErrLoginChanged) || got != nil {
		t.Fatalf("no login after a login: %v, err %v", got, err)
	}
	p.mu.Lock()
	p.hosts[selfHosted] = hostAnswer{at: p.now(), known: true} // a login check passes again
	p.mu.Unlock()
	f.graphql = withLogin
	if _, asked, err := look(); err != nil || asked != nil {
		t.Fatalf("pins went over a route verified before the login went: %v, err %v", asked, err)
	}
	if _, asked, err := look(); err != nil || !slices.Equal(asked, []int{900}) {
		t.Fatalf("verified anew: pins %v, err %v", asked, err)
	}
}

// A call that carries pinned numbers sends its GraphQL body on glab's
// standard input (r1 F10): neither the numbers nor the project paths are in
// glab's arguments, which another user's process list can read. A call
// without pins is as before.
func TestPinnedNumbersStayOutOfGlabsArguments(t *testing.T) {
	repo := glRepo(selfHosted, project)
	pinned := map[model.ForgeRepo][]int{repo: {900, 901}}
	p, f, _ := newAdapter(t, Options{})
	f.graphql = pinAnswer(selfHosted+"/sample-user", selfHosted+"/"+project, []int{1}, []map[string]any{pinNode(900, "opened", "Pinned sample")})
	var calls []envCall
	for range 2 {
		if _, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt("", pinned)); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		for _, c := range slices.Backward(f.envs) {
			if len(c.argv) > 1 && c.argv[1] == "graphql" {
				calls = append(calls, c)
				break
			}
		}
		f.mu.Unlock()
	}
	if len(calls) != 2 {
		t.Fatalf("calls %+v", calls)
	}
	before, with := calls[0], calls[1]
	if before.in != nil || argValue(before.argv, "p0") != project || pinsAsked(argValue(before.argv, "query")) != nil {
		t.Fatalf("a call without pins: %q, stdin %q", before.argv, before.in)
	}
	if want := []string{"api", "graphql", "--hostname", selfHosted, "--method", "POST", "--input", "-"}; !slices.Equal(with.argv, want) {
		t.Fatalf("a call with pins: argv %q, want %q", with.argv, want)
	}
	var body struct {
		Query     string            `json:"query"`
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(with.in, &body); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(pinsAsked(body.Query), []int{900, 901}) || !reflect.DeepEqual(body.Variables, map[string]string{"p0": project}) {
		t.Fatalf("body %+v", body)
	}
}

// Pinned numbers carry the mount the board chose them under (r1 F4): a call
// carries them only when that is the mount of the route its look is
// admitted with, so numbers chosen for /tools/group/app never go to the
// root project tools/group/app, nor the other way round.
func TestPinsGoOnlyUnderTheMountTheyWereChosenUnder(t *testing.T) {
	repo := glRepo(selfHosted, "tools/"+project)
	p, f, _ := newUnchecked(t)
	f.sub = map[string]string{selfHosted: "tools"}
	approve(t, p, selfHosted)
	f.graphql = pinAnswer(selfHosted+"/tools/sample-user", selfHosted+"/tools/"+project, []int{1}, []map[string]any{pinNode(900, "opened", "Pinned sample")})
	look := func(mount string) []int {
		t.Helper()
		if _, err := (&Source{p: p}).OpenIssues(context.Background(), []model.ForgeRepo{repo}, pinsAt(mount, map[model.ForgeRepo][]int{repo: {900}})); err != nil {
			t.Fatal(err)
		}
		return pinsAsked(lastIssueCall(t, f).query)
	}
	look("tools") // its answer verifies the route
	if got := look(""); got != nil {
		t.Fatalf("chosen at the root, sent under /tools: %v", got)
	}
	if got := look("tools/sub"); got != nil {
		t.Fatalf("chosen under another mount, sent under /tools: %v", got)
	}
	if got := look("tools"); !slices.Equal(got, []int{900}) {
		t.Fatalf("chosen under /tools: %v", got)
	}
}
