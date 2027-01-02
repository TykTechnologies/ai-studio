//go:build !windows

package hook

import (
	"os"
	"path/filepath"
)

// follow returns where a path that exists leads to.
func follow(path string) (string, error) { return filepath.EvalSymlinks(path) }

func lstat(path string) error {
	_, err := os.Lstat(path)
	return err
}
