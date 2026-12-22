//go:build !windows

package userdir

// busy: elsewhere a file can be replaced while it is read.
func busy(error) bool { return false }
