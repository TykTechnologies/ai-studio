package hook

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

func loginShell() (string, error) {
	uid := strconv.Itoa(os.Getuid())
	raw, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return "", err
	}
	if shell, ok := shellIn(string(raw), uid); ok {
		return shell, nil
	}
	// An account of a directory service.
	ctx, cancel := context.WithTimeout(context.Background(), Budget)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/getent", "passwd", uid).Output()
	if err != nil {
		return "", err
	}
	if shell, ok := shellIn(string(out), uid); ok {
		return shell, nil
	}
	return "", errors.New("the account is not known")
}

// shellIn is the shell of a user in the format of /etc/passwd.
func shellIn(passwd, uid string) (string, bool) {
	for line := range strings.Lines(passwd) {
		if f := strings.Split(strings.TrimSpace(line), ":"); len(f) == 7 && f[2] == uid {
			return f[6], true
		}
	}
	return "", false
}

func clientPaths() ([]string, error) {
	return parentPaths(func(pid int) (name string, parent int, env []string, err error) {
		dir := fmt.Sprintf("/proc/%d/", pid)
		stat, err := os.ReadFile(dir + "stat")
		if err != nil {
			return "", 0, nil, err
		}
		// "pid (name) state parent ...", and a name can have a ")".
		open, end := strings.IndexByte(string(stat), '('), strings.LastIndexByte(string(stat), ')')
		if open < 0 || end < open {
			return "", 0, nil, errors.New("unknown format of " + dir + "stat")
		}
		if f := strings.Fields(string(stat[end+1:])); len(f) > 1 {
			parent, err = strconv.Atoi(f[1])
		}
		if err != nil {
			return "", 0, nil, err
		}
		environ, err := os.ReadFile(dir + "environ")
		return string(stat[open+1 : end]), parent, strings.Split(string(environ), "\x00"), err
	})
}
