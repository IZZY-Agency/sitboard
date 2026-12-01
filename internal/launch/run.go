package launch

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/IZZY-Agency/sitboard/internal/startcmd"
)

// Env is what the launcher uses of the world around it.
type Env struct {
	Out      io.Writer
	Getenv   func(string) string
	Terminal bool // standard input is a terminal
	// Ask shows prompt and reads one line from the terminal: true only for a
	// plain Enter.
	Ask func(prompt string) bool
	// Flush discards the input waiting on the terminal; an error says it
	// could not, and nothing then gets the terminal.
	Flush func() error
	// Chdir changes the launcher's folder: the session is made where the
	// terminal puts it (agterm is given no folder), and the launcher goes
	// into the ticket's folder itself.
	Chdir func(dir string) error
	// Run runs shell with args as a child, on the session's terminal, in the
	// launcher's working directory, and waits for it.
	Run func(shell string, args []string) error
	// Exec replaces the launcher with shell, in the launcher's working
	// directory; it returns only when that fails.
	Exec func(shell string, args []string) error
	// Hold keeps what was written on screen until the owner presses a key
	// (Enter: the terminal reads whole lines).
	Hold func()
}

// shells are the login shells the launcher runs a command through, by the
// base name of $SHELL: each takes -l -i -c.
var shells = map[string]bool{"sh": true, "bash": true, "zsh": true, "fish": true}

// Main is `sitboard start <id>`: it takes the ticket (deleting it), checks
// it again here, goes into its folder, shows the command and runs it through the owner's login
// shell only on a plain Enter. On a terminal, whatever happens, the session
// then becomes the owner's login shell, so it is never left dead. With
// standard input not a terminal it only spends the ticket and exits 1: a
// shell there could read commands from a pipe or a file. It returns 0 when
// the command was run or cancelled, 1 when the start was refused.
func Main(s Store, id string, e Env) int {
	t, err := s.Take(id)
	if !e.Terminal {
		_, _ = fmt.Fprintln(e.Out, "sitboard: start refused: not a terminal")
		return 1
	}
	if err != nil {
		return refuse(e, "this start is not valid here (used, too old, or not made on this machine)")
	}
	if !Showable(t.Folder) {
		return refuse(e, ErrUnshowable.Error())
	}
	line, err := startcmd.Line(startcmd.Request{Tool: t.Tool, Mode: t.Mode, Worktree: t.Worktree, Repo: t.Repo, Number: t.Number})
	if err != nil {
		return refuse(e, "not a start sitboard can build")
	}
	if fi, err := os.Stat(t.Folder); !filepath.IsAbs(t.Folder) || filepath.Clean(t.Folder) != t.Folder || err != nil || !fi.IsDir() {
		return refuse(e, "the folder is not there")
	}
	if err := e.Chdir(t.Folder); err != nil {
		return refuse(e, "cannot go into the folder")
	}
	shell := e.Getenv("SHELL")
	_, _ = fmt.Fprintf(e.Out, "sitboard: start an agent on #%s of %s\n\n  %s\n\nin %s\n\n", strconv.Itoa(t.Number), t.Repo, line, t.Folder)
	if !filepath.IsAbs(shell) || !shells[filepath.Base(shell)] {
		_, _ = fmt.Fprintln(e.Out, "sitboard runs it only through sh, bash, zsh or fish as $SHELL: run it yourself.")
		return loginShell(e, 0)
	}
	if !e.Ask("Enter runs it, Ctrl-C cancels. ") {
		_, _ = fmt.Fprintln(e.Out, "\nsitboard: cancelled.")
		return loginShell(e, 0)
	}
	if e.Flush() != nil {
		_, _ = fmt.Fprintln(e.Out, "\nsitboard: could not clear the terminal's input, so the command does not run: run it yourself.")
		return loginShell(e, 0)
	}
	if err := e.Run(shell, []string{"-l", "-i", "-c", line}); err != nil {
		_, _ = fmt.Fprintln(e.Out, "sitboard:", string(t.Tool), "ended:", err)
	}
	return loginShell(e, 0)
}

// refuse says why and leaves the owner in his login shell where he is.
func refuse(e Env, why string) int {
	_, _ = fmt.Fprintln(e.Out, "sitboard: start refused:", why)
	return loginShell(e, 1)
}

// loginShell replaces the launcher with the owner's login shell: $SHELL
// when it is an absolute path, else /bin/sh; /bin/sh when $SHELL cannot
// start. Each shell gets the terminal only once its queued input is
// cleared. When no shell can start, or the input cannot be cleared, what was
// written stays on screen until a key, so the session does not close with
// it. It returns code, or 1 when no shell started.
func loginShell(e Env, code int) int {
	shell := e.Getenv("SHELL")
	if !filepath.IsAbs(shell) {
		shell = "/bin/sh"
	}
	err := handOff(e, shell)
	if err != nil && !errors.Is(err, errNotCleared) && shell != "/bin/sh" {
		_, _ = fmt.Fprintln(e.Out, "sitboard: could not start your shell", shell+":", err)
		err = handOff(e, "/bin/sh")
	}
	switch {
	case errors.Is(err, errNotCleared):
		_, _ = fmt.Fprintln(e.Out, "sitboard: could not clear the terminal's input, so no shell starts here.")
	case err != nil:
		_, _ = fmt.Fprintln(e.Out, "sitboard: could not start /bin/sh:", err)
	default:
		return code
	}
	_, _ = fmt.Fprint(e.Out, "Press Enter to close. ")
	e.Hold()
	return 1
}

// errNotCleared: the terminal's queued input could not be discarded.
var errNotCleared = errors.New("the terminal's input could not be cleared")

// handOff gives the terminal to shell -l once its queued input is cleared.
func handOff(e Env, shell string) error {
	if e.Flush() != nil {
		return errNotCleared
	}
	return e.Exec(shell, []string{"-l"})
}

// PlainEnter says whether line, as read from a terminal in line mode, is a
// plain Enter: an empty line.
func PlainEnter(line string) bool { return line == "\n" }

// ShellRunner runs a shell as a child on the given streams (stdin nil: none)
// with the launcher's own environment. Ctrl-C and Ctrl-\ reach the child
// from the terminal; the launcher catches them while it waits, so it lives
// on to give the owner his shell back.
func ShellRunner(stdin io.Reader, stdout, stderr io.Writer) func(string, []string) error {
	return func(shell string, args []string) error {
		cmd := exec.Command(shell, args...) // in the launcher's working directory, inherited
		cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGQUIT)
		defer signal.Stop(sig)
		return cmd.Run()
	}
}

// AskTerminal is the launcher's question on the terminal in, which stays in
// its normal line mode. Ctrl-C and Ctrl-\ are caught from the moment it is
// made, so they cancel instead of ending the session. A question shows
// prompt on out, then discards the input already waiting, then reads one
// line. Only an
// empty line counts as Enter, and only when no further line waits behind it
// (a paste). Bracketed paste is on while the question waits, so a paste of a
// lone newline arrives wrapped and is not an empty line; a terminal that
// ignores the mode cannot be told from one that keeps it. Any doubt is a cancel: a terminal not reading whole lines with
// CR as Enter, an unreadable answer, EOF, a signal.
func AskTerminal(in *os.File, out io.Writer) func(string) bool {
	return askOn(terminalOf(in), out)
}

// askOn is the question on t: Ctrl-C and Ctrl-\ are caught from now on.
func askOn(t askTerm, out io.Writer) func(string) bool {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGQUIT)
	return func(prompt string) bool { return ask(t, sig, out, prompt) }
}

// terminalOf is the terminal in, for the question.
func terminalOf(in *os.File) askTerm {
	fd := int(in.Fd())
	return askTerm{
		lineMode: func() bool { return lineMode(fd) },
		flush:    func() error { return flushInput(fd) },
		read: func() (string, error) {
			b := make([]byte, 256)
			n, err := in.Read(b)
			return string(b[:n]), err
		},
		pending: func() (int, error) { return pendingInput(fd) },
	}
}

// askTerm is what the question uses of the terminal.
type askTerm struct {
	lineMode func() bool            // whole lines, CR as Enter
	flush    func() error           // discard the input waiting
	read     func() (string, error) // one line
	pending  func() (int, error)    // bytes of whole lines still waiting
}

// ask is AskTerminal's question on t, cancelled by a signal on sig.
func ask(t askTerm, sig <-chan os.Signal, out io.Writer, prompt string) bool {
	if !t.lineMode() {
		_, _ = fmt.Fprintln(out, "sitboard: this terminal does not read whole lines, so sitboard cannot ask: run it yourself.")
		return false
	}
	// The question first, then the input queued so far is discarded, then
	// a line is read: an Enter pressed before the question was out is never
	// counted. A question not written, or a queue not discarded, cancels.
	defer func() { _, _ = fmt.Fprint(out, pasteOff) }()
	if _, err := fmt.Fprint(out, pasteOn+prompt); err != nil {
		return false
	}
	if t.flush() != nil {
		return false
	}
	return answered(readLine(t), sig)
}

// readLine reads one line from t in the background: true for a plain Enter
// with nothing more waiting after it.
func readLine(t askTerm) <-chan bool {
	got := make(chan bool, 1)
	go func() {
		line, err := t.read()
		more, perr := t.pending()
		got <- err == nil && PlainEnter(line) && perr == nil && more == 0
	}()
	return got
}

// answered waits for the line read (got) or a signal on sig. A signal
// already pending when the line came wins: the line is not Enter then.
func answered(got <-chan bool, sig <-chan os.Signal) bool {
	select {
	case ok := <-got:
		select {
		case <-sig:
			return false
		default:
			return ok
		}
	case <-sig:
		return false
	}
}

// pasteOn and pasteOff turn the terminal's bracketed paste on and off: while
// it is on, a paste arrives wrapped in ESC[200~ … ESC[201~, so even a paste
// of one newline is not an empty line.
const (
	pasteOn  = "\x1b[?2004h"
	pasteOff = "\x1b[?2004l"
)

// lineMode says whether the terminal fd reads whole lines and takes a CR as
// Enter, as a terminal does unless a program changed it.
func lineMode(fd int) bool {
	tio, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	return err == nil && tio.Lflag&unix.ICANON != 0 && tio.Iflag&unix.ICRNL != 0 && tio.Iflag&unix.IGNCR == 0
}

// FlushTerminal discards the input waiting on the terminal in.
func FlushTerminal(in *os.File) func() error {
	fd := int(in.Fd())
	return func() error { return flushInput(fd) }
}

// pendingInput is how many bytes of whole lines wait to be read on the
// terminal fd.
func pendingInput(fd int) (int, error) { return unix.IoctlGetInt(fd, ioctlPending) }

// HoldTerminal waits until a line (or EOF) is read from the terminal in.
func HoldTerminal(in io.Reader) func() {
	return func() { _, _ = in.Read(make([]byte, 256)) }
}

// ExecShell replaces the process with shell, in the launcher's working
// directory and with its own environment.
func ExecShell(shell string, args []string) error {
	return syscall.Exec(shell, append([]string{shell}, args...), os.Environ())
}
