package userdir

import (
	"errors"

	"golang.org/x/sys/windows"
)

// busy reports whether err is Windows refusing a file that another process has
// open or is replacing right now.
func busy(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}
