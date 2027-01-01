//go:build !windows

package workcopy

import "syscall"

const nonBlocking = syscall.O_NONBLOCK
