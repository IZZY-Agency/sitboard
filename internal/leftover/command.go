package leftover

import (
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The page offers lines for the user to copy and run in a terminal; the
// server never runs them and deletes nothing on its own.
//
//   - RemoveCommand, for the safe class only (Remove): this very sitboard
//     binary with `leftovers remove`, which checks everything again and
//     deletes.
//   - GitLines, for every other listed row: plain git, which checks only
//     what git checks.
//
// Each line is written once for fish, zsh, bash and sh alike: every word in
// single quotes, each ' inside written '"'"' (a bare word could still be read
// differently: a zsh global alias with that very name expands anywhere on
// the line), and a folder under the home folder as ~/'rest'. All four read
// that the same way. Fish, unlike the others, reads \\ and \' inside single
// quotes, so a path or name with a backslash gets no line at all, and neither
// does one with a control or invisible character, which the page could not
// show. Folders are written only when they are under the home folder: the page
// never gets an absolute path of the user's (internal/contract). The binary is
// written the same way when it is under the home folder, and as its absolute
// path otherwise (an install folder such as /usr/local/bin, which names
// nobody).

// RemoveCommand is `sitboard leftovers remove` for root's worktree (when
// there is one) and branch, which must still point at at, the merged pull
// request's head. self is this binary's path. "" when it cannot be written
// safely.
func RemoveCommand(self, home, root, worktree, branch, at string) string {
	bin, ok := quoteBin(self, home)
	if !ok {
		return ""
	}
	r, ok := quotePath(home, root)
	if !ok || !refName(branch) || !oidOK(at) {
		return ""
	}
	line := bin + " " + words("leftovers", "remove", "--repo") + " " + r
	if worktree != "" {
		w, ok := quotePath(home, worktree)
		if !ok {
			return ""
		}
		line += " " + quote("--worktree") + " " + w
	}
	return line + " " + words("--branch", branch, "--at", at)
}

// GitLines are the plain git lines that remove the worktree (when there is
// one), then branch, of the repository whose shared git folder is gitDir:
// `git --git-dir <gitDir> worktree remove <worktree>` (no --force: git
// refuses changed and untracked files, not ignored ones) and `git --git-dir
// <gitDir> branch -D <branch>` (-D, since a squash merge leaves the branch
// unmerged to git; it checks nothing). Naming the git folder, not a folder
// to start in, an exported GIT_DIR does not send them to another
// repository, and with that folder gone they fail rather than reach a
// repository around the clone. nil when they cannot be written safely.
func GitLines(home, gitDir, worktree, branch string) []string {
	r, ok := quotePath(home, gitDir)
	if !ok || !refName(branch) {
		return nil
	}
	git := words("git", "--git-dir") + " " + r + " "
	var lines []string
	if worktree != "" {
		w, ok := quotePath(home, worktree)
		if !ok {
			return nil
		}
		lines = append(lines, git+words("worktree", "remove")+" "+w)
	}
	return append(lines, git+words("branch", "-D", branch))
}

// words quotes each word and joins them with spaces.
func words(ws ...string) string {
	q := make([]string, len(ws))
	for i, w := range ws {
		q[i] = quote(w)
	}
	return strings.Join(q, " ")
}

// quoteBin writes this binary's path: ~/'rest' under the home folder, quoted
// as it is elsewhere; false for a path that is not clean and absolute.
func quoteBin(self, home string) (string, bool) {
	if !filepath.IsAbs(self) || !safe(self) || self != filepath.Clean(self) {
		return "", false
	}
	if p, ok := quotePath(home, self); ok {
		return p, true
	}
	return quote(self), true
}

// quote writes s as one word in single quotes, always.
func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// quotePath writes a path under the home folder as ~/'rest'; false for any
// other path or an unsafe one.
func quotePath(home, p string) (string, bool) {
	if home == "" || home == "/" || !safe(p) || p != filepath.Clean(p) {
		return "", false
	}
	rel, ok := strings.CutPrefix(p, home+string(filepath.Separator))
	if !ok || rel == "" {
		return "", false
	}
	return "~/" + quote(rel), true
}

// refName: a branch name git itself accepts (git check-ref-format --branch),
// safe to show, and one that can be read neither as an option nor as a
// pattern: no * ? [ (for-each-ref would match it as a glob), no : (a
// refspec), no leading - (an option), not HEAD.
func refName(s string) bool {
	if !safe(s) || s == "HEAD" || s == "@" || strings.HasPrefix(s, "-") ||
		strings.ContainsAny(s, " ~^:?*[") || strings.Contains(s, "..") || strings.Contains(s, "@{") ||
		strings.Contains(s, "//") || strings.HasPrefix(s, "/") || strings.HasSuffix(s, "/") || strings.HasSuffix(s, ".") {
		return false
	}
	for c := range strings.SplitSeq(s, "/") {
		if strings.HasPrefix(c, ".") || strings.HasSuffix(c, ".lock") {
			return false
		}
	}
	return true
}

// safe: s holds no character the page would not show as it is, by the
// page's own policy (UNSHOWN in web/src/data/leftovers.ts; testdata/
// unshown.json is the table of cases both sides test): no control, format,
// private use, default-ignorable (Cf, Other_Default_Ignorable_Code_Point and
// the variation selectors make up Unicode's Default_Ignorable_Code_Point,
// less the white space refused anyway) or replacement character, no space
// but U+0020, nothing blank-looking, and no backslash. A line that would
// hold one is not written, so a row whose command would gets noCommand and
// its plain git lines rather than a command the page drops.
func safe(s string) bool {
	if s == "" || !utf8.ValidString(s) || strings.ContainsRune(s, '\\') {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || r == utf8.RuneError ||
			unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Co, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector) ||
			(r != ' ' && unicode.Is(unicode.Zs, r)) || blank[r] {
			return false
		}
	}
	return true
}

// blank are the characters that look like nothing besides the spaces:
// braille pattern blank and the Hangul fillers.
var blank = map[rune]bool{0x2800: true, 0x3164: true, 0x115F: true, 0x1160: true, 0xFFA0: true}

func oidOK(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
