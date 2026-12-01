package leftover

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// TellsCase reports whether the file system under worktree dir tells names
// apart by case: a case-flipped spelling of its gitfile (.git) is not the
// same file. A variable so tests can fake it.
var TellsCase = func(dir string) (bool, error) {
	own, err := os.Lstat(filepath.Join(dir, ".git"))
	if err != nil {
		return false, err
	}
	flip, err := os.Lstat(filepath.Join(dir, ".GIT"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return true, nil
	case err != nil:
		return false, err
	}
	return !os.SameFile(own, flip), nil
}

// caseBlind: a repository that ignores case (core.ignoreCase) has a
// worktree at wt on a file system that tells cases apart, or that cannot be
// told: git may overlook an untracked file whose name differs from a
// tracked one only in case.
func caseBlind(ignoreCase bool, wt string) bool {
	if !ignoreCase {
		return false
	}
	tells, err := TellsCase(wt)
	return err != nil || tells
}
