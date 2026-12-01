package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/app"
	"github.com/IZZY-Agency/sitboard/internal/contract"
	"github.com/IZZY-Agency/sitboard/internal/launch"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
	"github.com/IZZY-Agency/sitboard/internal/startcmd"
)

// Starting an agent on an issue (#34). The page sends ids and choices only;
// the board resolves the folder, startcmd builds the command from its fixed
// template, and an Opener opens a NEW terminal session running sitboard's
// launcher with a ticket that works once: the launcher shows the command and runs
// it only when the owner presses Enter there. Nothing is typed into any
// session. Nothing is logged: the folder and the command stay out of the
// log.

// The start hold: one start per issue a minute, one start of any issue every
// five seconds. No bulk starts; a page that clicks twice opens one session.
// Copy opens nothing and holds nothing; neither does a start whose terminal
// made nothing. One that may have made a session holds as one that did.
const (
	holdIssue = time.Minute
	holdAny   = 5 * time.Second
)

// starts is the hold, and the lock that lets one start open at a time.
type starts struct {
	busy  sync.Mutex // held while a start opens a session
	mu    sync.Mutex // guards the fields below
	now   func() time.Time
	last  time.Time            // when the latest start opened a session
	issue map[string]time.Time // issue key -> when a start opened a session for it
}

func newStarts(now func() time.Time) *starts {
	if now == nil {
		now = time.Now
	}
	return &starts{now: now, issue: map[string]time.Time{}}
}

// wait returns how long the issue key must still wait, 0 when it may start.
func (s *starts) wait(key string, now time.Time) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := time.Duration(0)
	if !s.last.IsZero() {
		w = max(w, s.last.Add(holdAny).Sub(now))
	}
	if at, ok := s.issue[key]; ok {
		w = max(w, at.Add(holdIssue).Sub(now))
	}
	return w
}

// record notes a start of the issue key at now, and drops holds that ended.
func (s *starts) record(key string, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last = now
	s.issue[key] = now
	for k, at := range s.issue {
		if !now.Before(at.Add(holdIssue)) {
			delete(s.issue, k)
		}
	}
}

// startKey names an issue for the hold. GitHub ignores case; lowering a
// GitLab path too can only hold more, never less.
func startKey(req contract.IssueStartRequest) string {
	return strings.ToLower(string(req.Forge) + "|" + req.Host + "|" + req.Repo + "#" + strconv.Itoa(req.Number))
}

// toolFound says whether tool is on this machine: its data directory is
// there now (not as sitboard saw it when it started), or its executable is
// on the server's PATH. The server may run with a shorter PATH than the
// owner's shell, so a PATH without it alone never refuses a start.
func toolFound(opts Options, tool contract.StartTool) bool {
	if dir := opts.ToolDirs[tool]; dir != "" {
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			return true
		}
	}
	if opts.ToolOnPath != nil {
		return opts.ToolOnPath(tool)
	}
	_, err := exec.LookPath(string(tool))
	return err == nil
}

// isCheckout says whether folder is, on disk now, a folder with a .git in it
// (a folder that is gone, or a file, has none).
func isCheckout(folder string) bool {
	_, err := os.Lstat(filepath.Join(folder, ".git"))
	return err == nil
}

// startOptions answers what a start can use now.
func startOptions(opts Options) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		out := contract.IssueStartOptions{Terminals: []contract.StartTerminal{}, Tools: []contract.StartToolModes{}}
		if o := opts.Openers[contract.StartAgterm]; o != nil && opts.Launcher != nil && o.Ready(r.Context(), "") {
			out.Terminals = append(out.Terminals, contract.StartAgterm)
		}
		if o := opts.Openers[contract.StartTmux]; o != nil && opts.Launcher != nil {
			if sock := opts.Board.StartTmux(); sock != "" && o.Ready(r.Context(), sock) {
				out.Terminals = append(out.Terminals, contract.StartTmux)
			}
		}
		out.Terminals = append(out.Terminals, contract.StartCopy)
		for _, tool := range contract.StartTools {
			if toolFound(opts, tool) {
				out.Tools = append(out.Tools, contract.StartToolModes{Tool: tool, Modes: startcmd.Modes(tool)})
			}
		}
		writeJSON(w, out)
	}
}

// startIssue opens a new terminal session for an issue running the
// launcher, or answers the command to copy.
func startIssue(opts Options, st *starts) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		req, ok := readStart(w, r)
		if !ok {
			return
		}
		if !toolFound(opts, req.Tool) {
			http.Error(w, string(req.Tool)+" is not on this machine", http.StatusConflict)
			return
		}
		line, err := startcmd.Line(startcmd.Request{Tool: req.Tool, Mode: req.Mode, Worktree: req.Worktree, Repo: req.Repo, Number: req.Number})
		if err != nil {
			http.Error(w, "bad repository", http.StatusBadRequest)
			return
		}
		repo := model.ForgeRepo{Forge: model.Forge(req.Forge), Host: req.Host, Path: req.Repo}
		folder, err := opts.Board.StartFolder(repo, req.Key, req.Number, req.ProjectID)
		if err != nil {
			startRefused(w, err)
			return
		}
		if !isCheckout(folder) {
			http.Error(w, "that folder is not a checkout of the repository", http.StatusConflict)
			return
		}
		// copy answers the command to copy; so does a terminal found not
		// there, or that made nothing. Neither holds anything.
		copyInstead := contract.IssueStarted{Terminal: contract.StartCopy, Command: line, Opened: contract.StartOpenedNone}
		if opts.Launcher == nil {
			copyInstead.Note = opts.LauncherOff
		}
		if req.Terminal == contract.StartCopy {
			writeJSON(w, copyInstead)
			return
		}
		if !st.busy.TryLock() {
			w.Header().Set("Retry-After", strconv.Itoa(int(holdAny/time.Second)))
			http.Error(w, "another start is under way", http.StatusTooManyRequests)
			return
		}
		defer st.busy.Unlock()
		key := startKey(req)
		if wait := st.wait(key, st.now()); wait > 0 {
			w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
			http.Error(w, "a start was asked for a moment ago: wait a little", http.StatusTooManyRequests)
			return
		}
		kind := string(req.Terminal)
		opener := opts.Openers[req.Terminal]
		if opener == nil || opts.Launcher == nil {
			writeJSON(w, copyInstead)
			return
		}
		o := source.OpenRequest{Folder: folder, Name: startcmd.Name(req.Number)}
		if req.Terminal == contract.StartTmux {
			if o.Socket = opts.Board.StartTmux(); o.Socket == "" {
				writeJSON(w, copyInstead)
				return
			}
		}
		// Git, now: the folder must still be that repository's checkout
		// (another clone may sit at that path by now).
		if err := opts.Board.StartCheckout(r.Context(), repo, folder); err != nil {
			startRefused(w, err)
			return
		}
		if !opener.Ready(r.Context(), o.Socket) {
			writeJSON(w, copyInstead)
			return
		}
		// The ticket holds the start for the launcher; the session's command
		// line holds only the binary, the subcommand and the ticket's id.
		id, err := opts.Launcher.Tickets.Write(launch.Ticket{Folder: folder, Tool: req.Tool, Mode: req.Mode, Worktree: req.Worktree, Repo: req.Repo, Number: req.Number})
		if err != nil {
			switch {
			case errors.Is(err, launch.ErrUnsafe):
				copyInstead.Note = unsafeTicketsNote
			case errors.Is(err, launch.ErrUnshowable):
				copyInstead.Note = unshowableNote
			default:
				copyInstead.Note = noTicketNote
			}
			writeJSON(w, copyInstead)
			return
		}
		if o.Command, err = launch.Command(opts.Launcher.Bin, id); err != nil {
			opts.Launcher.Tickets.Remove(id)
			writeJSON(w, copyInstead)
			return
		}
		// The board's final yes, the last thing before the creating call: an
		// agent may be seen on the issue by now, or the project may name
		// another folder.
		again, err := opts.Board.StartFolder(repo, req.Key, req.Number, req.ProjectID)
		if err != nil || again != folder {
			opts.Launcher.Tickets.Remove(id)
			if err != nil {
				startRefused(w, err)
			} else {
				http.Error(w, "the project changed: look again", http.StatusConflict)
			}
			return
		}
		answer := contract.IssueStarted{Terminal: req.Terminal, Command: line, Opened: contract.StartOpenedNew}
		switch got, err := opener.Open(context.WithoutCancel(r.Context()), o); got {
		case source.NotOpened:
			opts.Launcher.Tickets.Remove(id)
			copyInstead.Note = notOpened(kind, err)
			writeJSON(w, copyInstead)
			return
		case source.MaybeOpened:
			answer.Opened = contract.StartOpenedMaybe
			answer.Note = kind + " did not answer: a new session may be open, waiting for Enter"
		default:
			if err != nil {
				answer.Note = "the new session is open but could not be shown in front"
			}
		}
		// A ticket no launcher comes for (the session opened elsewhere, or
		// not at all) does not stay on disk.
		opts.Launcher.Tickets.Expire(id)
		st.record(key, st.now())
		writeJSON(w, answer)
	}
}

// readStart reads and checks a start request: every id and choice of its
// shape and from its fixed list, worktree said. Unknown fields are ignored.
func readStart(w http.ResponseWriter, r *http.Request) (contract.IssueStartRequest, bool) {
	var req contract.IssueStartRequest
	if !isJSON(w, r) {
		return req, false
	}
	body, ok := readBody(w, r)
	if !ok {
		return req, false
	}
	// worktree must be said: missing or null would read as false.
	var said struct {
		Worktree *bool `json:"worktree"`
	}
	if json.Unmarshal(body, &req) != nil || json.Unmarshal(body, &said) != nil || said.Worktree == nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return req, false
	}
	bad := ""
	switch {
	case req.Number < 1 || req.Number > math.MaxInt32:
		bad = "bad issue number"
	case req.Forge != contract.ForgeGitHub && req.Forge != contract.ForgeGitLab || req.Host == "" || req.Repo == "":
		bad = "bad repository"
	case !contract.ValidProjectID(req.ProjectID):
		bad = "bad project id"
	case !slices.Contains(contract.StartTools, req.Tool):
		bad = "bad tool"
	case !slices.Contains(startcmd.Modes(req.Tool), req.Mode):
		bad = "bad mode"
	case !slices.Contains(contract.StartTerminals, req.Terminal):
		bad = "bad terminal"
	}
	if bad != "" {
		http.Error(w, bad, http.StatusBadRequest)
		return req, false
	}
	return req, true
}

// startRefused answers what the board refused.
func startRefused(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, app.ErrBadIssue):
		http.Error(w, "bad issue number", http.StatusBadRequest)
	case errors.Is(err, app.ErrUnknownRepo):
		http.Error(w, "unknown repository", http.StatusNotFound)
	case errors.Is(err, app.ErrStaleIssues):
		http.Error(w, "the issue list changed", http.StatusConflict)
	case errors.Is(err, app.ErrUnknownIssue):
		http.Error(w, "the issue is not listed", http.StatusNotFound)
	case errors.Is(err, app.ErrUnknownProject):
		http.Error(w, "unknown project", http.StatusNotFound)
	case errors.Is(err, app.ErrNotCheckout):
		http.Error(w, "that folder is not a checkout of the repository", http.StatusConflict)
	case errors.Is(err, app.ErrAgentSeen):
		http.Error(w, "an agent is seen on this issue", http.StatusConflict)
	default:
		http.Error(w, "could not start", http.StatusInternalServerError)
	}
}

// notOpened says why a terminal made nothing, in words the page shows as
// they are.
func notOpened(kind string, err error) string {
	switch {
	case errors.Is(err, source.ErrNotInstalled):
		return kind + " not found"
	case errors.Is(err, source.ErrNoClient) && kind == string(contract.StartTmux):
		return jumpNoClient
	case errors.Is(err, source.ErrNoClient):
		return "no agterm window is open"
	case errors.Is(err, source.ErrUnknownTerminal):
		return "the tmux server is gone"
	case errors.Is(err, source.ErrUnsafeOpen):
		return "that folder cannot be opened safely"
	}
	return kind + " did not open a session"
}

// The notes of a start that could write no ticket, shown as they are.
const (
	unsafeTicketsNote = "another account could change sitboard's folder for start tickets"
	noTicketNote      = "sitboard could not write its start ticket"
	unshowableNote    = "the folder's name cannot be shown safely"
)
