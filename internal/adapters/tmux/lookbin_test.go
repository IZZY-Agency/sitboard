package tmux

import (
	"os"
	"path/filepath"
	"testing"
)

// TestLookBinTrustsTheProgramFileNotTheFolderOnPath: the protection sits at
// the program file. A PATH folder the group can write (Homebrew's bin) may
// hold the link; a folder anybody can write may not; the file the link leads
// to must have the name looked up and sit in a folder nobody else can write.
func TestLookBinTrustsTheProgramFileNotTheFolderOnPath(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	me := os.Getuid()
	dir := func(name string, perm os.FileMode) string {
		t.Helper()
		d := filepath.Join(root, name)
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, perm); err != nil {
			t.Fatal(err)
		}
		return d
	}
	file := func(d, name string) string {
		t.Helper()
		p := filepath.Join(d, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	link := func(d, name, to string) {
		t.Helper()
		if err := os.Symlink(to, filepath.Join(d, name)); err != nil {
			t.Fatal(err)
		}
	}
	cellar := dir("cellar", 0o755)
	real := file(cellar, "tmux")
	other := file(cellar, "othertool")
	groupCellar := dir("groupcellar", 0o775)
	inGroup := file(groupCellar, "tmux")

	// The Homebrew shape: a group-writable PATH folder, a link to a file in a
	// 755 folder.
	brew := dir("brew", 0o775)
	link(brew, "tmux", real)
	if got := lookBin("tmux", brew, me); got != real {
		t.Fatalf("Homebrew shape: %q, want %q", got, real)
	}
	// A folder anybody can write stays refused, even with a good link.
	world := dir("world", 0o777)
	link(world, "tmux", real)
	if got := lookBin("tmux", world, me); got != "" {
		t.Fatalf("world-writable PATH folder: %q", got)
	}
	// A link named tmux to a file of another name is refused.
	renamed := dir("renamed", 0o775)
	link(renamed, "tmux", other)
	if got := lookBin("tmux", renamed, me); got != "" {
		t.Fatalf("link to a file of another name: %q", got)
	}
	// A link to a file in a group-writable folder is refused.
	toGroup := dir("togroup", 0o775)
	link(toGroup, "tmux", inGroup)
	if got := lookBin("tmux", toGroup, me); got != "" {
		t.Fatalf("link to a file in a group-writable folder: %q", got)
	}
	// A real file in a group-writable PATH folder is refused as well: its own
	// folder is not one nobody else can write.
	groupHere := dir("grouphere", 0o775)
	file(groupHere, "tmux")
	if got := lookBin("tmux", groupHere, me); got != "" {
		t.Fatalf("file in a group-writable folder: %q", got)
	}
}

// A program file that group or others can write is refused, on both paths: its
// folder is protected, its contents are not.
func TestLookBinRefusesAWritableProgramFile(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	me := os.Getuid()
	for _, mode := range []os.FileMode{0o775, 0o757} {
		d := filepath.Join(root, mode.String())
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		f := filepath.Join(d, "tmux")
		if err := os.WriteFile(f, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(f, mode); err != nil {
			t.Fatal(err)
		}
		bin := filepath.Join(root, "bin"+mode.String())
		if err := os.Mkdir(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(f, filepath.Join(bin, "tmux")); err != nil {
			t.Fatal(err)
		}
		if got := lookBin("tmux", bin, me); got != "" {
			t.Fatalf("PATH lookup, file %v: %q", mode, got)
		}
		if got := lookBin(f, "", me); got != "" {
			t.Fatalf("explicit path, file %v: %q", mode, got)
		}
	}
}

// A PATH entry that goes through a link and "..": the folder checked is the
// folder searched, both the resolved one.
func TestLookBinChecksTheFolderItSearches(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	me := os.Getuid()
	mkdir := func(p string, perm os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil {
			t.Fatal(err)
		}
		return p
	}
	cellar := mkdir(filepath.Join(root, "cellar"), 0o755)
	prog := filepath.Join(cellar, "tmux")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The folder named by the text "base/link/..", which a lexical clean turns
	// into base, is really t0; t0 is safe, base is open and holds a link to a
	// good program.
	base := mkdir(filepath.Join(root, "base"), 0o777)
	t0 := mkdir(filepath.Join(root, "t0"), 0o755)
	inner := mkdir(filepath.Join(t0, "inner"), 0o755)
	if err := os.Symlink(inner, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(prog, filepath.Join(base, "tmux")); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(base, "link") + "/.."
	if got := lookBin("tmux", entry, me); got != "" {
		t.Fatalf("searched the folder that was not checked: %q", got)
	}
	// And the folder that was checked is searched: a program there is found.
	if err := os.Symlink(prog, filepath.Join(t0, "tmux")); err != nil {
		t.Fatal(err)
	}
	if got := lookBin("tmux", entry, me); got != prog {
		t.Fatalf("PATH entry through a link: %q, want %q", got, prog)
	}
	// A PATH entry may itself be a link to a folder.
	if got := lookBin("tmux", filepath.Join(base, "link", "..", "..", "t0"), me); got != prog {
		t.Fatalf("PATH entry with dots: %q", got)
	}
}

// An explicit relative path comes back absolute (or ""), or the runner would
// search PATH again for the bare name.
func TestLookBinExplicitPathIsAbsolute(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tmux"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	for _, name := range []string{"./tmux", "tmux/../tmux"} {
		if got, want := lookBin(name, "", os.Getuid()), filepath.Join(root, "tmux"); got != want {
			t.Fatalf("lookBin(%q) = %q, want %q", name, got, want)
		}
	}
}

// Each check apart, so removing one is noticed.
func TestLookBinEachCheckApart(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	me := os.Getuid()
	mk := func(path string, perm os.FileMode) string {
		t.Helper()
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, perm); err != nil {
			t.Fatal(err)
		}
		return path
	}
	prog := func(dir, name string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	link := func(dir, name, to string) {
		t.Helper()
		if err := os.Symlink(to, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}

	// A PATH folder of another account (not root) is refused although the file
	// it links to, and its folder, are root's. (The same for the program's own
	// folder and file needs a file of another account: not made without root,
	// so those two ownership checks are covered together by the test of
	// TestLookBin, not apart.)
	if _, err := os.Stat("/usr/bin/env"); err == nil {
		bin := mk(filepath.Join(root, "otherpath"), 0o755)
		link(bin, "env", "/usr/bin/env")
		if got := lookBin("env", bin, me); got == "" {
			t.Fatal("the control: a folder of the user's linking to root's env is found")
		}
		if got := lookBin("env", bin, me+1); got != "" {
			t.Fatalf("a PATH folder of another account: %q", got)
		}
	}
	// A folder named tmux is not a program.
	dirs := mk(filepath.Join(root, "dirs"), 0o755)
	mk(filepath.Join(dirs, "tmux"), 0o755)
	if got := lookBin("tmux", dirs, me); got != "" {
		t.Fatalf("a folder named tmux: %q", got)
	}
	// A program in a folder others (not group) can write.
	odd := mk(filepath.Join(root, "odd"), 0o757)
	oddProg := prog(odd, "tmux")
	oddBin := mk(filepath.Join(root, "oddbin"), 0o755)
	link(oddBin, "tmux", oddProg)
	if got := lookBin("tmux", oddBin, me); got != "" {
		t.Fatalf("a program in a 0757 folder: %q", got)
	}
	// Homebrew: a protected bin inside a group-writable Cellar, linked from a
	// group-writable PATH folder.
	protected := mk(filepath.Join(root, "cellar", "tmux", "bin"), 0o755)
	mk(filepath.Join(root, "cellar"), 0o775)
	real := prog(protected, "tmux")
	brew := mk(filepath.Join(root, "brew"), 0o775)
	link(brew, "tmux", real)
	if got := lookBin("tmux", brew, me); got != real {
		t.Fatalf("protected bin in a group-writable Cellar: %q, want %q", got, real)
	}
	// An explicit path may lead through a link to a file of another name.
	exp := mk(filepath.Join(root, "explicit"), 0o755)
	other := prog(protected, "othertool")
	link(exp, "tmux", other)
	if got := lookBin(filepath.Join(exp, "tmux"), "", me); got != other {
		t.Fatalf("explicit link to another name: %q, want %q", got, other)
	}
}
