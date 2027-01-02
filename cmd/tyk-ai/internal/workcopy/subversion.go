package workcopy

import (
	"bytes"
	"context"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"
)

// svnTime is the most that svn may take.
const svnTime = 5 * time.Second

func subversion(ctx context.Context, root string) (address, revision string, ok bool) {
	if !isDir(filepath.Join(root, ".svn")) {
		return "", "", false
	}
	program, ok := svnProgram(root)
	if !ok || !isLocal(filepath.Join(root, ".svn")) {
		return "", "", true
	}
	ctx, cancel := context.WithTimeout(ctx, svnTime)
	defer cancel()
	// It reads its database only: it asks no server, and a working copy cannot
	// name programs. The "@" at the end keeps one in the path from being a
	// revision.
	cmd := exec.CommandContext(ctx, program, "info", "--xml", "--non-interactive", "--", root+"@")
	cmd.Dir = os.TempDir()
	cmd.WaitDelay = time.Second
	hide(cmd)
	out := &limited{max: maxFile}
	cmd.Stdout = out
	if cmd.Run() != nil || out.over {
		return "", "", true
	}
	var info struct {
		Entry struct {
			Revision string `xml:"revision,attr"`
			Root     string `xml:"repository>root"`
		} `xml:"entry"`
	}
	if xml.Unmarshal(out.Bytes(), &info) != nil {
		return "", "", true
	}
	return info.Entry.Root, info.Entry.Revision, true
}

// isLocal reports whether what is in dir can be opened by another program: on
// Windows, no link there leads off the drives.
func isLocal(dir string) bool {
	entries, err := os.ReadDir(dir)
	return err == nil && !slices.ContainsFunc(entries, func(e os.DirEntry) bool {
		_, err := withoutLinks(filepath.Join(dir, e.Name()))
		return err != nil
	})
}

// svnProgram returns the svn on the PATH, by its absolute path, but not one that
// the project of the working copy at root can have brought: a PATH can have
// folders of a project.
func svnProgram(root string) (string, bool) {
	program, err := exec.LookPath("svn") // not in the current folder
	if err != nil || !filepath.IsAbs(program) {
		return "", false
	}
	real, err := filepath.EvalSymlinks(program)
	if err != nil {
		return "", false
	}
	theirs, ok := projectFolders(root)
	if !ok {
		return "", false
	}
	for _, path := range []string{program, real} {
		for _, dir := range parents(path) {
			info, err := os.Stat(dir)
			if err != nil || slices.ContainsFunc(theirs, func(their os.FileInfo) bool { return os.SameFile(their, info) }) {
				return "", false
			}
		}
	}
	return program, true
}

// projectFolders returns root and the folders above it that can be of the same
// project: all but the user's home, what is above that, and the top of the disk.
// Those count only if they are a working copy themselves.
func projectFolders(root string) (out []os.FileInfo, ok bool) {
	home, err := os.UserHomeDir()
	if err == nil {
		home, err = filepath.EvalSymlinks(home)
	}
	var shared []os.FileInfo
	if err == nil {
		for _, dir := range append(parents(home), home) {
			if info, err := os.Stat(dir); err == nil {
				shared = append(shared, info)
			}
		}
	}
	for _, dir := range append(parents(root), root) {
		info, err := os.Stat(dir)
		if err != nil {
			return nil, false
		}
		common := dir == filepath.Dir(dir) || slices.ContainsFunc(shared, func(s os.FileInfo) bool { return os.SameFile(s, info) })
		if !common || dir == root || isWorkingCopy(dir) {
			out = append(out, info)
		}
	}
	return out, true
}

// isWorkingCopy reports whether dir has what a version control system keeps
// there. For a linked one, that can be a file.
func isWorkingCopy(dir string) bool {
	return slices.ContainsFunc([]string{".git", ".jj", ".hg", ".svn"}, func(name string) bool {
		_, err := os.Lstat(filepath.Join(dir, name))
		return err == nil
	})
}

// parents returns the folders above path, the nearest one first.
func parents(path string) (out []string) {
	for dir := filepath.Dir(path); ; dir = filepath.Dir(dir) {
		out = append(out, dir)
		if dir == filepath.Dir(dir) {
			return out
		}
	}
}

// limited keeps up to max bytes.
type limited struct {
	bytes.Buffer
	max  int
	over bool
}

func (l *limited) Write(p []byte) (int, error) {
	if l.Len()+len(p) > l.max {
		l.over = true
		return len(p), nil
	}
	return l.Buffer.Write(p)
}
