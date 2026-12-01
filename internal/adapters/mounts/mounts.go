// Package mounts lists where disks are mounted on this machine, for
// `sitboard leftovers remove`: a worktree with a mount beneath it is never
// removed, since git's recursive delete would reach into the mounted disk.
// It reads only the mount points, never what is on them.
package mounts

import (
	"bufio"
	"bytes"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// ErrUnknown: the mount table could not be read here.
var ErrUnknown = errors.New("mounts: the mount table cannot be read on this system")

// parseMountinfo reads the mount points of a Linux /proc/<pid>/mountinfo:
// the fifth field of each line (a whole record: wholeRecord), the fields split at the ASCII space the
// kernel writes between them and nowhere else, with the kernel's octal
// escapes (\040 a space, \011 a tab, \012 a newline, \134 a backslash)
// undone. A line it cannot read that way, or a mount point that is not an
// absolute path, makes the whole table unknown.
func parseMountinfo(b []byte) ([]string, error) {
	var points []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		f := strings.Split(sc.Text(), " ")
		if !wholeRecord(f) {
			return nil, errors.New("mounts: a mountinfo line is not a whole record")
		}
		p, err := unescape(f[4])
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(p, "/") {
			return nil, errors.New("mounts: a mount point in mountinfo is not an absolute path")
		}
		points = append(points, p)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(points) == 0 {
		return nil, errors.New("mounts: an empty mount table")
	}
	return points, nil
}

// wholeRecord: a mountinfo line's fields as the kernel writes them, none
// empty: mount ID, parent ID, major:minor, root, mount point, mount options
// and any optional fields; then the separator "-"; then at least the file
// system type, the source and the super block's options.
func wholeRecord(f []string) bool {
	if len(f) < 10 || slices.Contains(f, "") {
		return false
	}
	sep := slices.Index(f[6:], "-")
	return sep >= 0 && len(f)-(6+sep)-1 >= 3
}

func unescape(s string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' {
			b.WriteByte(s[i])
			continue
		}
		if i+4 > len(s) {
			return "", errors.New("mounts: a broken escape in mountinfo")
		}
		n, err := strconv.ParseUint(s[i+1:i+4], 8, 8)
		if err != nil {
			return "", errors.New("mounts: a broken escape in mountinfo")
		}
		b.WriteByte(byte(n))
		i += 3
	}
	return b.String(), nil
}
