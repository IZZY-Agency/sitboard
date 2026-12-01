package source_test

import (
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/source"
)

// An opener creates a new session running only a command of plain words:
// two to eight, each of letters, digits, space and ._+@,:~/- (nothing any
// parser of a command line would read as more than the word), the first an
// absolute clean path; in an absolute folder, named issue-<number>.
func TestOpenRequestCheck(t *testing.T) {
	ok := source.OpenRequest{Folder: "/home/dev/projects/alpha", Name: "issue-34", Command: []string{"/opt/sitboard/bin/sitboard", "start", "0123456789abcdef0123456789abcdef"}}
	if err := ok.Check(); err != nil {
		t.Fatalf("a good request: %v", err)
	}
	bad := map[string]func(*source.OpenRequest){
		"no command":            func(o *source.OpenRequest) { o.Command = nil },
		"one word":              func(o *source.OpenRequest) { o.Command = o.Command[:1] },
		"nine words":            func(o *source.OpenRequest) { o.Command = append(o.Command, "a", "b", "c", "d", "e", "f") },
		"relative binary":       func(o *source.OpenRequest) { o.Command = []string{"sitboard", "start", "x"} },
		"unclean binary":        func(o *source.OpenRequest) { o.Command = []string{"/opt/../sitboard", "start", "x"} },
		"a quote":               func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", "it's"} },
		"a double quote":        func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", `"x"`} },
		"a backslash":           func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", `a\b`} },
		"a dollar":              func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", "$x"} },
		"a semicolon":           func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", "a;b"} },
		"a newline":             func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", "a\nb"} },
		"a hash":                func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", "#{x}"} },
		"non-ASCII":             func(o *source.OpenRequest) { o.Command = []string{"/opt/é/sitboard", "start"} },
		"an empty word":         func(o *source.OpenRequest) { o.Command = []string{"/opt/sitboard", ""} },
		"relative folder":       func(o *source.OpenRequest) { o.Folder = "projects/alpha" },
		"no folder":             func(o *source.OpenRequest) { o.Folder = "" },
		"folder with a newline": func(o *source.OpenRequest) { o.Folder = "/home/dev/a\nb" },
		"unclean folder":        func(o *source.OpenRequest) { o.Folder = "/home/dev/../etc" },
		"another name":          func(o *source.OpenRequest) { o.Name = "worker" },
		"name with a space":     func(o *source.OpenRequest) { o.Name = "issue-34 x" },
		"name without a number": func(o *source.OpenRequest) { o.Name = "issue-" },
	}
	for name, mod := range bad {
		o := ok
		o.Command = append([]string(nil), ok.Command...)
		mod(&o)
		if err := o.Check(); err == nil {
			t.Errorf("%s: accepted %+v", name, o)
		}
	}
	eight := ok
	eight.Command = append(append([]string(nil), ok.Command...), "a", "b", "c", "d", "e")
	if err := eight.Check(); err != nil {
		t.Errorf("eight words: %v", err)
	}
}
