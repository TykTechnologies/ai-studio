//go:build !windows

package hook

import "path/filepath"

// follow returns where a path that exists leads to.
func follow(path string) (string, error) { return filepath.EvalSymlinks(path) }
