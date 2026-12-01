package gitsrc

import (
	"context"
	"errors"
	"time"

	"github.com/IZZY-Agency/sitboard/internal/adapters/internal/runner"
)

// changeTimeout bounds one git command that changes a repository: removing a
// large worktree takes a while.
const changeTimeout = 10 * time.Minute

// Writer is the resolver's reads (Inventory, TreeStatus, IsAncestor, the
// same environment and checks) plus Run, for `sitboard leftovers remove`,
// which the user runs in a terminal. The server never makes one.
type Writer struct{ *resolver }

// NewWriter returns the git writer.
func NewWriter(opts Options) *Writer { return &Writer{New(opts).(*resolver)} }

// Run runs one git command in dir, in a process group of its own
// (runner.Detach): the terminal's Ctrl-C reaches sitboard, which lets the
// command finish. code is git's exit status; err is set only when git did
// not run or did not finish, or is source.ErrUndrained when git exited 0
// but what it printed could not all be read (out holds what was).
func (w *Writer) Run(ctx context.Context, dir string, args ...string) (out, stderr []byte, code int, err error) {
	if !validDir(dir) {
		return nil, nil, 0, errBadFolder
	}
	run := w.run
	if run == nil {
		run = runner.ExecDetached(changeTimeout, parentGitVar, gitVars...)
	}
	full := append([]string{"-c", "core.fsmonitor=false", "-C", dir}, args...)
	out, err = run(ctx, w.bin, full...)
	var ee *runner.ExitError
	if errors.As(err, &ee) {
		return ee.Stdout, ee.Stderr, ee.Code, nil
	}
	return out, nil, 0, err
}
