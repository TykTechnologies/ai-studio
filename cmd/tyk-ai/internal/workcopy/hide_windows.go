package workcopy

import (
	"os/exec"
	"syscall"
)

// hide keeps a window from opening.
func hide(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
