package hook

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// shells is where Codex looks for PowerShell when a call asks for it, which the
// hook is not told. Grok Build is taken to do the same. Everything here is
// looked up for each call: an earlier one may have put PowerShell there.
type shells struct {
	getenv func(string) string
	// login is the shell of the user's account.
	login func() (string, error)
	// paths are the PATHs that the client may have, other than the hook's own:
	// the start-up files of a shell between them can change it.
	paths  func() ([]string, error)
	isFile func(string) (bool, error)
}

func thisShells() shells {
	return shells{getenv: os.Getenv, login: loginShell, paths: clientPaths, isFile: func(path string) (bool, error) {
		info, err := os.Stat(path)
		switch {
		case err == nil:
			return info.Mode().IsRegular(), nil
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR), errors.Is(err, fs.ErrPermission):
			return false, nil // the client, as the same user, does not find it either
		}
		return false, err
	}}
}

// powerShell reports whether the client could run a call in PowerShell on Linux
// or macOS. Every doubt is a yes.
func (s shells) powerShell() bool {
	if found, err := s.isFile("/usr/local/bin/pwsh"); found || err != nil {
		return true
	}
	if isPowerShell(s.getenv("SHELL")) || isPowerShell(s.getenv("GROK_SHELL")) {
		return true
	}
	paths, err := s.paths()
	if err != nil {
		return true
	}
	var seen []string
	for _, list := range append(paths, s.getenv("PATH")) {
		for _, dir := range strings.Split(list, ":") {
			if slices.Contains(seen, dir) {
				continue
			}
			seen = append(seen, dir)
			if !filepath.IsAbs(dir) {
				return true // it depends on the client's own directory
			}
			for _, name := range []string{"pwsh", "powershell"} {
				if found, err := s.isFile(filepath.Join(dir, name)); found || err != nil {
					return true
				}
			}
		}
	}
	// Last, since macOS needs another program for it.
	login, err := s.login()
	return err != nil || login == "" || isPowerShell(login)
}

// isPowerShell reports whether a client takes the program at path for
// PowerShell, by its name without the endings.
func isPowerShell(path string) bool {
	name, _, _ := strings.Cut(strings.ToLower(filepath.Base(path)), ".")
	return name == "pwsh" || name == "powershell"
}

// isShell reports whether a program is a shell that can be between the client
// and the hook.
func isShell(name string) bool {
	return slices.Contains([]string{"sh", "bash", "dash", "zsh", "ksh", "mksh", "ash", "busybox", "fish", "tcsh", "csh", "nu", "xonsh", "elvish"}, strings.TrimPrefix(filepath.Base(name), "-"))
}

// maxParents is how many shells can be between the client and the hook.
const maxParents = 6

// parentPaths returns the PATH that each process from the hook's parent up to
// the client was started with. process describes one. macOS does not show the
// environment of its own programs, such as /bin/sh, so the PATH of a shell can be
// missing. The one of the client may not be: an error then.
func parentPaths(process func(pid int) (name string, parent int, env []string, err error)) (paths []string, err error) {
	pid := os.Getppid()
	for range maxParents {
		name, parent, env, err := process(pid)
		if err != nil {
			return nil, err
		}
		for _, e := range env {
			if p, ok := strings.CutPrefix(e, "PATH="); ok {
				paths = append(paths, p)
			}
		}
		if !isShell(name) {
			if len(paths) == 0 {
				return nil, errors.New("the PATH of the agent is not known")
			}
			return paths, nil
		}
		pid = parent
	}
	return nil, errors.New("too many shells start the hook")
}
