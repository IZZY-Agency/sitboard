package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/IZZY-Agency/sitboard/internal/leftover"
)

// `sitboard leftovers remove`: a bad command line exits 2 with the usage, a
// refusal exits 1 naming why on stderr, help exits 0. Nothing here reaches
// git: every case is refused before it is asked (the lab tests in
// internal/leftover run the removal itself).
func TestLeftoversCommandLine(t *testing.T) {
	at := strings.Repeat("ab", 20)
	for _, c := range []struct {
		args       []string
		code       int
		out, inErr string
	}{
		{nil, 2, "", "usage: sitboard leftovers remove"},
		{[]string{"purge"}, 2, "", "usage: sitboard leftovers remove"},
		{[]string{"remove", "--bogus"}, 2, "", "flag provided but not defined"},
		{[]string{"remove", "--repo", "/r", "--branch", "x", "--at", at, "extra"}, 2, "", `unexpected argument "extra"`},
		{[]string{"remove", "-h"}, 0, "", "-dry-run"},
		{[]string{"remove", "--repo", "/r", "--branch", "-x", "--at", at}, 1, "", `refused: "-x" is not a branch name`},
		{[]string{"remove", "--repo", "rel", "--branch", "x", "--at", at, "--dry-run"}, 1, "", "refused: \"rel\" is not a clean absolute path"},
	} {
		var out, errb bytes.Buffer
		code := leftoversCode(context.Background(), c.args, &out, &errb, leftover.Machine{})
		if code != c.code || out.String() != c.out || !strings.Contains(errb.String(), c.inErr) {
			t.Errorf("%q: exit %d, out %q, err %q; want %d, %q, %q", c.args, code, out.String(), errb.String(), c.code, c.out, c.inErr)
		}
	}
}

// The command is a subcommand of the binary, not a server flag: main hands
// it everything after "leftovers".
func TestLeftoversIsASubcommand(t *testing.T) {
	if !isLeftovers([]string{"leftovers", "remove"}) || isLeftovers([]string{"--port", "0"}) || isLeftovers(nil) {
		t.Fatal("leftovers is not told apart from the server's flags")
	}
}
