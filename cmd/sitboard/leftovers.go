package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/IZZY-Agency/sitboard/internal/adapters/gitsrc"
	"github.com/IZZY-Agency/sitboard/internal/adapters/mounts"
	"github.com/IZZY-Agency/sitboard/internal/adapters/procs"
	"github.com/IZZY-Agency/sitboard/internal/leftover"
)

// isLeftovers: the command line is `sitboard leftovers …`, which the user
// runs in a terminal; it never starts the server.
func isLeftovers(args []string) bool { return len(args) > 0 && args[0] == "leftovers" }

// leftoversCode runs `sitboard leftovers remove`, the line the page's
// Leftovers offers to copy for the safe class (leftover.Remove): it needs no
// running server, and everything it removes is named on its command line.
// It prints one line per thing removed (or, with --dry-run, that would be),
// or what refused and why: a refusal exits 1, a bad command line 2. It never
// asks anything.
func leftoversCode(ctx context.Context, args []string, stdout, stderr io.Writer, m leftover.Machine) int {
	if len(args) == 0 || args[0] != "remove" {
		_, _ = fmt.Fprintln(stderr, leftoversUsage)
		return 2
	}
	var rm leftover.Removal
	fs := flag.NewFlagSet("sitboard leftovers remove", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&rm.Repo, "repo", "", "the repository's main checkout (absolute path)")
	fs.StringVar(&rm.Worktree, "worktree", "", "the worktree to remove (absolute path); none for a branch alone")
	fs.StringVar(&rm.Branch, "branch", "", "the branch to delete")
	fs.StringVar(&rm.At, "at", "", "the merged pull or merge request's head: the full commit the branch must still point at")
	fs.BoolVar(&rm.DryRun, "dry-run", false, "check everything, print what would be removed and change nothing")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "sitboard leftovers remove: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	done, err := leftover.Remove(ctx, m, rm)
	for _, l := range done {
		_, _ = fmt.Fprintln(stdout, l)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "refused: "+err.Error())
		return 1
	}
	return 0
}

const leftoversUsage = `usage: sitboard leftovers remove --repo <path> [--worktree <path>] --branch <name> --at <commit> [--dry-run]`

// leftoversMachine is this machine, for the removal.
func leftoversMachine() leftover.Machine {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "" // Remove refuses: it cannot tell whether it runs inside the worktree
	}
	return leftover.Machine{
		Git:    gitsrc.NewWriter(gitsrc.Options{}),
		Procs:  procs.New(),
		Mounts: mounts.Points,
		Cwd:    cwd,
	}
}
