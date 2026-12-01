//go:build !darwin && !linux

package mounts

// Points cannot tell here: the removal refuses.
func Points() ([]string, error) { return nil, ErrUnknown }
