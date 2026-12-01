// Package runner starts the external tools the adapters read from (git, gh,
// agtermctl, ps, glab). Every call takes an argument list, never a shell string, and
// a timeout. Output is returned to the caller and never logged here.
package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/source"
)

// maxOutput caps what one call may return, so a misbehaving tool cannot fill
// memory. Output past the cap is dropped and the call fails.
const maxOutput = 32 << 20

// stderrCap is what one call keeps of standard error.
const stderrCap = 64 << 10

// ErrTooLarge says a tool printed more than maxOutput bytes.
var ErrTooLarge = errors.New("output too large")

// Func runs name with args and returns its standard output. It is the seam
// tests replace.
type Func func(ctx context.Context, name string, args ...string) ([]byte, error)

// ErrUndrained is a tool that exited 0 whose output could not all be read:
// something it started kept its output open past the wait (WaitDelay); for
// a detached tool (ExecDetached), also past the deadline, or it printed more
// than is kept. What was read comes with it.
var ErrUndrained = source.ErrUndrained

// ExitError is a tool that ran and exited non-zero. Stderr is kept, capped, so
// the caller can classify the failure; it is never logged.
type ExitError struct {
	Code   int
	Stdout []byte
	Stderr []byte
}

func (e *ExitError) Error() string { return fmt.Sprintf("exit status %d", e.Code) }

// ErrNotStarted is a process that could not be started (its executable
// missing, not allowed to run): it did nothing. The error wraps why. A
// gate's refusal (WithGate) is returned as it is.
var ErrNotStarted = errors.New("not started")

// ErrWarned is a tool that exited 0 but wrote to stderr, from ExecQuiet.
var ErrWarned = errors.New("warned on stderr")

// Gate admits one process: it calls start (which starts the process and does
// not wait for it) when the call may still go out, and returns start's error;
// otherwise it returns its own refusal and never calls start. A caller that
// must keep a decision and the start of the process together (no change of
// mind between the two) holds its lock across start.
type Gate func(start func() error) error

type gateKey struct{}

// WithGate returns ctx with g as the gate every process started under it
// goes through (Admit).
func WithGate(ctx context.Context, g Gate) context.Context {
	return context.WithValue(ctx, gateKey{}, g)
}

type stdinKey struct{}

// WithStdin returns ctx with body as the standard input of every process
// started under it, so a caller can keep what it sends out of the
// arguments, which other users' process lists can read.
func WithStdin(ctx context.Context, body []byte) context.Context {
	return context.WithValue(ctx, stdinKey{}, body)
}

// Stdin is ctx's standard input (WithStdin), nil for none.
func Stdin(ctx context.Context) []byte {
	b, _ := ctx.Value(stdinKey{}).([]byte)
	return b
}

// ErrNotAdmitted is a gate that neither refused nor called start.
var ErrNotAdmitted = errors.New("process not admitted")

// Admit starts a process through ctx's gate (WithGate): start runs only if
// the gate calls it, and Admit returns the gate's refusal otherwise. Without
// a gate it calls start. A Func that starts no process (a test's) calls
// Admit itself, with a start that records the call.
func Admit(ctx context.Context, start func() error) error {
	g, _ := ctx.Value(gateKey{}).(Gate)
	if g == nil {
		return start()
	}
	called := false
	err := g(func() error {
		called = true
		return start()
	})
	if err == nil && !called {
		return ErrNotAdmitted
	}
	return err
}

// Exec returns a Func that runs real processes with the given timeout per call
// and extra environment entries appended to the inherited environment.
func Exec(timeout time.Duration, env ...string) Func { return execFunc(timeout, false, nil, env) }

// ExecQuiet is Exec for a tool whose answer is incomplete when it warns: a run
// that exits 0 with anything on stderr returns ErrWarned (git status warns
// about a folder it cannot read, and goes on as if it were empty).
func ExecQuiet(timeout time.Duration, env ...string) Func { return execFunc(timeout, true, nil, env) }

// ExecWithout is Exec (ExecQuiet when quiet) that first removes from the
// inherited environment every variable drop says yes to, by name.
func ExecWithout(timeout time.Duration, quiet bool, drop func(name string) bool, env ...string) Func {
	return execFunc(timeout, quiet, drop, env)
}

func execFunc(timeout time.Duration, quiet bool, drop func(string) bool, env []string) Func {
	return run(timeout, quiet, false, func(cmd *exec.Cmd) {
		if len(env) > 0 || drop != nil {
			cmd.Env = append(without(cmd.Environ(), drop), env...)
		}
	})
}

// ExecEnv returns a Func like Exec whose processes get exactly env as their
// environment, nothing inherited: for a tool that hands its environment on
// to another process.
func ExecEnv(timeout time.Duration, env []string) Func {
	env = append([]string{}, env...) // never nil: a nil Env means inherit all
	return run(timeout, false, false, func(cmd *exec.Cmd) { cmd.Env = env })
}

// Clean returns a Func like ExecEnv whose processes also run in dir. It is
// for a tool that must not see the owner's shell environment or the folder
// sitboard was started in.
func Clean(timeout time.Duration, dir string, env []string) Func {
	env = append([]string{}, env...) // never nil: a nil Env would inherit
	return run(timeout, false, false, func(cmd *exec.Cmd) {
		cmd.Env, cmd.Dir = env, dir
	})
}

// ExecDetached is ExecWithout (never quiet) for a tool that changes
// something: see Detach.
func ExecDetached(timeout time.Duration, drop func(name string) bool, env ...string) Func {
	return run(timeout, false, true, func(cmd *exec.Cmd) {
		cmd.Env = append(without(cmd.Environ(), drop), env...)
		Detach(cmd)
	})
}

// StopGrace is how long a detached process, and its group, has to end after
// SIGTERM before it is killed. A variable for the tests only.
var StopGrace = 5 * time.Second

// run runs one process. detached: a tool that changes something (Detach),
// whose leader's own exit 0 is its success, whatever happened to its output
// or the deadline after it exited (ErrUndrained when either did).
func run(timeout time.Duration, quiet, detached bool, setup func(*exec.Cmd)) Func {
	return func(ctx context.Context, name string, args ...string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, name, args...)
		if in := Stdin(ctx); in != nil {
			cmd.Stdin = bytes.NewReader(in)
		}
		cmd.WaitDelay = time.Second
		setup(cmd) // after: Detach sets a WaitDelay of its own
		var out, errb capped
		out.limit, errb.limit = maxOutput, stderrCap
		cmd.Stdout, cmd.Stderr = &out, &errb
		// Only the start goes through ctx's gate, never the wait: a gate
		// holding a lock holds it while the process is started, not run.
		var startErr error
		started := false
		err := Admit(ctx, func() error {
			startErr = cmd.Start()
			started = startErr == nil
			return startErr
		})
		switch {
		case started:
			superviseGroup(ctx, cmd) // before Wait reaps it
			err = cmd.Wait()         // a process that started is always waited for
		case startErr == nil:
			return nil, err // the gate's refusal: no process
		default:
			return nil, fmt.Errorf("%s: %w: %w", name, ErrNotStarted, startErr)
		}
		if detached && started && cmd.ProcessState != nil && cmd.ProcessState.Success() && (err != nil || ctx.Err() != nil || out.over) {
			return out.Bytes(), fmt.Errorf("%s: %w", name, ErrUndrained)
		}
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s: %w", name, ctx.Err())
		}
		if out.over {
			return nil, fmt.Errorf("%s: %w", name, ErrTooLarge)
		}
		if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil && cmd.ProcessState.Success() {
			return out.Bytes(), fmt.Errorf("%s: %w", name, ErrUndrained)
		}
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return nil, &ExitError{Code: ee.ExitCode(), Stdout: out.Bytes(), Stderr: errb.Bytes()}
		}
		if err != nil {
			return nil, err
		}
		if quiet && errb.buf.Len() > 0 {
			return nil, fmt.Errorf("%s: %w", name, ErrWarned)
		}
		return out.Bytes(), nil
	}
}

// capped is a buffer that stops growing at limit and remembers that it did.
// The buffer is a named field, not embedded: an embedded bytes.Buffer would
// give capped a ReadFrom, which io.Copy (how Go feeds a process's output to a
// writer) calls instead of Write, and the cap would not hold.
type capped struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.limit - c.buf.Len(); len(p) > room {
		c.over = true
		if room > 0 {
			c.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

func (c *capped) Bytes() []byte { return c.buf.Bytes() }

// without returns env minus the variables drop names; env itself when drop
// is nil.
func without(env []string, drop func(string) bool) []string {
	if drop == nil {
		return env
	}
	var kept []string
	for _, kv := range env {
		if name, _, _ := strings.Cut(kv, "="); !drop(name) {
			kept = append(kept, kv)
		}
	}
	return kept
}

// Found reports whether name resolves to an executable. "" means not found.
func Found(name string) string {
	p, err := exec.LookPath(name)
	if err != nil {
		return ""
	}
	return p
}
