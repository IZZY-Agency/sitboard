//go:build linux

package mounts

import "os"

// Points returns every mount point this process sees, absolute.
func Points() ([]string, error) {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	return parseMountinfo(b)
}
