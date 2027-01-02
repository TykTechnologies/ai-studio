//go:build !windows

package workcopy

import "path/filepath"

func realPath(path string) (string, error) { return filepath.EvalSymlinks(path) }
