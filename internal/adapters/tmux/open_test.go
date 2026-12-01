package tmux

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/model"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

var goodOpen = source.OpenRequest{Folder: "/home/dev/projects/alpha", Name: "issue-34", Command: []string{"/opt/sitboard dev/bin/sitboard", "start", "0123456789abcdef0123456789abcdef"}, Socket: sock}

// Two clients: the one on session $1 was active last.
const twoClients = "100 5150 /dev/ttys200 $0\n200 5151 /dev/ttys201 $1\n"

func openFake() *fakeTmux {
	return &fakeTmux{clients: twoClients, newWindow: "@7\n", fail: map[string]error{}}
}

// Open makes one new window in the session of the client active last, in
// the background, running the command as separate words (tmux runs them
// with no shell, and tmux's default-command does not apply), raises the
// agterm session showing the client, and shows the window. Nothing is typed
// or killed.
func TestOpenMakesAWindowRunningTheCommand(t *testing.T) {
	f := openFake()
	raise := &fakeRaise{}
	a := newAdapter(t, Options{AgtermOf: func(pid int) string {
		if pid == 5151 {
			return agterm1
		}
		return ""
	}, Raise: raise}, f)
	if got, err := a.Open(context.Background(), goodOpen); got != source.Opened || err != nil {
		t.Fatalf("Open = %v, %v; want Opened", got, err)
	}
	want := [][]string{
		{"list-clients", "-F", "#{client_activity} #{client_pid} #{client_tty} #{session_id}"},
		{"new-window", "-d", "-P", "-F", "#{window_id}", "-t", "$1:", "-c", goodOpen.Folder, "-n", "issue-34", "/opt/sitboard dev/bin/sitboard", "start", "0123456789abcdef0123456789abcdef"},
		{"select-window", "-t", "$1:@7"}, // session:window, as Jump does (grouped sessions)
	}
	if got := f.commands(); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
		t.Fatalf("commands\n got %q\nwant %q", got, want)
	}
	for _, c := range f.calls {
		if !slices.Equal(c[:4], []string{"/usr/bin/tmux", "-N", "-S", sock}) {
			t.Fatalf("call %q", c)
		}
	}
	if len(raise.got) != 1 || raise.got[0].ID != agterm1 {
		t.Fatalf("raised %+v", raise.got)
	}
}

// A request that fails its check, a folder tmux would read as a format, a
// socket of another shape or an unsafe one, no tmux, no client attached, or
// tmux refusing the new window: nothing is made.
func TestOpenRefusesBeforeMakingAWindow(t *testing.T) {
	cases := map[string]struct {
		mod  func(*source.OpenRequest, *Adapter, *fakeTmux)
		want error
	}{
		"unsafe command":  {func(o *source.OpenRequest, _ *Adapter, _ *fakeTmux) { o.Command = []string{"/opt/sitboard", "a;b"} }, source.ErrUnsafeOpen},
		"format folder":   {func(o *source.OpenRequest, _ *Adapter, _ *fakeTmux) { o.Folder = "/home/dev/#{pane_id}" }, source.ErrUnsafeOpen},
		"hash folder":     {func(o *source.OpenRequest, _ *Adapter, _ *fakeTmux) { o.Folder = "/home/dev/a#b" }, source.ErrUnsafeOpen},
		"no socket":       {func(o *source.OpenRequest, _ *Adapter, _ *fakeTmux) { o.Socket = "" }, source.ErrUnknownTerminal},
		"relative socket": {func(o *source.OpenRequest, _ *Adapter, _ *fakeTmux) { o.Socket = "tmp/default" }, source.ErrUnknownTerminal},
		"unclean socket":  {func(o *source.OpenRequest, _ *Adapter, _ *fakeTmux) { o.Socket = "/tmp/../tmp/default" }, source.ErrUnknownTerminal},
		"unsafe socket": {func(_ *source.OpenRequest, a *Adapter, _ *fakeTmux) {
			a.socket = func(string) (string, error) { return "", errUnsafeSocket }
		}, source.ErrUnknownTerminal},
		"no tmux":     {func(_ *source.OpenRequest, a *Adapter, _ *fakeTmux) { a.bin = "" }, source.ErrNotInstalled},
		"no client":   {func(_ *source.OpenRequest, _ *Adapter, f *fakeTmux) { f.clients = "" }, source.ErrNoClient},
		"no server":   {func(_ *source.OpenRequest, _ *Adapter, f *fakeTmux) { f.fail["list-clients"] = noServer() }, source.ErrUnknownTerminal},
		"bad clients": {func(_ *source.OpenRequest, _ *Adapter, f *fakeTmux) { f.clients = "x y z w\n" }, source.ErrNoClient},
		"new-window refused": {func(_ *source.OpenRequest, _ *Adapter, f *fakeTmux) {
			f.fail["new-window"] = &runner.ExitError{Code: 1, Stderr: []byte("can't find session: $1")}
		}, nil},
		// L11: tmux never started (not found, or no process allowed out).
		"new-window not started": {func(_ *source.OpenRequest, _ *Adapter, f *fakeTmux) {
			f.fail["new-window"] = fmt.Errorf("tmux: %w: %w", runner.ErrNotStarted, exec.ErrNotFound)
		}, runner.ErrNotStarted},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := openFake()
			a := newAdapter(t, Options{}, f)
			o := goodOpen
			c.mod(&o, a, f)
			got, err := a.Open(context.Background(), o)
			if got != source.NotOpened || err == nil || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("got %v, %v; want NotOpened, %v", got, err, c.want)
			}
			for _, cmd := range f.commands() {
				if cmd[0] == "select-window" || cmd[0] == "kill-window" {
					t.Fatalf("showed or killed: %q", f.commands())
				}
			}
		})
	}
}

// An answer that cannot be read (a timeout, too much, not a window id) may
// mean a window was made: MaybeOpened, nothing shown or killed.
func TestOpenUncertainWhenTheAnswerCannotBeRead(t *testing.T) {
	cases := map[string]func(f *fakeTmux){
		"timed out": func(f *fakeTmux) { f.fail["new-window"] = context.DeadlineExceeded },
		// L11: the client killed after it started (its server may have made
		// the window), or its wait failed.
		"client killed": func(f *fakeTmux) { f.fail["new-window"] = &runner.ExitError{Code: -1} },
		"wait failed":   func(f *fakeTmux) { f.fail["new-window"] = exec.ErrWaitDelay },
		"too much":      func(f *fakeTmux) { f.fail["new-window"] = runner.ErrTooLarge },
		"no id":         func(f *fakeTmux) { f.newWindow = "\n" },
		"another id":    func(f *fakeTmux) { f.newWindow = "7\n" },
		"two answers":   func(f *fakeTmux) { f.newWindow = "@7 %9\n" },
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			f := openFake()
			mod(f)
			got, err := newAdapter(t, Options{}, f).Open(context.Background(), goodOpen)
			if got != source.MaybeOpened || err == nil {
				t.Fatalf("Open = %v, %v; want MaybeOpened", got, err)
			}
			for _, cmd := range f.commands() {
				if cmd[0] == "select-window" || cmd[0] == "kill-window" {
					t.Fatalf("showed or killed: %q", f.commands())
				}
			}
		})
	}
}

// A window that cannot be selected stays: a note, not a failure, and
// nothing is killed.
func TestOpenSelectFailingIsANote(t *testing.T) {
	f := openFake()
	f.fail["select-window"] = errors.New("exit status 1")
	got, err := newAdapter(t, Options{}, f).Open(context.Background(), goodOpen)
	if got != source.Opened || err == nil {
		t.Fatalf("Open = %v, %v; want Opened with a note", got, err)
	}
	for _, cmd := range f.commands() {
		if cmd[0] == "kill-window" {
			t.Fatalf("killed: %q", f.commands())
		}
	}
}

// L12: the agterm session showing the client cannot be raised: the window is
// still selected, and the answer is Opened with a note, not a silent success.
func TestOpenRaiseFailingIsANote(t *testing.T) {
	f := openFake()
	raise := jumperFunc(func(model.FocusTarget) error { return errors.New("agterm did not answer") })
	a := newAdapter(t, Options{AgtermOf: func(int) string { return agterm1 }, Raise: raise}, f)
	got, err := a.Open(context.Background(), goodOpen)
	if got != source.Opened || err == nil {
		t.Fatalf("Open = %v, %v; want Opened with a note", got, err)
	}
	if cmds := f.commands(); cmds[len(cmds)-1][0] != "select-window" {
		t.Fatalf("the window was not selected: %q", cmds)
	}
}

// Ready: tmux found, the socket safe, a client attached.
func TestReadyWhenAClientIsAttached(t *testing.T) {
	f := openFake()
	if !newAdapter(t, Options{}, f).Ready(context.Background(), sock) {
		t.Fatal("not ready with a client")
	}
	f.clients = ""
	if newAdapter(t, Options{}, f).Ready(context.Background(), sock) {
		t.Fatal("ready with no client")
	}
	f = openFake()
	if newAdapter(t, Options{}, f).Ready(context.Background(), "") || len(f.calls) != 0 {
		t.Fatalf("ready with no socket, calls %q", f.calls)
	}
	a := newAdapter(t, Options{}, f)
	a.socket = func(string) (string, error) { return "", errUnsafeSocket }
	if a.Ready(context.Background(), sock) || len(f.calls) != 0 {
		t.Fatalf("ready on an unsafe socket, calls %q", f.calls)
	}
	a = newAdapter(t, Options{}, f)
	a.bin = ""
	if a.Ready(context.Background(), sock) || len(f.calls) != 0 {
		t.Fatalf("ready without tmux, calls %q", f.calls)
	}
	for _, c := range f.calls {
		if c[4] != "list-clients" {
			t.Fatalf("Ready ran %q", c)
		}
	}
}

func noServer() error {
	return &runner.ExitError{Stderr: []byte("no server running on " + sock)}
}
