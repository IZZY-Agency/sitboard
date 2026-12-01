package tmux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

// Opening a window for a start (#34), checked against tmux 3.8, on the
// server of the board's latest card in tmux, never starting one (-N):
//
//	tmux -N -S <socket> list-clients -F ...       the client active last
//	tmux -N -S <socket> new-window -d -P -F '#{window_id}' -t <its session>: -c <folder> -n <name> <command words>
//	tmux -N -S <socket> select-window -t <session>:<new window>  then shown, best effort
//
// One creating call: the window runs the command (sitboard's launcher, its
// path, subcommand and ticket) given as separate words, which tmux runs with
// no shell; tmux's default-command applies only to a window made without a
// command. Nothing is typed into the window and nothing is killed: the
// launcher waits for the owner's Enter there, or refuses. Should tmux
// restart between the calls, the select may reach another window of that
// id; it only selects.

// Open makes a new window in o.Folder running o.Command (see
// source.Opener).
func (a *Adapter) Open(ctx context.Context, o source.OpenRequest) (source.Outcome, error) {
	if err := o.Check(); err != nil {
		return source.NotOpened, err
	}
	// tmux reads a start directory as a format: "#{...}" would expand.
	if strings.Contains(o.Folder, "#") {
		return source.NotOpened, source.ErrUnsafeOpen
	}
	sock, err := a.server(o.Socket)
	if err != nil {
		return source.NotOpened, err
	}
	c, err := a.pickClient(ctx, sock, nil)
	if err != nil {
		return source.NotOpened, err
	}
	out, err := a.tmux(ctx, sock, newWindowArgs(c.session, o)...)
	var ee *runner.ExitError
	switch {
	case errors.Is(err, runner.ErrNotStarted):
		return source.NotOpened, fmt.Errorf("tmux: new window: %w", err)
	case errors.As(err, &ee) && ee.Code > 0:
		// tmux answered with an error: it makes no window then.
		return source.NotOpened, fmt.Errorf("tmux: new window: %w", gone(err))
	case err != nil:
		// It started and then was killed, ran out of time or could not be
		// read: its server may have made the window.
		return source.MaybeOpened, fmt.Errorf("tmux: new window: %w", err)
	}
	window := string(bytes.TrimSpace(out))
	if !windowIDRe.MatchString(window) {
		return source.MaybeOpened, errors.New("tmux: new window: no window id in the answer")
	}
	// Shown in front, best effort: either failing is a note, not a failure.
	rerr := a.raise(ctx, c.pid)
	if _, err := a.tmux(ctx, sock, "select-window", "-t", c.session+":"+window); err != nil {
		return source.Opened, fmt.Errorf("tmux: select window: %w", gone(err))
	}
	if rerr != nil {
		return source.Opened, fmt.Errorf("tmux: %w", rerr)
	}
	return source.Opened, nil
}

// newWindowArgs is the one creating call: a window in session, in the
// background, printing its id, running o.Command as separate words.
func newWindowArgs(session string, o source.OpenRequest) []string {
	return append([]string{"new-window", "-d", "-P", "-F", "#{window_id}", "-t", session + ":", "-c", o.Folder, "-n", o.Name}, o.Command...)
}

// Ready says whether the tmux server at socket has a client attached (see
// source.Opener).
func (a *Adapter) Ready(ctx context.Context, socket string) bool {
	sock, err := a.server(socket)
	if err != nil {
		return false
	}
	_, err = a.pickClient(ctx, sock, nil)
	return err == nil
}

// server checks a socket the board gave before any tmux call: tmux found,
// the socket of its shape and safe. It returns the checked path.
func (a *Adapter) server(socket string) (string, error) {
	if a.bin == "" {
		return "", source.ErrNotInstalled
	}
	if !model.ValidTmuxSocket(socket) {
		return "", source.ErrUnknownTerminal
	}
	sock, err := a.socket(socket)
	if err != nil {
		return "", fmt.Errorf("%w: %w", source.ErrUnknownTerminal, err)
	}
	return sock, nil
}
