package hook

import (
	"context"
	"encoding/binary"
	"errors"
	"os/exec"
	"os/user"
	"strings"

	"golang.org/x/sys/unix"
)

func loginShell() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), Budget)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/dscl", "/Search", "-read", "/Users/"+u.Username, "UserShell").Output()
	if err != nil {
		return "", err
	}
	shell, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "UserShell:")
	if !ok || strings.Contains(shell, "\n") {
		return "", errors.New("the shell of the account is not known")
	}
	return strings.TrimSpace(shell), nil
}

func clientPaths() ([]string, error) {
	return parentPaths(func(pid int) (name string, parent int, env []string, err error) {
		info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
		if err != nil {
			return "", 0, nil, err
		}
		raw, err := unix.SysctlRaw("kern.procargs2", pid)
		if err != nil {
			return "", 0, nil, err
		}
		program, env, err := processArgs(raw)
		return program, int(info.Eproc.Ppid), env, err
	})
}

// processArgs reads the answer of kern.procargs2: the number of arguments, the
// path of the program, zeros, the arguments and the environment.
func processArgs(raw []byte) (program string, env []string, err error) {
	bad := errors.New("unknown format of kern.procargs2")
	if len(raw) < 4 {
		return "", nil, bad
	}
	args := int(binary.NativeEndian.Uint32(raw))
	program, rest, ok := strings.Cut(string(raw[4:]), "\x00")
	if !ok {
		return "", nil, bad
	}
	all := strings.Split(strings.TrimLeft(rest, "\x00"), "\x00")
	if args < 0 || args > len(all) {
		return "", nil, bad
	}
	return program, all[args:], nil
}
