package workcopy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// maxLinks is as in filepath.EvalSymlinks.
const maxLinks = 255

var (
	errOffDrive = errors.New("the path is not on a drive, or leads off it")
	errLinks    = errors.New("a link that cannot be followed")
)

// realPath is filepath.EvalSymlinks for a path on a drive that can also lead
// through junctions: that one fails below them.
func realPath(path string) (string, error) {
	path, err := withoutLinks(path)
	if err != nil {
		return "", err
	}
	if path, err = filepath.EvalSymlinks(path); err == nil && !onDrive(path, "") {
		return "", errOffDrive
	}
	return path, err
}

// withoutLinks returns where a path on a drive leads, without links and
// junctions. It looks at the text of each before it opens what that leads to. The
// error is os.ErrNotExist only if a part of the path does not exist.
func withoutLinks(path string) (string, error) {
	if !onDrive(path, "") {
		return "", errOffDrive
	}
	path = filepath.Clean(path) // Windows takes "link\.." away too
	for range maxLinks {
		next, err := withoutFirstLink(path)
		if err != nil || next == path {
			return next, err
		}
		path = next
	}
	return "", errLinks
}

// withoutFirstLink returns path with its first link or junction replaced by what
// that leads to, and path itself if it has none.
func withoutFirstLink(path string) (string, error) {
	start := len(filepath.VolumeName(path)) + 1
	for end := start; end < len(path); end++ {
		if i := strings.IndexByte(path[end:], filepath.Separator); i >= 0 {
			end += i
		} else {
			end = len(path)
		}
		at := path[:end]
		info, err := os.Lstat(at)
		if err != nil {
			return "", err
		}
		if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 { // a junction is irregular
			continue
		}
		to, err := os.Readlink(at)
		if err != nil {
			if info.Mode()&fs.ModeSymlink == 0 && errors.Is(err, syscall.ENOENT) {
				continue // something else that is irregular
			}
			return "", errLinks
		}
		switch {
		case strings.HasPrefix(to, `\\?\Volume{`): // a disk without a letter
			continue
		case filepath.IsAbs(to):
		case strings.HasPrefix(to, `\`):
			to = filepath.VolumeName(path) + to
		default:
			to = filepath.Join(filepath.Dir(at), to)
		}
		if !onDrive(to, "") {
			return "", errOffDrive
		}
		return filepath.Join(to, path[end:]), nil
	}
	return path, nil
}
