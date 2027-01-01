//go:build !linux && !darwin

package hook

import "errors"

var errNotHere = errors.New("not known on this system")

func loginShell() (string, error) { return "", errNotHere }

func clientPaths() ([]string, error) { return nil, errNotHere }
