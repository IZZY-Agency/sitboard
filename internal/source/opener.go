package source

import (
	"context"
	"errors"
	"path/filepath"
	"regexp"
)

// Opener opens a NEW terminal session (an agterm session, a tmux window) in a
// folder, created running a command: sitboard's start launcher, which shows
// the start command and runs it only on the owner's Enter there. It types
// nothing into any session, makes one creating call, and never stops, closes
// or changes a session, its own included. Each terminal (agterm, tmux) is one
// Opener.
type Opener interface {
	// Ready says whether a session can be opened now: agterm runs with a
	// window open; the tmux server at socket has a client attached to show
	// the new window. socket is "" for agterm.
	Ready(ctx context.Context, socket string) bool
	// Open creates the session and says how far it got. NotOpened: nothing
	// was made, and the error says why: ErrNotInstalled when the terminal is
	// not found, ErrNoClient when nothing would show the new session,
	// ErrUnknownTerminal for a tmux socket that is gone or not safe,
	// ErrUnsafeOpen when the request does not pass Check, before any call.
	// Opened: the session was made; an error then is a note (it could not
	// be shown in front). MaybeOpened: the creating call's answer could not
	// be read, so a session may have been made.
	Open(ctx context.Context, o OpenRequest) (Outcome, error)
}

// Outcome is how far an Open got.
type Outcome int

const (
	NotOpened   Outcome = iota // nothing was made
	Opened                     // the session was made
	MaybeOpened                // the creating call's answer could not be read
)

// OpenRequest is what an Opener opens. The server builds it from the board,
// never from what the page sends.
type OpenRequest struct {
	Folder  string   // the absolute folder the session starts in
	Name    string   // the session's or window's name: issue-<number>
	Command []string // what the session runs: the launcher's path, subcommand and ticket
	Socket  string   // tmux only: the server's socket, as the board knows it
}

// ErrUnsafeOpen: the request does not pass OpenRequest.Check.
var ErrUnsafeOpen = errors.New("not a safe request to open a session")

var (
	// wordRe is a word of the command: nothing a terminal's command-line
	// parser, a shell or tmux reads as more than the characters (no quote,
	// backslash, $, ;, #, control or non-ASCII character).
	wordRe = regexp.MustCompile(`^[A-Za-z0-9 ._+@,:~/-]+$`)
	nameRe = regexp.MustCompile(`^issue-[1-9][0-9]{0,9}$`)
)

// Check refuses a request an Opener must not open: a command of fewer than
// two or more than eight words (two or more: tmux runs it without a shell),
// a word not of wordRe's shape, a first word that is not an absolute clean
// path; a folder that is not absolute and clean, or holds a control
// character; a name other than issue-<number>.
func (o OpenRequest) Check() error {
	if len(o.Command) < 2 || len(o.Command) > 8 || !filepath.IsAbs(o.Command[0]) || filepath.Clean(o.Command[0]) != o.Command[0] ||
		!filepath.IsAbs(o.Folder) || filepath.Clean(o.Folder) != o.Folder || !printable(o.Folder) ||
		!nameRe.MatchString(o.Name) {
		return ErrUnsafeOpen
	}
	for _, w := range o.Command {
		if !wordRe.MatchString(w) {
			return ErrUnsafeOpen
		}
	}
	return nil
}

func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return false
		}
	}
	return true
}
