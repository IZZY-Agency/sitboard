package agterm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// Opening a session for a start (#34), checked against agterm 0.45.0:
//
//	agtermctl window list --json                        the active open window
//	agtermctl session new --name <name> --window <w> --command <command> --json
//	agtermctl window select <w>                         then raised, best effort
//
// One creating call: the session runs <command> (sitboard's launcher, its
// path, subcommand and ticket) as its process instead of the login shell.
// A shell reads --command: agterm runs it as `exec <command>` under bash in
// its Fresh shells and Re-run commands modes, and in Live sessions mode the
// pane's own shell (zsh or fish) runs it (agterm's reference, session new).
// Every word is single-quoted and of letters, digits, space and ._+@,:~/-
// only (OpenRequest.Check): none holds a quote or a backslash, so bash, zsh
// and fish each read it back as that word, unsplit and unexpanded.
// Nothing is typed into the session, and nothing is
// selected by id or closed afterwards: the launcher waits for the owner's
// Enter there, or refuses. No --cwd: the folder names the project, and a
// window attached to another machine would receive it; the launcher goes
// into the folder itself, from its ticket on this machine.

// Open creates a new session running o.Command, which goes into o.Folder
// itself (see source.Opener).
func (a *Adapter) Open(ctx context.Context, o source.OpenRequest) (source.Outcome, error) {
	if err := o.Check(); err != nil {
		return source.NotOpened, err
	}
	if a.found(a.bin) == "" {
		return source.NotOpened, source.ErrNotInstalled
	}
	win, err := a.openWindow(ctx)
	if err != nil {
		return source.NotOpened, err
	}
	out, err := a.run(ctx, a.bin, "session", "new", "--name", o.Name, "--window", win, "--command", commandLine(o.Command), "--json")
	if got := madeBy(out, err); got != source.Opened {
		if err == nil {
			err = errors.New("agterm: session new: no session in the answer")
		}
		return got, fmt.Errorf("agterm: session new: %w", err)
	}
	if _, err := a.run(ctx, a.bin, "window", "select", win); err != nil {
		return source.Opened, fmt.Errorf("agterm: raise window: %w", err)
	}
	return source.Opened, nil
}

// commandLine is --command for words OpenRequest.Check accepted: each word
// single-quoted, which bash, zsh and fish read back as that word.
func commandLine(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = "'" + w + "'"
	}
	return strings.Join(quoted, " ")
}

// madeBy reads how far session new got from its answer: ok true made a
// session; a readable answer that is not ok, or agtermctl not started, made
// none; anything else after it started (killed, a timeout, an exit or answer
// that cannot be read) may have made one.
func madeBy(out []byte, err error) source.Outcome {
	var ee *runner.ExitError
	switch {
	case errors.Is(err, runner.ErrNotStarted):
		return source.NotOpened
	case errors.As(err, &ee):
		out = ee.Stdout
	case err != nil:
		return source.MaybeOpened
	}
	var made struct {
		OK *bool `json:"ok"`
	}
	if json.Unmarshal(out, &made) != nil || made.OK == nil {
		return source.MaybeOpened
	}
	switch {
	case !*made.OK:
		return source.NotOpened
	case err != nil:
		return source.MaybeOpened // ok, yet a failed exit
	}
	return source.Opened
}

// Ready says whether agterm runs with a window open (see source.Opener).
func (a *Adapter) Ready(ctx context.Context, _ string) bool {
	if a.found(a.bin) == "" {
		return false
	}
	_, err := a.openWindow(ctx)
	return err == nil
}

// openWindow returns the window a new session goes to: the active open
// window, else the first open one. ErrNoClient when none is open.
func (a *Adapter) openWindow(ctx context.Context) (string, error) {
	out, err := a.run(ctx, a.bin, "window", "list", "--json")
	if err != nil {
		return "", fmt.Errorf("agterm: window list: %w", err)
	}
	var wl struct {
		OK     bool `json:"ok"`
		Result struct {
			Windows []struct {
				ID     string `json:"id"`
				Open   bool   `json:"open"`
				Active bool   `json:"active"`
			} `json:"windows"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &wl); err != nil || !wl.OK {
		return "", errors.New("agterm: window list not readable")
	}
	first := ""
	for _, w := range wl.Result.Windows {
		if !w.Open || !uuidRe.MatchString(w.ID) {
			continue
		}
		if w.Active {
			return w.ID, nil
		}
		if first == "" {
			first = w.ID
		}
	}
	if first == "" {
		return "", fmt.Errorf("agterm: %w: no window open", source.ErrNoClient)
	}
	return first, nil
}
