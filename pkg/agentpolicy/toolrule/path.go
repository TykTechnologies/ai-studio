package toolrule

import (
	"path"
	"slices"
	"strings"
)

// base is what a path pattern starts from.
type base int

const (
	anywhere base = iota // it starts with **
	fromRoot
	fromHome
	fromCwd
)

// pathPattern is a path pattern in segments, without its base.
type pathPattern struct {
	base  base
	drive string // of a Windows path, such as "C:"
	// segments has nil for **. lower is the same in lower case.
	segments, lower []glob
}

func newPathPattern(pattern string) pathPattern {
	var p pathPattern
	switch {
	case strings.HasPrefix(pattern, "/"):
		p.base, pattern = fromRoot, pattern[1:]
	case hasDrive(pattern):
		p.base, p.drive, pattern = fromRoot, strings.ToUpper(pattern[:2]), strings.TrimPrefix(pattern[2:], "/")
	case pattern == "~" || strings.HasPrefix(pattern, "~/"):
		p.base, pattern = fromHome, strings.TrimPrefix(pattern[1:], "/")
	case pattern != "**" && !strings.HasPrefix(pattern, "**/"):
		p.base = fromCwd
	}
	for _, s := range split(pattern) {
		if s == "**" {
			p.segments, p.lower = append(p.segments, nil), append(p.lower, nil)
			continue
		}
		p.segments, p.lower = append(p.segments, newGlob(s)), append(p.lower, newGlob(strings.ToLower(s)))
	}
	return p
}

func hasDrive(p string) bool {
	return len(p) >= 2 && p[1] == ':' && (p[0]|0x20) >= 'a' && (p[0]|0x20) <= 'z' && (len(p) == 2 || p[2] == '/')
}

func split(p string) []string {
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// location is a clean path in segments.
type location struct {
	// abs is false for a path whose directory is not known.
	abs bool
	// drive of a Windows path is "C:", or the server and share, or "//?" for
	// a device.
	drive    string
	segments []string
	// unsure: it can also be another path. A rule that restricts and does not
	// match it is then a gap, and nothing allows it.
	unsure bool
}

// unknownDevice is the drive of a path such as \\?\GLOBALROOT\x or \\.\pipe\x.
// What it leads to is not known, so nothing allows it. Any other path whose
// place is not known has it too.
const unknownDevice = "//?"

// unknownDrive is the drive of a Windows path that starts with a slash, if the
// current directory is not known.
const unknownDrive = "?"

// remote is a path on a share, or on a device that has no drive's name. It can
// be a file that also has a path on a drive.
func (l location) remote() bool { return strings.HasPrefix(l.drive, "//") }

func (l location) equal(o location) bool {
	return l.abs == o.abs && l.drive == o.drive && l.unsure == o.unsure && slices.Equal(l.segments, o.segments)
}

func (l location) lower() location {
	out := l
	out.segments = make([]string, len(l.segments))
	for i, s := range l.segments {
		out.segments[i] = strings.ToLower(s)
	}
	return out
}

// file is a call of a file tool.
type file struct {
	// paths are the file with and without symbolic links, as far as known.
	paths []places
	// lower are the same in lower case where the system usually ignores case.
	// A rule that restricts then does so too.
	lower []places
	// crossed are for a rule that restricts and starts from the home or the
	// working directory, if links change one of those: the path as named from the
	// directories without links, and the other way round. In lower case like lower.
	crossed []places
	left    *work
}

// places are a path and the directories that patterns start from.
type places struct {
	path, cwd, home location
	// share is the path on a share with the names of the server and the share.
	share []string
}

// unsure reports whether the path, or the directory that a pattern with this
// base starts from, can also be another one.
func (p places) unsure(b base) bool {
	return p.path.unsure || b == fromHome && p.home.unsure || b == fromCwd && p.cwd.unsure
}

func (p places) lower() places {
	out := places{path: p.path.lower(), cwd: p.cwd.lower(), home: p.home.lower()}
	if out.path.remote() {
		out.share = append(split(strings.ToLower(out.path.drive[2:])), out.path.segments...)
	}
	return out
}

func newFile(c Call, left *work) subject {
	windows := c.OS == "windows"
	f := file{left: left}
	home := locate(c.Home, location{}, location{}, windows)
	cwd := locate(c.Cwd, location{}, home, windows)
	if !cwd.abs {
		cwd = location{} // relative paths still start there
	}
	linked := places{cwd: cwd, home: home}
	if c.ResolvedCwd != "" {
		linked.cwd = resolved(c.ResolvedCwd, windows)
	}
	if c.ResolvedHome != "" {
		linked.home = resolved(c.ResolvedHome, windows)
	}
	cross := !linked.cwd.equal(cwd) || !linked.home.equal(home)
	ignoresCase := windows || c.OS == "darwin"
	for i, p := range []string{c.Path, c.ResolvedPath} {
		if p == "" {
			continue
		}
		path := locate(p, cwd, home, windows)
		at := places{path: path, cwd: cwd, home: home}
		other := places{path: path, cwd: linked.cwd, home: linked.home}
		if i == 1 {
			at, other = other, at
		}
		f.paths = append(f.paths, at)
		if ignoresCase {
			f.lower, other = append(f.lower, at.lower()), other.lower()
		}
		if cross {
			f.crossed = append(f.crossed, other)
		}
	}
	return f
}

// resolved is a directory without links. One that is not known is not even the
// one that a relative path starts from.
func resolved(dir string, windows bool) location {
	if l := locate(dir, location{}, location{}, windows); l.abs {
		return l
	}
	return location{drive: unknownDevice}
}

// cutDevice cuts what starts a path of a Windows device.
func cutDevice(p string) (string, bool) {
	for _, start := range []string{"//?/", "//./", "/??/"} {
		if rest, ok := strings.CutPrefix(p, start); ok {
			return rest, true
		}
	}
	return p, false
}

// locate makes p absolute and clean.
func locate(p string, cwd, home location, windows bool) location {
	var out location
	if len(p) > maxLength {
		return location{drive: unknownDevice}
	}
	if windows {
		out.unsure = p != "" && PlaceOnWindows(p) == Elsewhere
		p = strings.ReplaceAll(p, `\`, "/")
		if device, ok := cutDevice(p); ok {
			p = device
			switch {
			case len(p) >= 2 && hasDrive(p[:2]):
			case len(p) >= 4 && strings.EqualFold(p[:4], "UNC/"):
				p = "//" + p[4:]
			default:
				out.drive, p = unknownDevice, "/"+p
			}
		}
		if out.drive != "" {
			// It has its root.
		} else if strings.HasPrefix(p, "//") {
			server, rest, _ := strings.Cut(strings.TrimLeft(p, "/"), "/")
			share, rest, _ := strings.Cut(rest, "/")
			out.drive, p = "//"+strings.ToUpper(server+"/"+share), "/"+rest
		} else if len(p) >= 2 && p[1] == ':' && hasDrive(p[:2]) {
			out.drive, p = strings.ToUpper(p[:2]), p[2:]
			if !strings.HasPrefix(p, "/") && out.drive != cwd.drive {
				// It starts in the current directory of that drive.
				cwd = location{drive: unknownDevice}
			}
		}
	}
	var from location
	switch {
	case p == "" && out.drive == "":
		return out
	case strings.HasPrefix(p, "/"):
		from.abs, from.drive = true, out.drive
		if out.drive == "" {
			from.drive, from.unsure = cwd.drive, cwd.unsure
			if windows && from.drive == "" {
				from.drive = unknownDrive
			}
		}
	case out.drive == "" && (p == "~" || strings.HasPrefix(p, "~/")): // after a drive, it is a name
		from, p = home, p[1:]
		if !home.abs {
			from = location{drive: unknownDevice}
		}
	default:
		from = cwd
	}
	segments := split(p)
	unknown := false
	if windows {
		// Windows ignores dots and spaces at the end of a name, and what
		// follows a colon is a stream of the same file.
		for i, s := range segments {
			name, _, stream := strings.Cut(s, ":")
			if dots := name == "." || name == ".."; dots {
				unknown = unknown || stream
			} else {
				name = strings.TrimRight(name, " .")
				// Nothing is left of ".. ", which may lead up.
				unknown = unknown || name == "" && s != ""
			}
			segments[i] = name
		}
	}
	out.abs, out.drive, out.unsure = from.abs, from.drive, out.unsure || from.unsure
	joined := strings.Join(append(append([]string{}, from.segments...), segments...), "/")
	if out.abs {
		joined = "/" + joined
	}
	if clean := path.Clean(joined); clean != "." {
		out.segments = split(strings.TrimPrefix(clean, "/"))
	}
	if unknown || !out.abs && len(out.segments) > 0 && out.segments[0] == ".." {
		out.abs, out.drive = false, unknownDevice
	}
	return out
}

func (f file) restricted(r *rule) (match bool, why gap) {
	known := len(f.paths) > 0
	paths, segments := f.paths, r.path.segments
	if f.lower != nil {
		paths, segments = f.lower, r.path.lower
	}
	for _, p := range paths {
		m, k := r.path.match(p, segments, f.left)
		if !m && r.path.base == anywhere && p.path.remote() && p.path.drive != unknownDevice {
			// A rule can also name the server and the share.
			var ok bool
			m, ok = matchSegments(segments, p.share, f.left)
			k = k && ok
		}
		if m {
			return true, 0
		}
		known = known && k && !p.unsure(r.path.base)
	}
	if r.path.base == fromHome || r.path.base == fromCwd {
		for _, p := range f.crossed {
			m, k := r.path.match(p, segments, f.left)
			if m {
				return true, 0
			}
			known = known && k && !p.unsure(r.path.base)
		}
	}
	switch {
	case !f.left.take(0):
		return false, workLimit
	case !known:
		return false, notEvaluable
	}
	return false, 0
}

func (f file) parts() int { return len(f.paths) }

func (f file) allowed(part int, r *rule) (match bool, why gap) {
	match, known := r.path.match(f.paths[part], r.path.segments, f.left)
	at := f.paths[part]
	return match && known && at.path.drive != unknownDevice && !at.unsure(r.path.base), 0
}

// match compares a path with the pattern, whose segments are given in the
// path's case. known is false if a directory that it takes is not, or if left
// is not enough.
func (p pathPattern) match(at places, segments []glob, left *work) (match, known bool) {
	rest := at.path.segments
	switch p.base {
	case anywhere:
		// What comes before an unknown directory could still match.
		match, known = matchSegments(segments, rest, left)
		return match, match || known && at.path.abs && at.path.drive != unknownDevice
	case fromRoot:
		if !at.path.abs {
			return false, false
		}
		if at.path.remote() {
			return false, false
		}
		if p.drive != "" && p.drive != at.path.drive {
			return false, at.path.drive != unknownDrive
		}
	default:
		dir := at.cwd
		if p.base == fromHome {
			dir = at.home
		} else if !at.path.abs && !dir.abs && !at.path.remote() {
			break // both start in the same directory
		}
		if !at.path.abs || !dir.abs {
			return false, false
		}
		if dir.drive != at.path.drive && (dir.remote() || at.path.remote() || dir.drive == unknownDrive || at.path.drive == unknownDrive) {
			return false, false
		}
		if dir.drive != at.path.drive || len(rest) < len(dir.segments) {
			return false, true
		}
		if !left.take(len(dir.segments)) {
			return false, false
		}
		for i, s := range dir.segments {
			if rest[i] != s {
				return false, true
			}
		}
		rest = rest[len(dir.segments):]
	}
	return matchSegments(segments, rest, left)
}

// matchSegments compares them one by one. ok is false if left is not enough.
func matchSegments(pattern []glob, segments []string, left *work) (match, ok bool) {
	// After the last **, which matched up to retry.
	star, retry := -1, 0
	p, s := 0, 0
	for s < len(segments) {
		one := false
		if p < len(pattern) && pattern[p] != nil {
			if one, ok = left.match(pattern[p], segments[s]); !ok {
				return false, false
			}
		}
		switch {
		case p < len(pattern) && pattern[p] == nil:
			star, retry = p, s
			p++
		case one:
			p++
			s++
		case star >= 0:
			retry++
			p, s = star+1, retry
		default:
			return false, true
		}
	}
	for p < len(pattern) && pattern[p] == nil {
		p++
	}
	return p == len(pattern), true
}
