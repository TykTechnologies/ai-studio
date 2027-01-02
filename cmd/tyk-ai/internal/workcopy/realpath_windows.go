package workcopy

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// maxLinks is as in filepath.EvalSymlinks.
const maxLinks = 255

// realPath is filepath.EvalSymlinks for a path on a drive that can also lead
// through junctions: that one fails below them. What it opens stays on a drive.
func realPath(path string) (string, error) {
	path = filepath.Clean(path)
	for range maxLinks {
		next, err := withoutFirstLink(path)
		if err != nil {
			return "", err
		}
		if next == path {
			return filepath.EvalSymlinks(path)
		}
		path = next
	}
	return "", errFile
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
			if info.Mode()&fs.ModeSymlink == 0 {
				continue // something else that is irregular
			}
			return "", err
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
			return "", errFile
		}
		return filepath.Join(to, path[end:]), nil
	}
	return path, nil
}
