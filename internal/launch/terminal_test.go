//go:build darwin || linux

package launch

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const ptyHelper = "SITBOARD_LAUNCH_PTY_HELPER"

// flushedMark is what the helper prints once its question has discarded
// the queued input.
const flushedMark = "<FLUSHED>"

// TestLauncherOnATerminalHelper is the launcher as `sitboard start` runs it,
// on the pseudo-terminal TestLauncherOnATerminal gives it as its controlling
// terminal. Run and Exec only print what they were given and how much input
// was waiting then: no shell and no tool runs.
func TestLauncherOnATerminalHelper(t *testing.T) {
	if os.Getenv(ptyHelper) != "1" {
		t.Skip("the launcher's side of TestLauncherOnATerminal")
	}
	// The terminal's own question, which says when it has discarded the
	// queue: the owner's answer is typed only after that.
	term := terminalOf(os.Stdin)
	flush := term.flush
	term.flush = func() error { err := flush(); fmt.Print(flushedMark); return err }
	ask := askOn(term, os.Stdout)
	waiting := func() int { n, _ := pendingInput(int(os.Stdin.Fd())); return n }
	s := Store{Dir: os.Getenv("SITBOARD_LAUNCH_STORE"), Home: os.Getenv("SITBOARD_LAUNCH_HOME"), Now: time.Now}
	os.Exit(Main(s, os.Getenv("SITBOARD_LAUNCH_ID"), Env{
		Out:      os.Stdout,
		Getenv:   os.Getenv,
		Terminal: true,
		Ask:      ask,
		Flush:    FlushTerminal(os.Stdin),
		Chdir:    os.Chdir,
		Run: func(string, []string) error {
			fmt.Printf("<RUN waiting=%d>\n", waiting())
			return nil
		},
		Exec: func(string, []string) error {
			fmt.Printf("<EXEC waiting=%d>\n", waiting())
			return nil
		},
	}))
}

// onTerminal runs the launcher on a pseudo-terminal of the test's own. before
// (if any) acts on the terminal before the launcher starts; input is what
// the owner types once the question is shown ("": nothing, for a launcher
// that cannot ask). It returns all the terminal
// showed.
func onTerminal(t *testing.T, before func(t *testing.T, master, term *os.File), input string) string {
	t.Helper()
	master, term := openPTY(t)
	s, id, _ := launchCase(t, withFolder(exTicket, t.TempDir()))
	if before != nil {
		before(t, master, term)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestLauncherOnATerminalHelper$")
	cmd.Env = append(os.Environ(), ptyHelper+"=1", "SITBOARD_LAUNCH_STORE="+s.Dir, "SITBOARD_LAUNCH_HOME="+s.Home, "SITBOARD_LAUNCH_ID="+id, "SHELL=/bin/sh")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = term, term, term
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The test keeps its end of the terminal open until the launcher has
	// exited and all it wrote has been read: on macOS the last close of a
	// terminal discards output the master has not read yet.
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		for range 10000 {
			if n, err := unix.IoctlGetInt(int(term.Fd()), unix.TIOCOUTQ); err != nil || n == 0 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		_ = term.Close()
		close(exited)
	}()
	chunks := make(chan []byte)
	go func() {
		defer close(chunks)
		for {
			b := make([]byte, 1024)
			n, err := master.Read(b)
			if n > 0 {
				chunks <- b[:n]
			}
			if err != nil {
				return
			}
		}
	}()
	var out bytes.Buffer
	asked := false
	for c := range chunks {
		out.Write(c)
		if !asked && (strings.Contains(out.String(), "Enter runs it, Ctrl-C cancels. "+flushedMark) || strings.Contains(out.String(), "run it yourself")) {
			asked = true
			// A launcher that cannot ask reads nothing and may be gone by
			// now: it is given no input.
			if input == "" {
				continue
			}
			if _, err := master.Write([]byte(input)); err != nil {
				t.Fatal(err)
			}
		}
	}
	<-exited
	if !asked {
		t.Fatalf("the launcher asked nothing:\n%s", out.String())
	}
	return out.String()
}

// waitQueued waits until the terminal holds input to read.
func waitQueued(t *testing.T, term *os.File) {
	t.Helper()
	for range 10000 {
		if n, _ := pendingInput(int(term.Fd())); n > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("the input never reached the terminal")
}

// setTerm changes the terminal's settings before the launcher starts.
func setTerm(change func(*unix.Termios)) func(t *testing.T, master, term *os.File) {
	return func(t *testing.T, _, term *os.File) {
		tio, err := unix.IoctlGetTermios(int(term.Fd()), ioctlReadTermios)
		if err != nil {
			t.Fatal(err)
		}
		change(tio)
		if err := unix.IoctlSetTermios(int(term.Fd()), ioctlWriteTermios, tio); err != nil {
			t.Fatal(err)
		}
	}
}

// L2: only a plain Enter typed after the question runs the command; any
// doubt cancels; queued input never reaches the command or the shell.
func TestLauncherOnATerminal(t *testing.T) {
	cases := map[string]struct {
		before func(t *testing.T, master, term *os.File)
		input  string
		runs   bool
	}{
		"a plain Enter (CR, as a terminal sends it)": {nil, "\r", true},
		"a plain Enter (LF)":                         {nil, "\n", true},
		"a word":                                     {nil, "y\r", false},
		"an Enter typed before the question": {func(t *testing.T, m, term *os.File) {
			if _, err := m.Write([]byte("\n")); err != nil {
				t.Fatal(err)
			}
			waitQueued(t, term)
		}, "y\n", false},
		"a paste of several lines":           {nil, "\necho pasted\n", false},
		"a bracketed paste of one newline":   {nil, "\x1b[200~\n\x1b[201~", false},
		"EOF (Ctrl-D)":                       {nil, "\x04", false},
		"Ctrl-C":                             {nil, "\x03", false},
		"a terminal not reading whole lines": {setTerm(func(tio *unix.Termios) { tio.Lflag &^= unix.ICANON }), "", false},
		"a terminal not taking CR as Enter":  {setTerm(func(tio *unix.Termios) { tio.Iflag &^= unix.ICRNL }), "", false},
		"a terminal ignoring CR":             {setTerm(func(tio *unix.Termios) { tio.Iflag |= unix.IGNCR }), "", false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out := onTerminal(t, c.before, c.input)
			if got := strings.Contains(out, "<RUN"); got != c.runs {
				t.Fatalf("ran = %v; want %v\n%s", got, c.runs, out)
			}
			if c.runs && !strings.Contains(out, "<RUN waiting=0>") {
				t.Fatalf("input was waiting when the command got the terminal:\n%s", out)
			}
			if !c.runs && !strings.Contains(out, exLine) {
				t.Fatalf("the command is not left shown to run by hand:\n%s", out)
			}
			// N1: bracketed paste is on while the question waits, and off
			// again on every way out; nothing turns it on without a question.
			if q := strings.Index(out, pasteOn+"Enter runs it, Ctrl-C cancels. "); strings.Contains(out, "Enter runs it") {
				if q < 0 || !strings.Contains(out[q:], pasteOff) {
					t.Fatalf("bracketed paste not on for the question and off after it:\n%q", out)
				}
			} else if strings.Contains(out, pasteOn) {
				t.Fatalf("bracketed paste turned on with no question:\n%q", out)
			}
			if !strings.Contains(out, "<EXEC waiting=0>") {
				t.Fatalf("the shell did not get a terminal with nothing waiting:\n%s", out)
			}
		})
	}
}
