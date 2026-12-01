package startcmd

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/contract"
)

func TestTheCommandIsBuiltFromTheFixedTemplate(t *testing.T) {
	cases := []struct {
		name string
		r    Request
		want string
	}{
		{"claude, own setting, no worktree",
			Request{Tool: contract.StartClaude, Mode: contract.StartDefault, Repo: "acme/widgets", Number: 34},
			`'claude' 'Work on issue #34 of acme/widgets.'`},
		{"claude, plan, worktree",
			Request{Tool: contract.StartClaude, Mode: contract.StartPlan, Worktree: true, Repo: "acme/widgets", Number: 34},
			`'claude' '--permission-mode' 'plan' '--worktree' 'issue-34' 'Work on issue #34 of acme/widgets.'`},
		{"codex, own setting, worktree",
			Request{Tool: contract.StartCodex, Mode: contract.StartDefault, Worktree: true, Repo: "group/sub/app", Number: 2147483647},
			`'codex' '--worktree' 'Work on issue #2147483647 of group/sub/app.'`},
		{"codex, no worktree",
			Request{Tool: contract.StartCodex, Mode: contract.StartDefault, Repo: "a.b/c_d-e", Number: 1},
			`'codex' 'Work on issue #1 of a.b/c_d-e.'`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Line(c.r)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("line\n got %s\nwant %s", got, c.want)
			}
		})
	}
}

func TestNameIsTheIssueNumber(t *testing.T) {
	if got := Name(34); got != "issue-34" {
		t.Fatalf("name %q", got)
	}
}

// Only the modes the tool takes; nothing that skips permission prompts or the
// sandbox, whatever the page sends.
func TestUnknownToolsAndModesAreRefused(t *testing.T) {
	ok := Request{Tool: contract.StartClaude, Mode: contract.StartDefault, Repo: "acme/widgets", Number: 3}
	for _, tool := range []contract.StartTool{"", "aider", "Claude", "claude ", "bash"} {
		r := ok
		r.Tool = tool
		if _, err := Line(r); !errors.Is(err, ErrTool) {
			t.Errorf("tool %q: %v", tool, err)
		}
	}
	for _, tool := range contract.StartTools {
		for _, mode := range []contract.StartMode{"", "bypassPermissions", "dontAsk", "acceptEdits", "auto", "manual",
			"danger-full-access", "never", "dangerously-skip-permissions", "Plan", "plan "} {
			r := ok
			r.Tool, r.Mode = tool, mode
			if _, err := Line(r); !errors.Is(err, ErrMode) {
				t.Errorf("%s mode %q: %v", tool, mode, err)
			}
		}
	}
	r := ok
	r.Tool, r.Mode = contract.StartCodex, contract.StartPlan
	if _, err := Line(r); !errors.Is(err, ErrMode) {
		t.Errorf("codex plan: %v", err)
	}
}

func TestModesOfEachTool(t *testing.T) {
	if got := Modes(contract.StartClaude); !slices.Equal(got, []contract.StartMode{contract.StartDefault, contract.StartPlan}) {
		t.Errorf("claude %v", got)
	}
	if got := Modes(contract.StartCodex); !slices.Equal(got, []contract.StartMode{contract.StartDefault}) {
		t.Errorf("codex %v", got)
	}
	if got := Modes("aider"); len(got) != 0 {
		t.Errorf("unknown tool %v", got)
	}
	for _, tool := range contract.StartTools {
		if len(Modes(tool)) == 0 {
			t.Errorf("%s has no mode", tool)
		}
	}
}

// A repository or number the template cannot hold safely is refused, never
// escaped: a quote, a backslash, a control character, a space or anything a
// shell could expand would change what the owner sees from what runs.
func TestARepositoryOrNumberOutsideTheSafeShapeIsRefused(t *testing.T) {
	ok := Request{Tool: contract.StartClaude, Mode: contract.StartDefault, Repo: "acme/widgets", Number: 3}
	for _, repo := range []string{"", "acme", "/acme/widgets", "acme/widgets/", "acme//widgets", "acme/wid'gets",
		`acme/wid\gets`, "acme/wid gets", "acme/wid\ngets", "acme/wid\rgets", "acme/wid\tgets", "acme/$(id)", "acme/`id`",
		"acme/w*", "acme/~w", "acme/w;id", "acme/w\x00", "acme/wïdgets", "acme/w\u200bidgets", "acme/" + strings.Repeat("w", 300),
		"-acme/widgets", "acme/-widgets", "./widgets", "acme/.."} {
		r := ok
		r.Repo = repo
		if _, err := Line(r); !errors.Is(err, ErrUnsafe) {
			t.Errorf("repo %q: %v", repo, err)
		}
	}
	for _, n := range []int{0, -1, 2147483648} {
		r := ok
		r.Number = n
		if _, err := Line(r); !errors.Is(err, ErrUnsafe) {
			t.Errorf("number %d: %v", n, err)
		}
	}
}

// Every word of every line is single-quoted and holds no quote, backslash or
// control character, so fish, zsh, bash and sh read it the same and no alias
// or abbreviation of the owner's expands it (a function of the tool's name,
// and a fish alias, which is a function, is still used); the line ends with
// no newline.
func TestEveryLineIsQuotedTheSameForEveryShell(t *testing.T) {
	for _, tool := range contract.StartTools {
		for _, mode := range Modes(tool) {
			for _, wt := range []bool{false, true} {
				line, err := Line(Request{Tool: tool, Mode: mode, Worktree: wt, Repo: "group/sub.x/app_1-2", Number: 905})
				if err != nil {
					t.Fatal(err)
				}
				if strings.ContainsAny(line, "\\\n\r\t\x00`$;&|<>(){}*?!~\"") {
					t.Fatalf("unsafe character in %q", line)
				}
				for _, w := range words(line) {
					if len(w) < 3 || w[0] != '\'' || w[len(w)-1] != '\'' || strings.Contains(w[1:len(w)-1], "'") {
						t.Fatalf("word %q of %q is not one single-quoted word", w, line)
					}
				}
			}
		}
	}
}

// words splits a line built by Line back into its quoted words.
func words(line string) []string {
	var out []string
	for rest := line; rest != ""; {
		end := strings.Index(rest[1:], "'") + 2
		out = append(out, rest[:end])
		rest = strings.TrimPrefix(rest[end:], " ")
	}
	return out
}

func TestThePromptNamesOnlyTheNumberAndTheRepository(t *testing.T) {
	if got := Prompt("acme/widgets", 34); got != "Work on issue #34 of acme/widgets." {
		t.Fatalf("prompt %q", got)
	}
}

// The last guard: a word of any other shape is refused, never escaped.
func TestQuoteRefusesAWordOfAnotherShape(t *testing.T) {
	for _, w := range []string{"", "it's", `a\b`, "a\nb", "a\rb", "a\tb", "$(id)", "`id`", "a;b", "a|b", "a&b", "a>b",
		"a*", "~", "a!b", `a"b`, "é", "\u200b", "\x00", "a{b}", "a(b)", "a=b", "a%b", "a+b", "a,b", "a@b", "a^b", "a?b", "[a]"} {
		if got, err := quote([]string{"claude", w}); !errors.Is(err, ErrUnsafe) {
			t.Errorf("word %q: %q, %v", w, got, err)
		}
	}
	if got, err := quote([]string{"--worktree", "Work on issue #1 of a/b.c_d-e:f."}); err != nil || got != `'--worktree' 'Work on issue #1 of a/b.c_d-e:f.'` {
		t.Fatalf("%q, %v", got, err)
	}
}
