// Package workcopy finds out which repository a folder is a working copy of, and
// at which revision.
//
// The repository is not trusted. Its settings can name programs to run, so no
// version control program is started for git, Jujutsu and Mercurial: what is
// needed is read from their files. Only Subversion's own program can read its
// database, and it runs nothing for that. A file of the repository can lead to any
// other file, so only what looks like a revision or an address leaves this
// package, and never an error that has it.
package workcopy

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

const (
	// maxFile is the most that is read of a file, and maxParents how many
	// folders above the first one are looked at.
	maxFile    = 4 << 20
	maxParents = 100
)

// detector finds working copies of one version control system.
type detector struct {
	vcs string
	// find returns the working copy at root, and false if there is none. The
	// address is as it is written there, and can have a credential.
	find func(ctx context.Context, root string) (address, revision string, ok bool)
}

// detectors are in the order in which they are asked about a folder. Jujutsu can
// share its folder with git.
var detectors = []detector{
	{vcsref.TypeJujutsu, jujutsu},
	{vcsref.TypeGit, git},
	{vcsref.TypeMercurial, mercurial},
	{vcsref.TypeSVN, subversion},
}

// Detect returns the working copy that dir is in, the innermost one, without
// credentials. The type is vcsref.TypeUnknown if there is none. The repository is
// empty if it has no address on a server, and the revision if it is not known. It
// returns when ctx ends, also if a disk does not answer.
func Detect(ctx context.Context, dir string) vcsref.Reference {
	done := make(chan vcsref.Reference, 1)
	go func() {
		ref := vcsref.Reference{Type: vcsref.TypeUnknown}
		defer func() {
			_ = recover()
			done <- ref
		}()
		ref = detect(ctx, dir)
	}()
	select {
	case ref := <-done:
		return ref
	case <-ctx.Done():
		return vcsref.Reference{Type: vcsref.TypeUnknown}
	}
}

func detect(ctx context.Context, dir string) vcsref.Reference {
	unknown := vcsref.Reference{Type: vcsref.TypeUnknown}
	if !filepath.IsAbs(dir) || runtime.GOOS == "windows" && !onDrive(dir, "") {
		return unknown
	}
	dir, err := realPath(dir) // on Windows, it is on a drive too
	if err != nil {
		return unknown
	}
	for range maxParents {
		for _, d := range detectors {
			if ctx.Err() != nil {
				return unknown
			}
			address, revision, ok := d.find(ctx, dir)
			if !ok {
				continue
			}
			ref := vcsref.Reference{Type: d.vcs}
			ref.Repository, _ = vcsref.CleanURL(address)
			if isRevision(revision) {
				ref.Revision = revision
			}
			return ref
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return unknown
}

// isRevision reports whether v can be a hash, a number or a change id.
func isRevision(v string) bool {
	return len(v) <= 128 && strings.Trim(v, "0123456789abcdefghijklmnopqrstuvwxyz") == ""
}

func isHash(v string) bool {
	return (len(v) == 40 || len(v) == 64) && strings.Trim(v, "0123456789abcdef") == ""
}

var errFile = errors.New("not a file that can be read")

// open opens a regular file. A pipe or a device could keep the reader waiting.
// On Windows, no link to a share is opened either.
func open(path string) (*os.File, error) {
	path, err := withoutLinks(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errFile
	}
	f, err := os.OpenFile(path, os.O_RDONLY|nonBlocking, 0)
	if err != nil {
		return nil, err
	}
	// It can have been replaced.
	if info, err = f.Stat(); err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errFile
	}
	return f, nil
}

// read returns a file of at most maxFile.
func read(path string) ([]byte, error) {
	f, err := open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(raw) > maxFile {
		err = errFile
	}
	return raw, err
}

// readLine returns a file of one line.
func readLine(path string) (string, error) {
	raw, err := read(path)
	return strings.TrimRight(string(raw), "\r\n"), err
}

// openState opens the file name, with slashes, in dir, that has a revision. It is
// a file of that name and no link: what is read of it leaves this package if it
// looks like a revision, and some secrets do. Junctions on the way to dir are
// gone by then (realPath, follow), and filepath.EvalSymlinks fails for others.
func openState(dir, name string) (*os.File, error) {
	path := filepath.Join(dir, filepath.FromSlash(name))
	if _, err := withoutLinks(path); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(path) // a folder above it can be a link too
	if err != nil {
		return nil, err
	}
	end := "/" + name
	if real = filepath.ToSlash(real); !info.Mode().IsRegular() || len(real) < len(end) || !strings.EqualFold(real[len(real)-len(end):], end) {
		return nil, errFile
	}
	return open(filepath.FromSlash(real))
}

// readState returns the line of the file that openState opens.
func readState(dir, name string) (string, error) {
	f, err := openState(dir, name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxFile))
	return strings.TrimRight(string(raw), "\r\n"), err
}

func isDir(path string) bool {
	path, err := withoutLinks(path)
	if err != nil {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// follow returns the path that a file of the repository names, from the folder
// that it starts at. On Windows it has to be on a drive.
func follow(from, to string) (string, bool) {
	if to == "" || strings.ContainsRune(to, 0) || runtime.GOOS == "windows" && !onDrive(from, to) {
		return "", false
	}
	to = filepath.FromSlash(to)
	if !filepath.IsAbs(to) {
		to = filepath.Join(from, to)
	}
	to = filepath.Clean(to)
	real, err := withoutLinks(to) // openState takes no junction
	if errors.Is(err, os.ErrNotExist) {
		return to, true
	}
	return real, err == nil
}

// onDrive reports whether the Windows path to, or from if it is empty, is on a
// drive, or relative to a folder from that is. It looks at the text alone, so
// that nothing else is opened. A link can still lead elsewhere.
func onDrive(from, to string) bool {
	place := toolrule.PlaceOnWindows(to)
	if to == "" || place == toolrule.Relative {
		place = toolrule.PlaceOnWindows(from)
	}
	return place == toolrule.OnDrive
}
