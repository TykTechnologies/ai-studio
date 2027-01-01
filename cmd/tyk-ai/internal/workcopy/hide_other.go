//go:build !windows

package workcopy

import "os/exec"

func hide(*exec.Cmd) {}
