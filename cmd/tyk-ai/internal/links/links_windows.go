package links

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

const (
	// Literal starts a path that Windows takes as it is.
	Literal = `\\?\`

	maxLinks = 255 // as in filepath.EvalSymlinks
)

var (
	// ErrOffDrive is for a path that is not on a drive, or leads off it.
	ErrOffDrive = errors.New("the path is not on a drive, or leads off it")
	// ErrLink is for a link that cannot be followed.
	ErrLink = errors.New("a link that cannot be followed")
)

// Follow returns where a path on a drive leads, without symbolic links and
// junctions. It opens nothing that is not on a drive: it looks at the text of
// each link before it goes on. A drive can still be one of a share. The result
// starts with Literal, and is to be opened in that form, since Windows can read
// another one differently. ".." takes away the name before it, as Windows does.
//
// The error is os.ErrNotExist only if a part of the path does not exist.
func Follow(path string) (string, error) {
	path, err := literal(path)
	if err != nil {
		return "", err
	}
	for range maxLinks {
		next, linked, err := followFirst(path)
		if err != nil || !linked {
			return next, err
		}
		path = next
	}
	return "", ErrLink
}

// Lstat is os.Lstat for a path on a drive. It opens path only below the folder
// that Follow returns for the one it is in.
func Lstat(path string) (os.FileInfo, error) {
	path, err := literal(path)
	if err != nil {
		return nil, err
	}
	if dir := filepath.Dir(path); dir != path {
		followed, err := Follow(dir)
		if err != nil {
			return nil, err
		}
		path = filepath.Join(followed, filepath.Base(path))
	}
	return os.Lstat(path)
}

// literal returns path as Windows would open it.
func literal(path string) (string, error) {
	if toolrule.PlaceOnWindows(path) != toolrule.OnDrive {
		return "", ErrOffDrive
	}
	if strings.HasPrefix(path, Literal) {
		return filepath.Clean(path), nil
	}
	path, err := syscall.FullPath(path)
	if err != nil {
		return "", err
	}
	if len(path) > len(Literal) && (path[:len(Literal)] == `\\.\` || path[:len(Literal)] == Literal) {
		path = path[len(Literal):]
	}
	if toolrule.PlaceOnWindows(path) != toolrule.OnDrive {
		return "", ErrOffDrive
	}
	return Literal + path, nil
}

// followFirst returns path with its first link replaced by what that leads to,
// and path itself and false if it has none.
func followFirst(path string) (string, bool, error) {
	top := filepath.VolumeName(path) // of the disk that the names are on
	for i := len(top) + 1; i < len(path); i++ {
		// A name can have a colon and a stream after it. Only what is before that
		// can be a link.
		end := len(path)
		if n := strings.IndexAny(path[i:], `\:`); n >= 0 {
			end = i + n
		}
		at := path[:end]
		if n := strings.IndexByte(path[end:], '\\'); n >= 0 {
			i = end + n
		} else {
			i = len(path)
		}
		info, err := os.Lstat(at)
		if err != nil {
			return "", false, err
		}
		if info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) == 0 { // a junction is irregular
			continue
		}
		to, err := os.Readlink(at)
		if err != nil {
			if info.Mode()&fs.ModeSymlink == 0 && errors.Is(err, syscall.ENOENT) {
				continue // something else that is irregular
			}
			return "", false, ErrLink
		}
		if isVolume(to) {
			top = at // a disk without a letter, which is not left by this
			continue
		}
		if to, err = target(top, at, to); err != nil {
			return "", false, err
		}
		return filepath.Clean(to + path[end:]), true, nil
	}
	return path, false, nil
}

// isVolume reports whether a link leads to the top of a disk by its id.
func isVolume(to string) bool {
	id, ok := strings.CutPrefix(to, `\\?\Volume{`)
	return ok && strings.IndexByte(id, '}') == len(id)-2 && strings.HasSuffix(id, `}\`)
}

// target returns the path that the link at leads to, by its text to. top is the
// top of the disk that the link is on. A text that Windows can read as another
// path is refused: one that starts at the top, since the drive can be a folder of
// another one, or that goes above it, and one with "/" or a later "..".
func target(top, at, to string) (string, error) {
	names := strings.Split(to, `\`)
	switch {
	case toolrule.PlaceOnWindows(to) == toolrule.OnDrive:
		if !strings.HasPrefix(to, Literal) {
			to = Literal + to
		}
	case strings.HasPrefix(to, `\\`), strings.HasPrefix(to, "//"), strings.HasPrefix(to, `\?`):
		return "", ErrOffDrive
	case to == "", to[0] == '\\', filepath.VolumeName(to) != "":
		return "", ErrLink
	default:
		dir := filepath.Dir(at)
		for ; len(names) > 0 && (names[0] == ".." || names[0] == "."); names = names[1:] {
			if names[0] == "." {
				continue
			}
			if len(dir) <= len(top)+1 { // the top of a drive ends in a separator
				return "", ErrLink
			}
			dir = filepath.Dir(dir)
		}
		to = dir + `\` + strings.Join(names, `\`)
	}
	if strings.Contains(to, "/") || slices.Contains(names, "..") {
		return "", ErrLink
	}
	to = filepath.Clean(to)
	if toolrule.PlaceOnWindows(to) != toolrule.OnDrive {
		return "", ErrOffDrive
	}
	return to, nil
}
