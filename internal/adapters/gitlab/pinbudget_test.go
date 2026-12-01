package gitlab

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/model"
)

// pinRepos is n sample projects on site.
func pinRepos(site string, n int) []model.ForgeRepo {
	out := make([]model.ForgeRepo, n)
	for i := range out {
		out[i] = glRepo(site, fmt.Sprintf("example-org/r%d", i))
	}
	return out
}

// nums is n numbers from from on.
func nums(from, n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = from + i
	}
	return out
}

// everyProjectAt answers each project a call asks with no open issues, at
// site, for sample-user there: an answer that verifies the route.
func everyProjectAt(site string) func([]string) ([]byte, error) {
	return func(args []string) ([]byte, error) {
		var parts []string
		for i := 0; argValue(args, "p"+strconv.Itoa(i)) != ""; i++ {
			parts = append(parts, issuesProject(site+"/"+argValue(args, "p"+strconv.Itoa(i)), 0))
		}
		return issuesAnswerAs(`{"webUrl":"https://`+site+`/sample-user"}`, parts...), nil
	}
}

// issueQueries is the query of each issue call f recorded after its first
// from calls.
func issueQueries(f *fakeGlab, from int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.envs[from:] {
		if len(c.args) > 1 && c.args[0] == "api" && c.args[1] == "graphql" {
			out = append(out, argValue(c.args, "query"))
		}
	}
	return out
}

func callsSoFar(f *fakeGlab) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.envs)
}

// pinsIn is every pinned number query q asks, what q is estimated to
// score (5, 19 a project, and each pins connection by its size), and the
// most one connection asks.
func pinsIn(q string) (pins []int, est, most int) {
	est = 5 + 19*strings.Count(q, ":project(fullPath:")
	for rest := q; ; {
		_, after, ok := strings.Cut(rest, "pins:issues(iids:[")
		if !ok {
			return pins, est, most
		}
		list, tail, _ := strings.Cut(after, "]")
		k := 0
		for _, s := range strings.Split(list, ",") {
			if n, err := strconv.Atoi(strings.Trim(s, `"`)); err == nil {
				pins = append(pins, n)
				k++
			}
		}
		est += pinsCost(k)
		most = max(most, k)
		rest = tail
	}
}

// Pins never add a call: projects go eight to a call as without pins, and
// each call carries the pins that fit the complexity its projects leave
// (within issueCallBudget, under GitLab's 200), the rest in later looks, in
// turn, until every pin was asked: the room goes first to the project least
// recently given pins (a cursor moved per call left a full call's leads to
// one parity on a host of two calls), and each project starts at the pin
// after the last it asked. A project
// with 100 pins alone asks them all in its one call; GitLab lists at most
// 100 issues a connection, so a project's 200 take two looks.
func TestPinsTakeNoExtraCallAndTakeTurns(t *testing.T) {
	every := func(t *testing.T, rs []model.ForgeRepo, pinned map[model.ForgeRepo][]int, looks, calls int) {
		t.Helper()
		p, f, _ := newAdapter(t, Options{})
		f.graphql = everyProjectAt(selfHosted)
		look := func() []string {
			t.Helper()
			before := callsSoFar(f)
			if _, err := p.OpenIssues(context.Background(), rs, pinsAt("", pinned)); err != nil {
				t.Fatal(err)
			}
			qs := issueQueries(f, before)
			if len(qs) != calls {
				t.Fatalf("%d calls for %d projects, want %d", len(qs), len(rs), calls)
			}
			return qs
		}
		look() // verifies the route, with no pin
		want := map[int]bool{}
		for _, ns := range pinned {
			for _, n := range ns {
				want[n] = true
			}
		}
		seen := map[int]bool{}
		for range looks {
			for _, q := range look() {
				got, est, most := pinsIn(q)
				if est > issueCallBudget || issueCallBudget > 200-8 || most > 100 {
					t.Fatalf("a call estimated at %d, budget %d, %d pins in one connection", est, issueCallBudget, most)
				}
				for _, n := range got {
					seen[n] = true
				}
			}
		}
		for n := range want {
			if !seen[n] {
				t.Fatalf("pin %d never asked in %d looks (%d of %d asked)", n, looks, len(seen), len(want))
			}
		}
	}
	t.Run("eight, 3 pins each", func(t *testing.T) {
		rs := pinRepos(selfHosted, 8)
		pinned := map[model.ForgeRepo][]int{}
		for i, r := range rs {
			pinned[r] = nums(100*(i+1), 3)
		}
		every(t, rs, pinned, 8, 1)
	})
	t.Run("eight, 100 pins in one", func(t *testing.T) {
		rs := pinRepos(selfHosted, 8)
		every(t, rs, map[model.ForgeRepo][]int{rs[5]: nums(1, 100)}, 4, 1)
	})
	t.Run("nine, four of the first eight with 7 pins", func(t *testing.T) {
		// Two calls a look. A lead project with 7 pins (19 points) leaves 14
		// of the 33, less than another project's one pin takes (15): only a
		// lead that moves through every slot of the full call reaches the
		// projects with one pin between them.
		rs := pinRepos(selfHosted, 9)
		pinned := map[model.ForgeRepo][]int{}
		for i, r := range rs {
			k := 1
			if i < 8 && i%2 == 0 {
				k = 7
			}
			pinned[r] = nums(100*(i+1), k)
		}
		every(t, rs, pinned, 8, 2)
	})
	t.Run("one project, 100 pins", func(t *testing.T) {
		rs := pinRepos(selfHosted, 1)
		every(t, rs, map[model.ForgeRepo][]int{rs[0]: nums(1, 100)}, 1, 1)
	})
	t.Run("one project, 200 pins", func(t *testing.T) {
		rs := pinRepos(selfHosted, 1)
		every(t, rs, map[model.ForgeRepo][]int{rs[0]: nums(1, model.MaxPinsAsked)}, 2, 1)
	})
}

// What gitlab.com scored buildIssuesQuery (queryComplexity, anonymous, 27
// Nov 2026; one project with k pins, eight without, and the fullest calls
// fitPins gives at issueCallBudget): the estimate is never below it, and
// the budget stays at least 8 points under the anonymous limit of 200.
func TestIssueCallCostIsNeverBelowTheMeasuredScore(t *testing.T) {
	measured := map[int]int{0: 24, 1: 37, 2: 38, 3: 38, 5: 40, 10: 43, 17: 48, 30: 56, 50: 69, 64: 78, 99: 101, 100: 102}
	for k, score := range measured {
		if est := issueCallCost([]issueAsk{{pins: make([]int, k)}}); est < score {
			t.Fatalf("%d pins: estimate %d, measured %d", k, est, score)
		}
	}
	if est := issueCallCost(make([]issueAsk, 8)); est < 157 || issueCallBudget > 200-8 {
		t.Fatalf("eight projects: estimate %d, budget %d", est, issueCallBudget)
	}
	for _, c := range []struct {
		projects int
		pins     []int // each project's pins asked
		fitted   []int // what fitPins gives them
		score    int
	}{
		{8, []int{100}, []int{29}, 188},
		{8, []int{5, 5, 5, 5, 5, 5, 5, 5}, []int{5, 3}, 187},
		{7, []int{100}, []int{57}, 188},
		{2, []int{100, 100}, []int{100, 78}, 184},
	} {
		asks := make([]issueAsk, c.projects)
		for i := range asks {
			asks[i].repo = glRepo(selfHosted, fmt.Sprintf("example-org/r%d", i))
		}
		for i, k := range c.pins {
			asks[i].pins = nums(1, k)
		}
		p, _, _ := newAdapter(t, Options{})
		p.fitPins(selfHosted, asks)
		var got []int
		for _, a := range asks {
			if len(a.pins) > 0 {
				got = append(got, len(a.pins))
			}
		}
		if est := issueCallCost(asks); !slices.Equal(got, c.fitted) || est < c.score || est > issueCallBudget {
			t.Fatalf("%d projects: fitted %v, estimate %d, measured %d", c.projects, got, est, c.score)
		}
	}
}

// When GitLab refuses a call that carried pins as too complex (it scores
// the query higher than the estimate), that host's calls carry at most half
// the pins' part from then on, for the run, and none once half is less
// than one pin costs. The refused call's list is lost for that look (the
// board keeps what it had); no call is added to win it back, and the next
// look asks the same projects with fewer pins. A refusal of a call with no
// pins, or on another host, lowers nothing.
func TestAComplexityErrorHalvesTheHostsPinRoom(t *testing.T) {
	const other = "code.example.org"
	refused := func(t *testing.T) ([]byte, error) {
		return nil, &runner.ExitError{Code: 1, Stdout: fixture(t, "complexity-error.json"),
			Stderr: []byte("glab: Query has complexity of 251, which exceeds max complexity of 250\n")}
	}
	repo, far := glRepo(selfHosted, project), glRepo(other, project)
	pinned := map[model.ForgeRepo][]int{repo: nums(1, model.MaxPinsAsked), far: nums(1, model.MaxPinsAsked)}
	p, f := verifiedAdapter(t, repo, nil)
	p.mu.Lock()
	p.hosts[other] = hostAnswer{at: p.now(), known: true}
	p.mu.Unlock()
	f.mu.Lock()
	f.auth[other] = nil
	f.mu.Unlock()
	refuseAll := false
	f.graphql = func(args []string) ([]byte, error) {
		if refuseAll || strings.Contains(argValue(args, "query"), "pins:") {
			return refused(t)
		}
		host := ""
		if i := slices.Index(args, "--hostname"); i >= 0 && i+1 < len(args) {
			host = args[i+1]
		}
		return everyProjectAt(host)(args)
	}
	look := func(r model.ForgeRepo) (asked int, err error) {
		t.Helper()
		before := callsSoFar(f)
		_, err = p.OpenIssues(context.Background(), []model.ForgeRepo{r}, pinsAt("", pinned))
		qs := issueQueries(f, before)
		if len(qs) != 1 {
			t.Fatalf("%d calls for one project", len(qs))
		}
		got, _, _ := pinsIn(qs[0])
		return len(got), err
	}
	// 200 pins, 100 a call (GitLab's page), score 81 by the estimate: then 40
	// (39 pins), 20 (9 pins), and 10, less than one pin's 15: none.
	for _, want := range []int{100, 39, 9, 0, 0} {
		got, err := look(repo)
		if got != want || (err != nil) != (want > 0) {
			t.Fatalf("asked %d pins (err %v), want %d", got, err, want)
		}
	}
	// A late refusal, of a call fitted before the room was lowered (100
	// pins), never raises it again.
	p.lowerPinRoom(selfHosted, pinsCost(100))
	if got, err := look(repo); got != 0 || err != nil {
		t.Fatalf("after a late refusal: %d pins, err %v", got, err)
	}

	// The other host: a refused call with no pins (its first, which would
	// have verified the route) lowers nothing; its pins go in full once an
	// answer verified the route.
	refuseAll = true
	if got, err := look(far); got != 0 || err == nil {
		t.Fatalf("a refused first call: %d pins, err %v", got, err)
	}
	refuseAll = false
	if got, err := look(far); got != 0 || err != nil {
		t.Fatalf("the verifying call: %d pins, err %v", got, err)
	}
	if got, err := look(far); got != 100 || err == nil {
		t.Fatalf("another host's pins: %d, err %v", got, err)
	}
}

// Past the board's 100 repositories a look, the projects of a host's calls
// change from look to look: two groups of eight in turn here. The room
// still reaches every pin: it goes first to the project least recently
// given pins, whatever call it is in, not to a slot of the call (each group
// would then see only every other slot, and in each, a lead with 7 pins
// leaves no room for a project with one).
func TestPinsTakeTurnsWhenTheCallsChange(t *testing.T) {
	rs := pinRepos(selfHosted, 16)
	groups := [][]model.ForgeRepo{rs[:8], rs[8:]}
	pinned := map[model.ForgeRepo][]int{}
	want := map[int]bool{}
	for i, r := range rs {
		k := 1
		if i%2 == 0 {
			k = 7
		}
		pinned[r] = nums(100*(i+1), k)
		for _, n := range pinned[r] {
			want[n] = true
		}
	}
	p, f, _ := newAdapter(t, Options{})
	f.graphql = everyProjectAt(selfHosted)
	seen := map[int]bool{}
	for i := range 2 + 2*8 { // two looks verify the route, then eight looks a group
		before := callsSoFar(f)
		if _, err := p.OpenIssues(context.Background(), groups[i%2], pinsAt("", pinned)); err != nil {
			t.Fatal(err)
		}
		qs := issueQueries(f, before)
		if len(qs) != 1 {
			t.Fatalf("%d calls for eight projects", len(qs))
		}
		got, est, _ := pinsIn(qs[0])
		if est > issueCallBudget {
			t.Fatalf("a call estimated at %d", est)
		}
		for _, n := range got {
			seen[n] = true
		}
	}
	for n := range want {
		if !seen[n] {
			t.Fatalf("pin %d never asked (%d of %d asked)", n, len(seen), len(want))
		}
	}
}
