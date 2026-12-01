package mounts

import (
	"runtime"
	"slices"
	"testing"
)

func TestParseMountinfo(t *testing.T) {
	in := "22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw\n" +
		"40 22 0:35 / /home/dev/my\\040disk rw - fuse x rw\n" +
		"41 22 0:36 / /mnt/back\\134slash rw - tmpfs t rw\n"
	got, err := parseMountinfo([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"/", "/home/dev/my disk", `/mnt/back\slash`}; !slices.Equal(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// The kernel separates fields with an ASCII space only: a no-break space
	// inside a bind mount's source folder does not shift the mount point.
	nb := "50 22 0:37 /src\u00a0dir /home/dev/wt/data rw - ext4 /dev/sdb1 rw\n"
	if got, err := parseMountinfo([]byte(nb)); err != nil || !slices.Equal(got, []string{"/home/dev/wt/data"}) {
		t.Fatalf("got %q, %v", got, err)
	}
	for _, bad := range []string{
		"", "1 2 3 4\n", "40 22 0:35 / /a\\04 rw\n", "40 22 0:35 / /a\\9z9 rw\n",
		"40 22 0:35 / a/b rw - x y rw\n",                                           // a mount point that is not absolute
		"40 22  0:35 / /a rw - x y rw\n",                                           // two spaces: a field is empty
		"40 22 0:35 /\t/a rw - x y rw\n",                                           // a tab is no separator
		"40 22 0:35 / /a\\040 rw - x y rw\n" + "41 22 0:36 / \\040b rw - x y rw\n", // " b"
		// a record cut short: both sides of the " - " separator are required
		"40 22 0:35 / /a\n", "40 22 0:35 / /a rw\n", "40 22 0:35 / /a rw shared:1\n",
		"40 22 0:35 / /a rw -\n", "40 22 0:35 / /a rw - ext4 /dev/sdb1\n", "40 22 0:35 / /a - ext4 /dev/sdb1 rw\n",
		"40 22 0:35 / /a rw - ext4  rw\n",
		"40 22 0:35 / /a rw shared:1 master:2 propagate_from:3 unbindable\n", // no separator
		"40 22 0:35 / /a rw shared:1 master:2 - ext4 /dev/sdb1\n",            // one field short after it
		"22 1 8:1 / / rw - ext4 /dev/sda1 rw\n" + "40 22 0:35 / /a\n",        // one bad record spoils the table
	} {
		if p, err := parseMountinfo([]byte(bad)); err == nil {
			t.Errorf("%q read as %q", bad, p)
		}
	}
}

// This machine's own table has the root folder in it.
func TestPointsHere(t *testing.T) {
	p, err := Points()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		if err == nil {
			t.Fatalf("points %q where the table cannot be read", p)
		}
		return
	}
	if err != nil || !slices.Contains(p, "/") {
		t.Fatalf("points %q, %v", p, err)
	}
}
