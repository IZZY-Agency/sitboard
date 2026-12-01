package agterm

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
	"github.com/IZZY-Agency/sitboard/internal/source"
)

const (
	idNew = "77777777-7777-4777-8777-777777777777"
	winB  = "BBBBBBBB-BBBB-4BBB-8BBB-BBBBBBBBBBBB"
)

var goodOpen = source.OpenRequest{Folder: "/home/dev/projects/alpha", Name: "issue-34", Command: []string{"/opt/sitboard dev/bin/sitboard", "start", "0123456789abcdef0123456789abcdef"}}

const goodCommand = `'/opt/sitboard dev/bin/sitboard' 'start' '0123456789abcdef0123456789abcdef'`

// openCtl answers agtermctl for Open and Ready and records every call.
type openCtl struct {
	mu      sync.Mutex
	calls   [][]string
	windows string           // the window list's result
	newID   string           // the id session new answers
	newOK   string           // its "ok", "true" unless a test says otherwise
	fail    map[string]error // "session new" -> the error calls of that kind return
}

func newOpenCtl() *openCtl {
	return &openCtl{
		windows: `{"ok":true,"result":{"windows":[{"id":"` + winA + `","active":true,"open":true},{"id":"` + winB + `","active":false,"open":false}]}}`,
		newID:   idNew,
		newOK:   "true",
		fail:    map[string]error{},
	}
}

func (f *openCtl) run(_ context.Context, _ string, args ...string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, slices.Clone(args))
	if len(args) < 2 {
		return nil, errors.New("unexpected call")
	}
	if err := f.fail[args[0]+" "+args[1]]; err != nil {
		return nil, err
	}
	switch args[0] + " " + args[1] {
	case "window list":
		return []byte(f.windows), nil
	case "session new":
		return []byte(`{"result":{"id":"` + f.newID + `"},"ok":` + f.newOK + `}`), nil
	case "window select":
		return []byte(`{"ok":true}`), nil
	}
	return nil, errors.New("unexpected call")
}

func newOpenTest(f *openCtl) *Adapter {
	a := New(Options{Bin: "agtermctl"})
	a.run = f.run
	a.found = func(string) string { return "/usr/bin/agtermctl" }
	return a
}

// Open creates one session in the active window, running the command
// (every word single-quoted, for the shell agterm reads it with), and raises
// the window. Nothing is typed, selected by id or closed.
func TestOpenCreatesASessionRunningTheCommand(t *testing.T) {
	f := newOpenCtl()
	got, err := newOpenTest(f).Open(context.Background(), goodOpen)
	if got != source.Opened || err != nil {
		t.Fatalf("Open = %v, %v; want Opened", got, err)
	}
	want := [][]string{
		{"window", "list", "--json"},
		{"session", "new", "--name", "issue-34", "--window", winA, "--command", goodCommand, "--json"},
		{"window", "select", winA},
	}
	if !slices.EqualFunc(f.calls, want, slices.Equal[[]string]) {
		t.Fatalf("calls\n got %q\nwant %q", f.calls, want)
	}
}

// The creating call holds nothing of the start but the binary's path, the
// subcommand and the ticket (in --command), the window id and the name
// issue-N: no folder (the launcher goes there itself), so a window attached
// to another machine receives nothing more.
func TestOpenSendsNoFolderOrStartDetails(t *testing.T) {
	f := newOpenCtl()
	if _, err := newOpenTest(f).Open(context.Background(), goodOpen); err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"session": true, "new": true, "--name": true, "issue-34": true, "--window": true, winA: true, "--command": true, goodCommand: true, "--json": true}
	if f.count("session", "new") != 1 {
		t.Fatalf("calls %q", f.calls)
	}
	for _, c := range f.calls {
		if len(c) < 2 || c[0] != "session" || c[1] != "new" {
			continue
		}
		for _, a := range c {
			if !allowed[a] || strings.Contains(a, goodOpen.Folder) {
				t.Errorf("session new carries %q: %q", a, c)
			}
		}
	}
}

// How far the creating call got: a readable refusal or a start failure made
// nothing; an answer that cannot be read (a timeout, an exit with no answer,
// an unreadable one) may have made a session.
func TestOpenSaysHowFarItGot(t *testing.T) {
	cases := map[string]struct {
		fail   error
		answer string
		want   source.Outcome
	}{
		"refused with an answer": {&runner.ExitError{Code: 1, Stdout: []byte(`{"ok":false,"error":"no such window"}`)}, "", source.NotOpened},
		"not started":            {fmt.Errorf("agtermctl: %w: %w", runner.ErrNotStarted, exec.ErrNotFound), "", source.NotOpened},
		// L11: an error after agtermctl started is no proof it made nothing.
		"wait failed":           {exec.ErrWaitDelay, "", source.MaybeOpened},
		"killed, no answer":     {&runner.ExitError{Code: -1}, "", source.MaybeOpened},
		"answer not ok":         {nil, `{"ok":false}`, source.NotOpened},
		"ok, yet a failed exit": {&runner.ExitError{Code: 1, Stdout: []byte(`{"ok":true}`)}, "", source.MaybeOpened},
		"timed out":             {context.DeadlineExceeded, "", source.MaybeOpened},
		"exited with no answer": {&runner.ExitError{Code: 1}, "", source.MaybeOpened},
		"too much":              {runner.ErrTooLarge, "", source.MaybeOpened},
		"answer without ok":     {nil, `{"result":{}}`, source.MaybeOpened},
		"unreadable answer":     {nil, `session made`, source.MaybeOpened},
		"made, with an id":      {nil, `{"ok":true,"result":{"id":"` + idNew + `"}}`, source.Opened},
		"made, with an odd id":  {nil, `{"ok":true,"result":{"id":"--window"}}`, source.Opened},
	}
	for name, c := range cases {
		f := newOpenCtl()
		f.fail["session new"] = c.fail
		a := newOpenTest(f)
		if c.answer != "" {
			run := f.run
			a.run = func(ctx context.Context, name string, args ...string) ([]byte, error) {
				out, err := run(ctx, name, args...)
				if len(args) > 1 && args[0] == "session" && args[1] == "new" && err == nil {
					return []byte(c.answer), nil
				}
				return out, err
			}
		}
		got, err := a.Open(context.Background(), goodOpen)
		if got != c.want || err == nil && c.want != source.Opened {
			t.Errorf("%s: Open = %v, %v; want %v", name, got, err, c.want)
		}
		if f.count("session", "new") != 1 || f.count("session", "close") != 0 || f.count("session", "type") != 0 {
			t.Errorf("%s: calls %q", name, f.calls)
		}
		if c.want != source.Opened && f.count("window", "select") != 0 {
			t.Errorf("%s: raised a window with no session made: %q", name, f.calls)
		}
	}
}

// A window that cannot be raised leaves the session made: a note, not a
// failure.
func TestOpenRaiseFailingIsANote(t *testing.T) {
	f := newOpenCtl()
	f.fail["window select"] = errors.New("agtermctl failed")
	got, err := newOpenTest(f).Open(context.Background(), goodOpen)
	if got != source.Opened || err == nil {
		t.Fatalf("Open = %v, %v; want Opened with a note", got, err)
	}
}

// With several windows the new session goes to the active one; with none
// active, to the first open one.
func TestOpenUsesTheActiveWindow(t *testing.T) {
	f := newOpenCtl()
	f.windows = `{"ok":true,"result":{"windows":[{"id":"` + winA + `","active":false,"open":true},{"id":"` + winB + `","active":true,"open":true}]}}`
	if _, err := newOpenTest(f).Open(context.Background(), goodOpen); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls[1][4:6], []string{"--window", winB}) {
		t.Fatalf("session new %q", f.calls[1])
	}
	f = newOpenCtl()
	f.windows = `{"ok":true,"result":{"windows":[{"id":"` + winA + `","active":false,"open":false},{"id":"` + winB + `","active":false,"open":true}]}}`
	if _, err := newOpenTest(f).Open(context.Background(), goodOpen); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.calls[1][4:6], []string{"--window", winB}) {
		t.Fatalf("session new %q", f.calls[1])
	}
}

// A request that fails its check, a missing agtermctl, or no open window to
// show a session: nothing is created.
func TestOpenRefusesBeforeCreatingAnything(t *testing.T) {
	bad := goodOpen
	bad.Command = []string{"/opt/sitboard", "start", "it's"}
	f := newOpenCtl()
	if got, err := newOpenTest(f).Open(context.Background(), bad); got != source.NotOpened || !errors.Is(err, source.ErrUnsafeOpen) || len(f.calls) != 0 {
		t.Fatalf("unsafe: %v, calls %q", err, f.calls)
	}
	f = newOpenCtl()
	a := newOpenTest(f)
	a.found = func(string) string { return "" }
	if got, err := a.Open(context.Background(), goodOpen); got != source.NotOpened || !errors.Is(err, source.ErrNotInstalled) || len(f.calls) != 0 {
		t.Fatalf("not installed: %v, calls %q", err, f.calls)
	}
	for name, windows := range map[string]string{
		"no window":      `{"ok":true,"result":{"windows":[]}}`,
		"none open":      `{"ok":true,"result":{"windows":[{"id":"` + winA + `","active":true,"open":false}]}}`,
		"bad id":         `{"ok":true,"result":{"windows":[{"id":"--cwd","active":true,"open":true}]}}`,
		"not ok":         `{"ok":false,"result":{"windows":[{"id":"` + winA + `","active":true,"open":true}]}}`,
		"not json":       `windows`,
		"no result list": `{"ok":true,"result":{}}`,
	} {
		f = newOpenCtl()
		f.windows = windows
		got, err := newOpenTest(f).Open(context.Background(), goodOpen)
		if got != source.NotOpened || err == nil || f.count("session") != 0 {
			t.Errorf("%s: %v, calls %q", name, err, f.calls)
		}
	}
	f = newOpenCtl()
	f.fail["window list"] = errors.New("agtermctl failed")
	if got, err := newOpenTest(f).Open(context.Background(), goodOpen); got != source.NotOpened || err == nil || f.count("session") != 0 {
		t.Fatalf("agterm not answering: %v, calls %q", err, f.calls)
	}
}

func (f *openCtl) count(prefix ...string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if len(c) >= len(prefix) && slices.Equal(c[:len(prefix)], prefix) {
			n++
		}
	}
	return n
}

// Ready: agtermctl found, agterm answering, a window open.
func TestReadyWhenAWindowIsOpen(t *testing.T) {
	f := newOpenCtl()
	if !newOpenTest(f).Ready(context.Background(), "") {
		t.Fatal("not ready with a window open")
	}
	f.windows = `{"ok":true,"result":{"windows":[{"id":"` + winA + `","active":true,"open":false}]}}`
	if newOpenTest(f).Ready(context.Background(), "") {
		t.Fatal("ready with no window open")
	}
	f = newOpenCtl()
	f.fail["window list"] = errors.New("agtermctl failed")
	if newOpenTest(f).Ready(context.Background(), "") {
		t.Fatal("ready while agterm does not answer")
	}
	f = newOpenCtl()
	a := newOpenTest(f)
	a.found = func(string) string { return "" }
	if a.Ready(context.Background(), "") || len(f.calls) != 0 {
		t.Fatalf("ready without agtermctl, calls %q", f.calls)
	}
	if f.count("session") != 0 {
		t.Fatal("Ready made a session")
	}
}

// L20: agterm runs --command as `exec <line>` under bash (Fresh shells and
// Re-run commands), or hands it to the pane's zsh or fish (Live sessions).
// Every word Check accepts, single-quoted, reads back as that same word in
// each of them: no split, no expansion (a quoted ~ stays ~).
func TestCommandLineReadsBackAsTheSameWordsInBashZshAndFish(t *testing.T) {
	words := []string{"/opt/a b/~x/+@,:._-/sitboard", "start", "~", "-n", "a  b", "~/x", "0123456789abcdef0123456789abcdef",
		"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789 ._+@,:~/-"}
	for _, w := range words[1:] {
		o := goodOpen
		o.Command = []string{words[0], w}
		if err := o.Check(); err != nil {
			t.Fatalf("%q is not accepted: %v", w, err)
		}
	}
	line := commandLine(words)
	want := strings.Join(words, "\n") + "\n"
	for _, sh := range [][]string{{"bash", "--noprofile", "--norc", "-c"}, {"zsh", "-f", "-c"}, {"fish", "--no-config", "-c"}} {
		bin, err := exec.LookPath(sh[0])
		if err != nil {
			if sh[0] == "bash" {
				t.Fatal("no bash")
			}
			t.Logf("no %s here: not checked", sh[0])
			continue
		}
		out, err := exec.Command(bin, append(sh[1:], "exec /usr/bin/printf '%s\\n' "+line)...).Output()
		if err != nil || string(out) != want {
			t.Errorf("%s read %q as %q (%v); want %q", sh[0], line, out, err, want)
		}
	}
}
