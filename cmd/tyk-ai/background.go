package main

import (
	"os"
	"os/exec"
)

// background starts this program again, without a terminal, so that it goes on
// when the agent has ended.
func background(args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, args...) // no standard input or output
	cmd.Dir = os.TempDir()            // it must not keep the project's folder in use
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
