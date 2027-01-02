//go:build !windows

package workcopy

import "path/filepath"

func realPath(path string) (string, error) { return filepath.EvalSymlinks(path) }

// withoutLinks is for Windows only.
func withoutLinks(path string) (string, error) { return path, nil }
