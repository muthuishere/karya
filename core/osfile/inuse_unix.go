//go:build !windows

package osfile

func inUse(error) bool { return false }
