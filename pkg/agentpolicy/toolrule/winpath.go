package toolrule

import (
	"slices"
	"strings"
)

// WindowsPlace says where a path of Windows starts.
type WindowsPlace int

const (
	// Elsewhere is every path that is not clearly one of the others, such as a
	// device. Opening it can connect to a server.
	Elsewhere WindowsPlace = iota
	// OnDrive is an absolute path on a drive, which it cannot leave but by a link
	// or if the drive itself is a share.
	OnDrive
	// OnShare names a server and a share. Opening it signs in to the server.
	OnShare
	// Relative starts in the current directory, and can lead up from there.
	Relative
	// Partly says only a drive or only that it starts at the root, or it has a
	// colon, so that it may not be relative.
	Partly
)

// PlaceOnWindows tells it from the text alone, on every system. Only a path that
// is OnDrive, or Relative and joined to one, may be opened to look at it.
func PlaceOnWindows(p string) WindowsPlace {
	literal := strings.HasPrefix(p, `\\?\`) // Windows takes the rest as it is
	slashed := strings.ReplaceAll(p, `\`, "/")
	if p == "" || strings.ContainsRune(p, 0) {
		return Elsewhere
	}
	if rest, ok := cutDevice(slashed); ok {
		if literal && strings.Contains(p, "/") || strings.HasPrefix(slashed, "/?") {
			return Elsewhere
		}
		// Here, a way up can take away the drive or the server too.
		names := strings.Split(rest, "/")
		if slices.ContainsFunc(names, onlyDots) {
			return Elsewhere
		}
		switch {
		case len(names) > 1 && len(names[0]) == 2 && hasDrive(names[0]):
			return onDrive(names[1:])
		case len(names) > 2 && strings.EqualFold(names[0], "UNC") && isShare(names[1:]):
			return OnShare
		}
		return Elsewhere
	}
	switch {
	case strings.HasPrefix(slashed, "//"):
		if isShare(strings.Split(slashed[2:], "/")) {
			return OnShare
		}
		return Elsewhere
	case strings.HasPrefix(slashed, "/"):
		return Partly
	case hasDrive(slashed) && len(slashed) > 2:
		return onDrive(strings.Split(slashed[3:], "/"))
	case strings.Contains(slashed, ":"):
		return Partly
	case slices.ContainsFunc(strings.Split(slashed, "/"), isDevice):
		return Elsewhere
	}
	return Relative
}

func onDrive(names []string) WindowsPlace {
	if slices.ContainsFunc(names, isDevice) {
		return Elsewhere
	}
	return OnDrive
}

// isShare reports whether names start with a server and a share.
func isShare(names []string) bool {
	return len(names) > 1 && !slices.ContainsFunc(names[:2], func(s string) bool { return onlyDots(s) || strings.ContainsAny(s, "?*:") || s == "" })
}

// onlyDots reports whether a name is "." or "..", or could be read as one.
func onlyDots(name string) bool { return name != "" && strings.Trim(name, ". ") == "" }

// isDevice reports whether some versions of Windows take a name in any
// directory for a device, such as NUL or LPT1.txt.
func isDevice(name string) bool {
	if i := strings.IndexAny(name, ".:"); i >= 0 {
		name = name[:i]
	}
	name = strings.ToUpper(strings.TrimRight(name, " "))
	if port, ok := strings.CutPrefix(name, "COM"); ok {
		return slices.Contains(ports, port)
	} else if port, ok := strings.CutPrefix(name, "LPT"); ok {
		return slices.Contains(ports, port)
	}
	return slices.Contains([]string{"CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$"}, name)
}

var ports = strings.Split("0123456789¹²³", "")
