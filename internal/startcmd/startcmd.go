// Package startcmd builds the command a start of an agent on an issue runs:
// the server's answer and the copy fallback show it, and the launcher runs it
// on the owner's Enter. It comes from a fixed template:
//
//	'claude' ['--permission-mode' 'plan'] ['--worktree' 'issue-<n>'] 'Work on issue #<n> of <repo>.'
//	'codex' ['--worktree'] 'Work on issue #<n> of <repo>.'
//
// The tool and the mode come from fixed lists; nothing that skips permission
// prompts or the sandbox is ever built. The first prompt is one fixed
// sentence naming only the issue number and the repository, never the
// issue's title, body or labels, which other people write. The worktree is
// the tool's own (its --worktree flag); sitboard makes none.
//
// Every word is single-quoted and must hold only characters that need no
// escape inside single quotes in fish, zsh, bash and sh (no quote, no
// backslash, no control character). A word that does not is refused, never
// escaped. Quoting every word also keeps an alias in sh, bash or zsh and a
// fish abbreviation from expanding a word, so what runs is what the owner
// reads; a function of the tool's name (in fish an alias too, which is a
// function) is still used. The line has no newline.
package startcmd

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/IZZY-Agency/sitboard/internal/contract"
)

// Request is what a start command is built from: ids and choices only.
type Request struct {
	Tool     contract.StartTool
	Mode     contract.StartMode
	Worktree bool
	Repo     string // the repository's path on its forge, "owner/name" or "group/sub/name"
	Number   int
}

// Errors Line returns.
var (
	ErrTool   = errors.New("startcmd: unknown tool")
	ErrMode   = errors.New("startcmd: a mode the tool does not take")
	ErrUnsafe = errors.New("startcmd: a repository or number the template cannot hold")
)

// modes are the modes each tool takes, StartDefault first.
var modes = map[contract.StartTool][]contract.StartMode{
	contract.StartClaude: {contract.StartDefault, contract.StartPlan},
	contract.StartCodex:  {contract.StartDefault},
}

// Modes returns the modes tool takes, StartDefault first; none for an
// unknown tool.
func Modes(tool contract.StartTool) []contract.StartMode {
	return slices.Clone(modes[tool])
}

// maxRepo caps the repository path: GitHub's longest is 140 characters, and
// a GitLab path of nested groups stays well under it.
const maxRepo = 255

// segmentRe is one part of a repository path: letters, digits, '.', '_' and
// '-', not starting with '-'.
var segmentRe = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]*$`)

// safeRepo says whether repo is a forge path made only of safe segments.
func safeRepo(repo string) bool {
	parts := strings.Split(repo, "/")
	if len(repo) > maxRepo || len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if !segmentRe.MatchString(p) || p == "." || p == ".." {
			return false
		}
	}
	return true
}

// wordRe is the shape of every word before it is quoted: characters that
// need no escape inside single quotes in any shell, and that no shell treats
// specially there.
var wordRe = regexp.MustCompile(`^[A-Za-z0-9 #./:_-]+$`)

// Name is the name of the new session or window, and of the tool's worktree.
func Name(number int) string { return "issue-" + strconv.Itoa(number) }

// Prompt is the first prompt: one fixed sentence with the issue number and
// the repository only.
func Prompt(repo string, number int) string {
	return "Work on issue #" + strconv.Itoa(number) + " of " + repo + "."
}

// Line builds the start command for r, every word single-quoted, or refuses.
func Line(r Request) (string, error) {
	ms, ok := modes[r.Tool]
	if !ok {
		return "", ErrTool
	}
	if !slices.Contains(ms, r.Mode) {
		return "", ErrMode
	}
	if r.Number < 1 || r.Number > math.MaxInt32 || !safeRepo(r.Repo) {
		return "", ErrUnsafe
	}
	words := []string{string(r.Tool)}
	if r.Mode == contract.StartPlan {
		words = append(words, "--permission-mode", "plan")
	}
	if r.Worktree {
		switch r.Tool {
		case contract.StartClaude:
			words = append(words, "--worktree", Name(r.Number))
		case contract.StartCodex:
			words = append(words, "--worktree") // Codex names its managed worktree itself
		}
	}
	words = append(words, Prompt(r.Repo, r.Number))
	return quote(words)
}

// quote single-quotes every word and joins them with spaces, or refuses when
// a word is not of the safe shape. The checks above already keep every word
// safe; this one holds whatever a later change to the template adds.
func quote(words []string) (string, error) {
	quoted := make([]string, len(words))
	for i, w := range words {
		if !wordRe.MatchString(w) {
			return "", ErrUnsafe
		}
		quoted[i] = "'" + w + "'"
	}
	return strings.Join(quoted, " "), nil
}
