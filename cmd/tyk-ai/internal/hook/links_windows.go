package hook

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/links"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// follow returns where a path that exists leads to, as Windows names the file:
// without symbolic links, junctions, drives of subst and short names, of which
// filepath.EvalSymlinks leaves some in the path. Opening a file of a share signs
// in to its server, so a path that names one, or a link to one, is not opened,
// and is not known. A mapped drive is opened, and is then not known.
func follow(path string) (string, error) {
	if toolrule.PlaceOnWindows(path) != toolrule.OnDrive {
		return "", errors.New("not on a drive")
	}
	volume := filepath.VolumeName(path)
	at := volume + `\`
	for _, name := range strings.FieldsFunc(path[len(volume):], func(r rune) bool { return r == '/' || r == '\\' }) {
		if name != ".." {
			at = filepath.Join(at, name)
			continue
		}
		// Windows takes "link\.." away, but not every tool does.
		dir, err := finalPath(at)
		if err != nil {
			return "", err
		}
		at = filepath.Dir(dir)
	}
	return finalPath(at)
}

// lstat looks at path itself, and follows only the links above it.
func lstat(path string) error {
	_, err := links.Lstat(path)
	return err
}

// finalPath fails with os.ErrNotExist only if a part of path does not exist.
func finalPath(path string) (string, error) {
	path, err := links.Follow(path)
	if err != nil {
		return "", err
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	// Without the right to read, and for folders too.
	h, err := windows.CreateFile(name, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
	if err != nil || int(n) > len(buf) {
		// Not with %w: the file is there, only its name is not known.
		return "", fmt.Errorf("no final path: %v", err)
	}
	final, ok := strings.CutPrefix(windows.UTF16ToString(buf[:n]), links.Literal)
	if !ok || len(filepath.VolumeName(final)) != 2 {
		return "", errors.New("it does not lead to a drive")
	}
	return final, nil
}
