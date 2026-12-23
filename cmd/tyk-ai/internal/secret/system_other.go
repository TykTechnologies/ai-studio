//go:build !darwin && !windows

package secret

import "os/exec"

// System is the operating system's store, nil when there is none.
func System() Store {
	bin, err := exec.LookPath("secret-tool")
	if err != nil {
		return nil
	}
	return NewSecretTool(bin)
}
