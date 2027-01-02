package workcopy

import (
	"path/filepath"
	"strings"
	"syscall"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/links"
)

// realPath is filepath.EvalSymlinks for a path on a drive that can also lead
// through junctions: that one fails below them.
func realPath(path string) (string, error) {
	path, err := withoutLinks(path)
	if err != nil {
		return "", err
	}
	if path, err = filepath.EvalSymlinks(path); err == nil && !onDrive(path, "") {
		return "", links.ErrOffDrive
	}
	return path, err
}

// withoutLinks returns where a path on a drive leads, without links and
// junctions, and opens nothing that is not on one. The error is os.ErrNotExist
// only if a part of the path does not exist.
func withoutLinks(path string) (string, error) {
	path, err := links.Follow(path)
	if err != nil {
		return "", err
	}
	// The form that other programs take too, if Windows does not read it as the
	// name of another file.
	path = strings.TrimPrefix(path, links.Literal)
	if full, err := syscall.FullPath(path); err != nil || full != path {
		return "", links.ErrLink
	}
	return path, nil
}
