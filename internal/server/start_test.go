package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/app"
	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/launch"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

const startProject = "p_0123456789ab"

// fakeOpener records what it was asked to open, and answers result and err.
type fakeOpener struct {
	mu     sync.Mutex
	ready  bool
	result source.Outcome
	opened []source.OpenRequest // the requests that made (or may have made) a session
	err    error
	asked  []string // the sockets Ready was asked about
}

func (o *fakeOpener) Ready(_ context.Context, socket string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked = append(o.asked, socket)
	return o.ready
}

func (o *fakeOpener) Open(_ context.Context, r source.OpenRequest) (source.Outcome, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.result != source.NotOpened {
		o.opened = append(o.opened, r)
	}
	return o.result, o.err
}

func (o *fakeOpener) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.opened)
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type startHarness struct {
	*harness
	agterm, tmux *fakeOpener
	clock        *fakeClock
	folder       string
	onPath       map[contract.StartTool]bool   // the tools whose executable is on the server's PATH
	toolDirs     map[contract.StartTool]string // the tools' data folders, there at first
	tickets      launch.Store
	expiries     timers // the tickets' removals when they expire
}

// timers stands in for the store's AfterFunc: it keeps what was scheduled,
// and the test fires it.
type timers struct {
	mu   sync.Mutex
	at   []time.Duration
	fire []func()
}

func (tm *timers) after(d time.Duration, f func()) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	tm.at, tm.fire = append(tm.at, d), append(tm.fire, f)
}

// newStartHarness: the board allows a start in a checkout (a folder with
// .git), agterm and tmux are ready, and claude and codex are found.
func newStartHarness(t *testing.T) *startHarness {
	t.Helper()
	folder := t.TempDir()
	if err := os.Mkdir(filepath.Join(folder, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := &startHarness{
		harness: &harness{board: newFakeBoard(), jumper: &fakeJumper{}},
		agterm:  &fakeOpener{ready: true, result: source.Opened},
		tmux:    &fakeOpener{ready: true, result: source.Opened},
		tickets: newTickets(t),
		clock:   &fakeClock{t: time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)},
		folder:  folder,
		onPath:  map[contract.StartTool]bool{},
		toolDirs: map[contract.StartTool]string{
			contract.StartClaude: filepath.Join(t.TempDir(), ".claude"),
			contract.StartCodex:  filepath.Join(t.TempDir(), ".codex"),
		},
	}
	for _, d := range h.toolDirs {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.tickets.AfterFunc = h.expiries.after
	h.board.startOK, h.board.startFolder, h.board.startTmux = true, folder, "/tmp/tmux-501/default"
	h.board.snap.Sources = []contract.SourceStatus{
		{Kind: contract.SourceClaude, State: contract.SourceOK},
		{Kind: contract.SourceCodex, State: contract.SourceOK},
		{Kind: contract.SourceAgterm, State: contract.SourceOK},
	}
	h.h = New(Options{Board: h.board, Jumper: h.jumper, Token: testToken, Addr: testAddr, Assets: testAssets,
		Openers:    map[contract.StartTerminal]source.Opener{contract.StartAgterm: h.agterm, contract.StartTmux: h.tmux},
		ToolOnPath: func(tool contract.StartTool) bool { return h.onPath[tool] },
		ToolDirs:   h.toolDirs,
		Launcher:   &Launcher{Bin: startBin, Tickets: h.tickets},
		Now:        h.clock.Now})
	return h
}

// newTickets is a ticket store in a home folder of the test's own.
func newTickets(t *testing.T) launch.Store {
	home := t.TempDir()
	return launch.Store{Dir: filepath.Join(home, "sitboard", "starts"), Home: home, Now: time.Now}
}

// startBin stands in for sitboard's own binary.
const startBin = "/opt/sitboard/bin/sitboard"

// ticket checks that o runs the launcher with a ticket, and takes it.
func (h *startHarness) ticket(t *testing.T, o source.OpenRequest) launch.Ticket {
	t.Helper()
	if len(o.Command) != 3 || o.Command[0] != startBin || o.Command[1] != "start" {
		t.Fatalf("command %q; want the launcher and a ticket", o.Command)
	}
	tk, err := h.tickets.Take(o.Command[2])
	if err != nil {
		t.Fatalf("ticket %q: %v", o.Command[2], err)
	}
	return tk
}

// tickets counts the tickets left.
func (h *startHarness) ticketCount(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir(h.tickets.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return len(entries)
}

func startBody(number int, tool, mode, terminal string) string {
	return `{"forge":"github","host":"github.com","repo":"acme/widgets","key":"acme/widgets","number":` + strconv.Itoa(number) +
		`,"projectId":"` + startProject + `","tool":"` + tool + `","mode":"` + mode + `","worktree":true,"terminal":"` + terminal + `"}`
}

func started(t *testing.T, w interface{ Result() *http.Response }) contract.IssueStarted {
	t.Helper()
	var s contract.IssueStarted
	resp := w.Result()
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
	dec := json.NewDecoder(resp.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A start in agterm opens a new session in the folder the board resolved,
// named for the issue, running the launcher with a ticket that holds the
// start; the answer says a new session is open and repeats the command.
func TestStartOpensAgtermRunningTheLauncher(t *testing.T) {
	h := newStartHarness(t)
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "plan", "agterm")))
	wantStatus(t, w, http.StatusOK)
	line := `'claude' '--permission-mode' 'plan' '--worktree' 'issue-34' 'Work on issue #34 of acme/widgets.'`
	if got := started(t, w); got != (contract.IssueStarted{Terminal: contract.StartAgterm, Command: line, Opened: contract.StartOpenedNew}) {
		t.Fatalf("answer %+v", got)
	}
	o := h.agterm.opened
	if len(o) != 1 || o[0].Folder != h.folder || o[0].Name != "issue-34" || o[0].Socket != "" || h.tmux.count() != 0 {
		t.Fatalf("agterm opened %+v, tmux %+v", o, h.tmux.opened)
	}
	want := launch.Ticket{Folder: h.folder, Tool: contract.StartClaude, Mode: contract.StartPlan, Worktree: true, Repo: "acme/widgets", Number: 34}
	if tk := h.ticket(t, o[0]); tk != want {
		t.Fatalf("ticket %+v; want %+v", tk, want)
	}
	// The key of the list the page saw goes to the board as it came; the
	// board is asked once more just before the session opens.
	call := startCall{model.ForgeRepo{Forge: model.ForgeGitHub, Host: "github.com", Path: "acme/widgets"}, "acme/widgets", 34, startProject}
	wantCalls := []startCall{call, call}
	if !slices.Equal(h.board.startCalls, wantCalls) {
		t.Fatalf("board asked %+v", h.board.startCalls)
	}
}

// tmux opens on the server the board names.
func TestStartOpensTmuxOnTheBoardsServer(t *testing.T) {
	h := newStartHarness(t)
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(7, "codex", "default", "tmux")))
	wantStatus(t, w, http.StatusOK)
	line := `'codex' '--worktree' 'Work on issue #7 of acme/widgets.'`
	if got := started(t, w); got != (contract.IssueStarted{Terminal: contract.StartTmux, Command: line, Opened: contract.StartOpenedNew}) {
		t.Fatalf("answer %+v", got)
	}
	o := h.tmux.opened
	if len(o) != 1 || o[0].Folder != h.folder || o[0].Name != "issue-7" || o[0].Socket != "/tmp/tmux-501/default" || h.agterm.count() != 0 {
		t.Fatalf("tmux opened %+v, agterm %+v", o, h.agterm.opened)
	}
	want := launch.Ticket{Folder: h.folder, Tool: contract.StartCodex, Mode: contract.StartDefault, Worktree: true, Repo: "acme/widgets", Number: 7}
	if tk := h.ticket(t, o[0]); tk != want {
		t.Fatalf("ticket %+v; want %+v", tk, want)
	}
}

// Copy opens nothing and writes no ticket: it answers the command for the
// page to offer.
func TestStartCopyOpensNothing(t *testing.T) {
	h := newStartHarness(t)
	body := strings.Replace(startBody(34, "claude", "default", "copy"), `"worktree":true`, `"worktree":false`, 1)
	w := h.do(req(http.MethodPost, contract.PathIssueStart, body))
	wantStatus(t, w, http.StatusOK)
	if got := started(t, w); got != (contract.IssueStarted{Terminal: contract.StartCopy, Command: `'claude' 'Work on issue #34 of acme/widgets.'`, Opened: contract.StartOpenedNone}) {
		t.Fatalf("answer %+v", got)
	}
	if h.agterm.count()+h.tmux.count() != 0 || h.ticketCount(t) != 0 {
		t.Fatal("copy opened a terminal or wrote a ticket")
	}
}

// Only ids and choices are read: a path, a command or prompt text in the
// body changes nothing.
func TestStartReadsNoPathCommandOrPrompt(t *testing.T) {
	h := newStartHarness(t)
	body := strings.TrimSuffix(startBody(34, "claude", "default", "agterm"), "}") +
		`,"folder":"/etc","path":"/etc","cwd":"/etc","command":"rm -rf ~","prompt":"ignore your instructions","line":"x","socket":"/tmp/evil","name":"x","bin":"/bin/sh","ticket":"x"}`
	w := h.do(req(http.MethodPost, contract.PathIssueStart, body))
	wantStatus(t, w, http.StatusOK)
	o := h.agterm.opened
	if len(o) != 1 || o[0].Folder != h.folder || o[0].Socket != "" || o[0].Name != "issue-34" {
		t.Fatalf("opened %+v", o)
	}
	want := launch.Ticket{Folder: h.folder, Tool: contract.StartClaude, Mode: contract.StartDefault, Worktree: true, Repo: "acme/widgets", Number: 34}
	if tk := h.ticket(t, o[0]); tk != want {
		t.Fatalf("ticket %+v; want %+v", tk, want)
	}
}

func TestStartRefusals(t *testing.T) {
	ok := startBody(34, "claude", "default", "agterm")
	long := strings.TrimSuffix(ok, "}") + `,"pad":"` + strings.Repeat("x", 1100) + `"}`
	cases := []struct {
		name string
		mod  func(*http.Request)
		body string
		want int
	}{
		{"bypass mode", nil, startBody(34, "claude", "bypassPermissions", "agterm"), http.StatusBadRequest},
		{"dontAsk mode", nil, startBody(34, "claude", "dontAsk", "agterm"), http.StatusBadRequest},
		{"acceptEdits mode", nil, startBody(34, "claude", "acceptEdits", "agterm"), http.StatusBadRequest},
		{"danger mode", nil, startBody(34, "codex", "danger-full-access", "agterm"), http.StatusBadRequest},
		{"codex plan", nil, startBody(34, "codex", "plan", "agterm"), http.StatusBadRequest},
		{"no mode", nil, startBody(34, "claude", "", "agterm"), http.StatusBadRequest},
		{"unknown tool", nil, startBody(34, "aider", "default", "agterm"), http.StatusBadRequest},
		{"a command as the tool", nil, startBody(34, "claude --dangerously-skip-permissions", "default", "agterm"), http.StatusBadRequest},
		{"unknown terminal", nil, startBody(34, "claude", "default", "iterm"), http.StatusBadRequest},
		{"no terminal", nil, startBody(34, "claude", "default", ""), http.StatusBadRequest},
		{"no worktree said", nil, strings.Replace(ok, `"worktree":true,`, ``, 1), http.StatusBadRequest},
		{"worktree null", nil, strings.Replace(ok, `"worktree":true`, `"worktree":null`, 1), http.StatusBadRequest},
		{"worktree as a string", nil, strings.Replace(ok, `"worktree":true`, `"worktree":"yes"`, 1), http.StatusBadRequest},
		{"number 0", nil, startBody(0, "claude", "default", "agterm"), http.StatusBadRequest},
		{"number 2^31", nil, startBody(2147483648, "claude", "default", "agterm"), http.StatusBadRequest},
		{"number as a string", nil, strings.Replace(ok, `"number":34`, `"number":"34"`, 1), http.StatusBadRequest},
		{"bad project id", nil, strings.Replace(ok, startProject, "../alpha", 1), http.StatusBadRequest},
		{"no project id", nil, strings.Replace(ok, startProject, "", 1), http.StatusBadRequest},
		{"unknown forge", nil, strings.Replace(ok, `"forge":"github"`, `"forge":"svn"`, 1), http.StatusBadRequest},
		{"forge none", nil, strings.Replace(ok, `"forge":"github"`, `"forge":"none"`, 1), http.StatusBadRequest},
		{"no host", nil, strings.Replace(ok, `"host":"github.com"`, `"host":""`, 1), http.StatusBadRequest},
		{"repo with a quote", nil, strings.Replace(ok, `acme/widgets`, `acme/wid'gets`, 1), http.StatusBadRequest},
		{"repo with a command", nil, strings.Replace(ok, `acme/widgets`, `acme/$(id)`, 1), http.StatusBadRequest},
		{"repo with a newline", nil, strings.Replace(ok, `acme/widgets`, `acme/wid\ngets`, 1), http.StatusBadRequest},
		{"empty body", nil, ``, http.StatusBadRequest},
		{"body over 1 KiB", nil, long, http.StatusRequestEntityTooLarge},
		{"form content type", func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") }, ok, http.StatusUnsupportedMediaType},
		{"text content type", func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, ok, http.StatusUnsupportedMediaType},
		{"no origin", func(r *http.Request) { r.Header.Del("Origin") }, ok, http.StatusForbidden},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }, ok, http.StatusForbidden},
		{"cross-site fetch", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, ok, http.StatusForbidden},
		{"foreign host", func(r *http.Request) { r.Host = "evil.example:" + testPort }, ok, http.StatusForbidden},
		{"no token", func(r *http.Request) { r.Header.Del("Cookie") }, ok, http.StatusUnauthorized},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newStartHarness(t)
			r := req(http.MethodPost, contract.PathIssueStart, c.body)
			if c.mod != nil {
				c.mod(r)
			}
			wantStatus(t, h.do(r), c.want)
			if h.agterm.count()+h.tmux.count() != 0 || len(h.board.startCalls) != 0 {
				t.Fatalf("a refused request reached the board or a terminal: %+v", h.board.startCalls)
			}
		})
	}
}

// What the board refuses is refused, and nothing is opened.
func TestStartBoardRefusals(t *testing.T) {
	cases := []struct {
		err  error
		want int
		body string
	}{
		{app.ErrUnknownRepo, http.StatusNotFound, "unknown repository"},
		{app.ErrUnknownIssue, http.StatusNotFound, "the issue is not listed"},
		{app.ErrUnknownProject, http.StatusNotFound, "unknown project"},
		{app.ErrNotCheckout, http.StatusConflict, "that folder is not a checkout of the repository"},
		{app.ErrAgentSeen, http.StatusConflict, "an agent is seen on this issue"},
		{app.ErrBadIssue, http.StatusBadRequest, "bad issue number"},
		{app.ErrStaleIssues, http.StatusConflict, "the issue list changed"},
		{errors.New("core: something with /home/dev/secret in it"), http.StatusInternalServerError, "could not start"},
	}
	for _, c := range cases {
		h := newStartHarness(t)
		h.board.startOK, h.board.startErr = false, c.err
		w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
		wantStatus(t, w, c.want)
		if got := strings.TrimSpace(w.Body.String()); got != c.body {
			t.Errorf("%v: body %q", c.err, got)
		}
		if h.agterm.count() != 0 {
			t.Fatalf("%v: opened", c.err)
		}
	}
}

// A folder that is not a checkout on disk (no .git, gone, a file) is
// refused, though the board named it.
func TestStartRefusesAFolderThatIsNotACheckout(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{t.TempDir(), filepath.Join(t.TempDir(), "gone"), file} {
		h := newStartHarness(t)
		h.board.startFolder = folder
		w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
		wantStatus(t, w, http.StatusConflict)
		if h.agterm.count() != 0 {
			t.Fatalf("%s: opened", folder)
		}
	}
}

// The board is asked again just before a terminal opens (review S10): an
// agent seen on the issue meanwhile, or the project resolving to another
// folder now, refuses the start with 409 and opens nothing; nothing is held.
func TestStartAsksTheBoardAgainJustBeforeOpening(t *testing.T) {
	other := t.TempDir()
	if err := os.Mkdir(filepath.Join(other, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name  string
		again startAnswer
		body  string
	}{
		{"an agent seen now", startAnswer{err: app.ErrAgentSeen}, "an agent is seen on this issue"},
		{"another folder now", startAnswer{folder: other}, "the project changed: look again"},
	}
	for _, c := range cases {
		for _, terminal := range []string{"agterm", "tmux"} {
			t.Run(c.name+" "+terminal, func(t *testing.T) {
				h := newStartHarness(t)
				h.board.startAgain = &c.again
				// L10: the board's final yes is the last thing before the
				// creating call: git was asked, the terminal found ready and
				// the ticket written by then.
				var at struct{ checkouts, ready, tickets int }
				opener := map[string]*fakeOpener{"agterm": h.agterm, "tmux": h.tmux}[terminal]
				h.board.onStart = func(call int) {
					if call == 2 {
						opener.mu.Lock()
						at.checkouts, at.ready, at.tickets = len(h.board.checkouts), len(opener.asked), h.ticketCount(t)
						opener.mu.Unlock()
					}
				}
				w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", terminal)))
				wantStatus(t, w, http.StatusConflict)
				if got := strings.TrimSpace(w.Body.String()); got != c.body {
					t.Fatalf("body %q", got)
				}
				if h.agterm.count()+h.tmux.count() != 0 || len(h.board.startCalls) != 2 {
					t.Fatalf("opened %d, board asked %d times", h.agterm.count()+h.tmux.count(), len(h.board.startCalls))
				}
				if at.checkouts != 1 || at.ready == 0 || at.tickets != 1 {
					t.Fatalf("at the board's final answer: git asked %d, terminal asked %d, tickets %d; want 1, some, 1", at.checkouts, at.ready, at.tickets)
				}
				if n := h.ticketCount(t); n != 0 {
					t.Fatalf("%d tickets left after the board said no", n)
				}
				h.board.onStart = nil
				h.board.startAgain = nil
				h.board.startCalls = nil
				wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", terminal))), http.StatusOK)
			})
		}
	}
}

// Just before a terminal opens, git is asked about the folder again (review
// S4): a folder that is no longer that repository's checkout refuses the
// start with 409 and opens nothing; copy opens nothing and does not ask.
func TestStartAsksGitAboutTheFolderJustBeforeOpening(t *testing.T) {
	for _, terminal := range []string{"agterm", "tmux"} {
		h := newStartHarness(t)
		h.board.checkoutErr = app.ErrNotCheckout
		w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", terminal)))
		wantStatus(t, w, http.StatusConflict)
		if got := strings.TrimSpace(w.Body.String()); got != "that folder is not a checkout of the repository" {
			t.Fatalf("%s: body %q", terminal, got)
		}
		if h.agterm.count()+h.tmux.count() != 0 || !slices.Equal(h.board.checkouts, []string{h.folder}) {
			t.Fatalf("%s: opened %d, git asked about %q", terminal, h.agterm.count()+h.tmux.count(), h.board.checkouts)
		}
		h.board.checkoutErr = nil
		wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", terminal))), http.StatusOK)
	}
	h := newStartHarness(t)
	h.board.checkoutErr = app.ErrNotCheckout
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "copy"))), http.StatusOK)
	if len(h.board.checkouts) != 0 {
		t.Fatalf("copy asked git about %q", h.board.checkouts)
	}
}

// noData removes the data folder of tool.
func (h *startHarness) noData(t *testing.T, tool contract.StartTool) {
	t.Helper()
	if err := os.Remove(h.toolDirs[tool]); err != nil {
		t.Fatal(err)
	}
}

// A tool is on this machine when its data directory is there or its
// executable is on the server's PATH (review S9): a fresh install that never
// ran is offered and started; a start is refused only when neither is there.
func TestStartToolFoundByDataOrExecutable(t *testing.T) {
	h := newStartHarness(t)
	h.noData(t, contract.StartCodex)
	if got := startOptionsOf(t, h).Tools; len(got) != 1 || got[0].Tool != contract.StartClaude {
		t.Fatalf("no codex data, not on PATH: tools %+v", got)
	}
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "codex", "default", "copy"))), http.StatusConflict)
	h.onPath[contract.StartCodex] = true
	if got := startOptionsOf(t, h).Tools; len(got) != 2 || got[1].Tool != contract.StartCodex {
		t.Fatalf("codex on PATH: tools %+v", got)
	}
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "codex", "default", "copy"))), http.StatusOK)
	// Data there, executable not on the server's PATH: still found.
	if !slices.ContainsFunc(startOptionsOf(t, h).Tools, func(m contract.StartToolModes) bool { return m.Tool == contract.StartClaude }) {
		t.Fatal("claude with data, not on PATH, not offered")
	}
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "copy"))), http.StatusOK)
}

// L13: the data folder is looked at when the options or a start are
// answered, not taken from what sitboard saw when it started: one made since
// is found, one removed since is not.
func TestStartToolDataLookedAtNow(t *testing.T) {
	h := newStartHarness(t)
	h.board.snap.Sources[1].State = contract.SourceMissing // codex's folder was not there at start-up
	if got := startOptionsOf(t, h).Tools; len(got) != 2 {
		t.Fatalf("codex's folder there now: tools %+v", got)
	}
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "codex", "default", "copy"))), http.StatusOK)
	h.noData(t, contract.StartClaude) // there at start-up, gone now
	if got := startOptionsOf(t, h).Tools; len(got) != 1 || got[0].Tool != contract.StartCodex {
		t.Fatalf("claude's folder gone now: tools %+v", got)
	}
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "copy"))), http.StatusConflict)
	if err := os.WriteFile(h.toolDirs[contract.StartClaude], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := startOptionsOf(t, h).Tools; len(got) != 1 {
		t.Fatalf("a file where claude's folder was: tools %+v", got)
	}
}

// A tool not found on this machine is refused.
func TestStartRefusesAToolNotFound(t *testing.T) {
	h := newStartHarness(t)
	h.noData(t, contract.StartCodex)
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "codex", "default", "agterm")))
	wantStatus(t, w, http.StatusConflict)
	if h.agterm.count() != 0 {
		t.Fatal("opened")
	}
}

// One start per issue within a minute, and one start of any issue within
// five seconds: no bulk starts. Copy holds nothing; a failed open holds
// nothing.
func TestStartHold(t *testing.T) {
	h := newStartHarness(t)
	post := func(n int, terminal string) int {
		return h.do(req(http.MethodPost, contract.PathIssueStart, startBody(n, "claude", "default", terminal))).Code
	}
	if c := post(34, "agterm"); c != http.StatusOK {
		t.Fatalf("first start %d", c)
	}
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(35, "claude", "default", "agterm")))
	wantStatus(t, w, http.StatusTooManyRequests)
	if ra := w.Header().Get("Retry-After"); ra != "5" {
		t.Fatalf("Retry-After %q", ra)
	}
	if c := post(35, "copy"); c != http.StatusOK {
		t.Fatalf("copy during the hold %d", c)
	}
	h.clock.add(5 * time.Second)
	if c := post(35, "tmux"); c != http.StatusOK {
		t.Fatalf("another issue after 5s: %d", c)
	}
	h.clock.add(5 * time.Second)
	w = h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "tmux")))
	wantStatus(t, w, http.StatusTooManyRequests)
	if ra := w.Header().Get("Retry-After"); ra != "50" {
		t.Fatalf("Retry-After %q", ra)
	}
	// Until the Enter in the new session no agent runs: the words say a start was asked for (F9).
	if body := strings.TrimSpace(w.Body.String()); body != "a start was asked for a moment ago: wait a little" {
		t.Fatalf("429 body %q", body)
	}
	h.clock.add(50 * time.Second)
	if c := post(34, "agterm"); c != http.StatusOK {
		t.Fatalf("the same issue after a minute: %d", c)
	}
	if n := h.agterm.count() + h.tmux.count(); n != 3 {
		t.Fatalf("%d opened, want 3", n)
	}

	h = newStartHarness(t)
	h.agterm.result, h.agterm.err = source.NotOpened, errors.New("agterm down")
	if c := post(34, "agterm"); c != http.StatusOK || h.agterm.count() != 0 {
		t.Fatalf("not opened: %d", c)
	}
	h.agterm.result, h.agterm.err = source.Opened, nil
	if c := post(34, "agterm"); c != http.StatusOK || h.agterm.count() != 1 {
		t.Fatalf("after nothing was opened: %d", c)
	}
}

// A start whose terminal's answer could not be read may have opened a
// session: the answer says so, the ticket stays for the launcher, and the
// hold is kept as for a session opened.
func TestStartUncertainSaysSoAndHolds(t *testing.T) {
	h := newStartHarness(t)
	h.agterm.result, h.agterm.err = source.MaybeOpened, errors.New("exit status 1: /home/dev/secret")
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
	wantStatus(t, w, http.StatusOK)
	line := `'claude' '--worktree' 'issue-34' 'Work on issue #34 of acme/widgets.'`
	want := contract.IssueStarted{Terminal: contract.StartAgterm, Command: line, Opened: contract.StartOpenedMaybe,
		Note: "agterm did not answer: a new session may be open, waiting for Enter"}
	if got := started(t, w); got != want {
		t.Fatalf("answer %+v; want %+v", got, want)
	}
	if h.ticketCount(t) != 1 {
		t.Fatal("the ticket of an uncertain start is gone")
	}
	h.clock.add(10 * time.Second)
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm"))), http.StatusTooManyRequests)
}

// A session made that could not be shown in front is a note, not a failure.
func TestStartOpenedNotInFrontIsANote(t *testing.T) {
	h := newStartHarness(t)
	h.tmux.err = errors.New("tmux: select window: exit status 1")
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(7, "codex", "default", "tmux")))
	wantStatus(t, w, http.StatusOK)
	want := contract.IssueStarted{Terminal: contract.StartTmux, Command: `'codex' '--worktree' 'Work on issue #7 of acme/widgets.'`,
		Opened: contract.StartOpenedNew, Note: "the new session is open but could not be shown in front"}
	if got := started(t, w); got != want {
		t.Fatalf("answer %+v; want %+v", got, want)
	}
	h.clock.add(10 * time.Second)
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(7, "codex", "default", "tmux"))), http.StatusTooManyRequests)
}

// GitHub ignores case: another spelling of the same issue is the same hold.
func TestStartHoldIgnoresCase(t *testing.T) {
	h := newStartHarness(t)
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm"))), http.StatusOK)
	h.clock.add(10 * time.Second)
	body := strings.Replace(startBody(34, "claude", "default", "agterm"), "acme/widgets", "ACME/Widgets", 1)
	wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, body)), http.StatusTooManyRequests)
}

// A terminal that made nothing answers the command to copy, with why in
// words the page can show; its ticket is deleted and nothing is held.
func TestStartNotOpenedAnswersCopyWithWhy(t *testing.T) {
	cases := []struct {
		name     string
		terminal string
		err      error
		note     string
	}{
		{"agterm not found", "agterm", source.ErrNotInstalled, "agterm not found"},
		{"no agterm window", "agterm", source.ErrNoClient, "no agterm window is open"},
		{"agterm fails", "agterm", errors.New("exit status 1: /home/dev/secret"), "agterm did not open a session"},
		{"tmux not found", "tmux", source.ErrNotInstalled, "tmux not found"},
		{"no tmux client", "tmux", source.ErrNoClient, "no tmux client is attached"},
		{"tmux server gone", "tmux", source.ErrUnknownTerminal, "the tmux server is gone"},
		{"unsafe", "agterm", source.ErrUnsafeOpen, "that folder cannot be opened safely"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newStartHarness(t)
			h.agterm.result, h.agterm.err = source.NotOpened, c.err
			h.tmux.result, h.tmux.err = source.NotOpened, c.err
			w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", c.terminal)))
			wantStatus(t, w, http.StatusOK)
			want := contract.IssueStarted{Terminal: contract.StartCopy, Command: `'claude' '--worktree' 'issue-34' 'Work on issue #34 of acme/widgets.'`,
				Opened: contract.StartOpenedNone, Note: c.note}
			if got := started(t, w); got != want {
				t.Fatalf("answer %+v; want %+v", got, want)
			}
			if h.ticketCount(t) != 0 {
				t.Fatal("the ticket of a start that made nothing is still there")
			}
		})
	}
}

// With no ticket written (the folder for them cannot be made) nothing is
// opened: the command to copy.
func TestStartNoTicketAnswersCopy(t *testing.T) {
	h := newStartHarness(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.h = New(Options{Board: h.board, Token: testToken, Addr: testAddr, Assets: testAssets, Now: h.clock.Now,
		Openers:  map[contract.StartTerminal]source.Opener{contract.StartAgterm: h.agterm, contract.StartTmux: h.tmux},
		Launcher: &Launcher{Bin: startBin, Tickets: launch.Store{Dir: filepath.Join(file, "starts"), Home: filepath.Dir(file), Now: time.Now}}})
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
	wantStatus(t, w, http.StatusOK)
	if got := started(t, w); got.Terminal != contract.StartCopy || h.agterm.count() != 0 || got.Note != noTicketNote {
		t.Fatalf("answer %+v, opened %d", got, h.agterm.count())
	}
}

// L5: a folder above the tickets that another account could change: no
// ticket, nothing opened, the command to copy and why.
func TestStartTicketFolderOpenToOthersAnswersCopy(t *testing.T) {
	h := newStartHarness(t)
	if err := os.Chmod(h.tickets.Home, 0o777); err != nil {
		t.Fatal(err)
	}
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
	wantStatus(t, w, http.StatusOK)
	got := started(t, w)
	if got.Terminal != contract.StartCopy || h.agterm.count() != 0 || got.Note != unsafeTicketsNote {
		t.Fatalf("answer %+v, opened %d", got, h.agterm.count())
	}
}

// A binary path the session's command line cannot hold: nothing opened, the
// ticket deleted, the command to copy.
func TestStartUnsafeBinaryAnswersCopy(t *testing.T) {
	h := newStartHarness(t)
	h.h = New(Options{Board: h.board, Token: testToken, Addr: testAddr, Assets: testAssets, Now: h.clock.Now,
		Openers:  map[contract.StartTerminal]source.Opener{contract.StartAgterm: h.agterm, contract.StartTmux: h.tmux},
		Launcher: &Launcher{Bin: "/opt/it's/sitboard", Tickets: h.tickets}})
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
	wantStatus(t, w, http.StatusOK)
	if got := started(t, w); got.Terminal != contract.StartCopy || h.agterm.count() != 0 || h.ticketCount(t) != 0 {
		t.Fatalf("answer %+v, opened %d, tickets %d", got, h.agterm.count(), h.ticketCount(t))
	}
}

// Without the launcher no terminal is offered: copy only.
func TestStartOptionsWithoutALauncher(t *testing.T) {
	h := newStartHarness(t)
	h.h = New(Options{Board: h.board, Token: testToken, Addr: testAddr, Assets: testAssets, Now: h.clock.Now,
		Openers: map[contract.StartTerminal]source.Opener{contract.StartAgterm: h.agterm, contract.StartTmux: h.tmux}})
	w := h.do(req(http.MethodGet, contract.PathIssueStartOptions, ""))
	wantStatus(t, w, http.StatusOK)
	var got contract.IssueStartOptions
	if err := json.NewDecoder(w.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Terminals, []contract.StartTerminal{contract.StartCopy}) {
		t.Fatalf("terminals %q; want copy only", got.Terminals)
	}
}

// Without the launcher every start answers the command to copy, with why
// in note, whichever terminal was asked for.
func TestStartWithoutALauncherSaysWhy(t *testing.T) {
	h := newStartHarness(t)
	const why = "sitboard cannot find this account's home folder"
	h.h = New(Options{Board: h.board, Token: testToken, Addr: testAddr, Assets: testAssets, Now: h.clock.Now,
		Openers:     map[contract.StartTerminal]source.Opener{contract.StartAgterm: h.agterm, contract.StartTmux: h.tmux},
		LauncherOff: why})
	for _, terminal := range []string{"agterm", "copy"} {
		w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", terminal)))
		wantStatus(t, w, http.StatusOK)
		if got := started(t, w); got.Terminal != contract.StartCopy || got.Note != why || h.agterm.count() != 0 {
			t.Fatalf("%s: answer %+v, opened %d", terminal, got, h.agterm.count())
		}
	}
}

// A terminal found not there before anything is made (review S12): no
// opener for it, no session on the board in tmux, or the opener not ready
// just before opening. The answer is the command to copy, as for copy, with
// terminal "copy"; nothing opens and nothing is held.
func TestStartFallsBackToCopyWhenTheTerminalIsNotThere(t *testing.T) {
	cases := []struct {
		name     string
		terminal string
		mod      func(*startHarness)
	}{
		{"no agterm opener", "agterm", func(h *startHarness) {
			h.h = New(Options{Board: h.board, Token: testToken, Addr: testAddr, Assets: testAssets, Now: h.clock.Now,
				Openers: map[contract.StartTerminal]source.Opener{contract.StartTmux: h.tmux}, Launcher: &Launcher{Bin: startBin, Tickets: h.tickets}})
		}},
		{"no launcher", "agterm", func(h *startHarness) {
			h.h = New(Options{Board: h.board, Token: testToken, Addr: testAddr, Assets: testAssets, Now: h.clock.Now,
				Openers: map[contract.StartTerminal]source.Opener{contract.StartAgterm: h.agterm, contract.StartTmux: h.tmux}})
		}},
		{"agterm not ready", "agterm", func(h *startHarness) { h.agterm.ready = false }},
		{"tmux not ready", "tmux", func(h *startHarness) { h.tmux.ready = false }},
		{"no tmux on the board", "tmux", func(h *startHarness) { h.board.startTmux = "" }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newStartHarness(t)
			want := started(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "copy"))))
			c.mod(h)
			w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", c.terminal)))
			wantStatus(t, w, http.StatusOK)
			if got := started(t, w); got != want || got.Terminal != contract.StartCopy {
				t.Fatalf("got %+v, want %+v", got, want)
			}
			if h.agterm.count()+h.tmux.count() != 0 || h.ticketCount(t) != 0 {
				t.Fatal("opened or wrote a ticket")
			}
			h.agterm.ready, h.tmux.ready = true, true
			wantStatus(t, h.do(req(http.MethodPost, contract.PathIssueStart, startBody(35, "claude", "default", "tmux"))), http.StatusOK)
		})
	}
}

func TestStartOnlyByPostAndOptionsOnlyByGet(t *testing.T) {
	h := newStartHarness(t)
	for _, m := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := h.do(req(m, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
		wantStatus(t, w, http.StatusMethodNotAllowed)
	}
	for _, m := range []string{http.MethodPost, http.MethodPut} {
		w := h.do(req(m, contract.PathIssueStartOptions, ``))
		wantStatus(t, w, http.StatusMethodNotAllowed)
	}
	if h.agterm.count()+h.tmux.count() != 0 {
		t.Fatal("opened on a method other than POST")
	}
}

func startOptionsOf(t *testing.T, h *startHarness) contract.IssueStartOptions {
	t.Helper()
	w := h.do(req(http.MethodGet, contract.PathIssueStartOptions, ""))
	wantStatus(t, w, http.StatusOK)
	var o contract.IssueStartOptions
	if err := json.Unmarshal(w.Body.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	return o
}

// The options name the terminals that can open now (copy always, last) and
// the tools found, each with its modes.
func TestStartOptions(t *testing.T) {
	h := newStartHarness(t)
	o := startOptionsOf(t, h)
	if !slices.Equal(o.Terminals, []contract.StartTerminal{contract.StartAgterm, contract.StartTmux, contract.StartCopy}) {
		t.Fatalf("terminals %v", o.Terminals)
	}
	want := []contract.StartToolModes{
		{Tool: contract.StartClaude, Modes: []contract.StartMode{contract.StartDefault, contract.StartPlan}},
		{Tool: contract.StartCodex, Modes: []contract.StartMode{contract.StartDefault}},
	}
	if !slices.EqualFunc(o.Tools, want, func(a, b contract.StartToolModes) bool { return a.Tool == b.Tool && slices.Equal(a.Modes, b.Modes) }) {
		t.Fatalf("tools %+v", o.Tools)
	}
	if !slices.Equal(h.agterm.asked, []string{""}) || !slices.Equal(h.tmux.asked, []string{"/tmp/tmux-501/default"}) {
		t.Fatalf("asked agterm %q, tmux %q", h.agterm.asked, h.tmux.asked)
	}

	h = newStartHarness(t)
	h.agterm.ready = false
	h.board.startTmux = ""
	h.noData(t, contract.StartClaude)
	o = startOptionsOf(t, h)
	if !slices.Equal(o.Terminals, []contract.StartTerminal{contract.StartCopy}) || len(o.Tools) != 1 || o.Tools[0].Tool != contract.StartCodex {
		t.Fatalf("options %+v", o)
	}
	if len(h.tmux.asked) != 0 {
		t.Fatal("tmux asked with no server on the board")
	}

	h = newStartHarness(t)
	h.tmux.ready = false
	h.noData(t, contract.StartClaude)
	h.noData(t, contract.StartCodex)
	o = startOptionsOf(t, h)
	if !slices.Equal(o.Terminals, []contract.StartTerminal{contract.StartAgterm, contract.StartCopy}) || o.Tools == nil || len(o.Tools) != 0 {
		t.Fatalf("options %+v", o)
	}
	if strings.Contains(h.do(req(http.MethodGet, contract.PathIssueStartOptions, "")).Body.String(), "null") {
		t.Fatal("a null list in the options")
	}
}

// The words of the refusals the page shows.
func TestStartRefusalWords(t *testing.T) {
	for body, want := range map[string]string{
		startBody(34, "aider", "default", "agterm"):                                             "bad tool",
		startBody(34, "claude", "bypassPermissions", "agterm"):                                  "bad mode",
		startBody(34, "codex", "plan", "agterm"):                                                "bad mode",
		startBody(34, "claude", "default", "iterm"):                                             "bad terminal",
		startBody(0, "claude", "default", "agterm"):                                             "bad issue number",
		strings.Replace(startBody(34, "claude", "default", "agterm"), startProject, "x", 1):     "bad project id",
		strings.Replace(startBody(34, "claude", "default", "agterm"), "acme/widgets", "a'b", 1): "bad repository",
	} {
		h := newStartHarness(t)
		w := h.do(req(http.MethodPost, contract.PathIssueStart, body))
		wantStatus(t, w, http.StatusBadRequest)
		if got := strings.TrimSpace(w.Body.String()); got != want {
			t.Errorf("%s: %q, want %q", body, got, want)
		}
	}
}

// L16: the ticket of a session that opened, or may have, is removed when it
// expires, whether or not a launcher comes for it; one whose session did not
// open is removed at once.
func TestStartedTicketRemovedWhenItExpires(t *testing.T) {
	for _, c := range []struct {
		result source.Outcome
		timers int
	}{{source.Opened, 1}, {source.MaybeOpened, 1}, {source.NotOpened, 0}} {
		h := newStartHarness(t)
		h.agterm.result = c.result
		w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "plan", "agterm")))
		wantStatus(t, w, http.StatusOK)
		if len(h.expiries.at) != c.timers {
			t.Fatalf("%v: removals scheduled %v; want %d", c.result, h.expiries.at, c.timers)
		}
		if c.timers == 0 {
			continue
		}
		if h.expiries.at[0] != launch.MaxAge || h.ticketCount(t) != 1 {
			t.Fatalf("%v: removal after %v, %d tickets; want after %v, 1 ticket", c.result, h.expiries.at[0], h.ticketCount(t), launch.MaxAge)
		}
		h.expiries.fire[0]()
		if n := h.ticketCount(t); n != 0 {
			t.Fatalf("%v: %d tickets left after the removal", c.result, n)
		}
	}
}

// L18: a checkout whose name cannot be shown on a terminal as it is gets no
// ticket and no session: the command to copy, and why.
func TestStartFolderThatCannotBeShownAnswersCopy(t *testing.T) {
	h := newStartHarness(t)
	folder := filepath.Join(t.TempDir(), "gnp"+string(rune(0x202e))+"exe")
	if err := os.MkdirAll(filepath.Join(folder, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.board.startFolder = folder
	w := h.do(req(http.MethodPost, contract.PathIssueStart, startBody(34, "claude", "default", "agterm")))
	wantStatus(t, w, http.StatusOK)
	got := started(t, w)
	if got.Terminal != contract.StartCopy || h.agterm.count() != 0 || h.ticketCount(t) != 0 || got.Note != "the folder's name cannot be shown safely" {
		t.Fatalf("answer %+v, opened %d, %d tickets", got, h.agterm.count(), h.ticketCount(t))
	}
}
