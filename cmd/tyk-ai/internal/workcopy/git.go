package workcopy

import (
	"bufio"
	"context"
	"io"
	"path/filepath"
	"strings"
)

// maxPackedRefs is the most that is read of a file with all branches and tags.
const maxPackedRefs = 256 << 20

func git(ctx context.Context, root string) (address, revision string, ok bool) {
	dir, ok := gitDir(filepath.Join(root, ".git"))
	if !ok {
		return "", "", false
	}
	common := gitCommon(dir)
	head, branch := gitHead(ctx, dir, common)
	return gitRemote(common, branch), head, true
}

// gitDir returns the folder that path, a .git, is or names. That is another one
// for a linked working tree and a submodule.
func gitDir(path string) (string, bool) {
	if !isDir(path) {
		line, err := readLine(path)
		to, found := strings.CutPrefix(line, "gitdir: ")
		if err != nil || !found {
			return "", false
		}
		if path, found = follow(filepath.Dir(path), to); !found {
			return "", false
		}
	}
	_, err := readLine(filepath.Join(path, "HEAD"))
	return path, err == nil
}

// gitCommon returns the folder with what the working trees of a repository share.
func gitCommon(dir string) string {
	if to, err := readLine(filepath.Join(dir, "commondir")); err == nil {
		if common, ok := follow(dir, to); ok {
			return common
		}
	}
	return dir
}

// gitHead returns the commit that is checked out, "" before the first one, and the
// branch, "" for none.
func gitHead(ctx context.Context, dir, common string) (commit, branch string) {
	tables := isDir(filepath.Join(common, "reftable"))
	value, err := readState(dir, "HEAD")
	if tables {
		value, err = tableRef(ctx, filepath.Join(dir, "reftable"), "HEAD"), nil
	}
	for range 5 { // a name can stand for another one
		if err != nil || isHash(value) {
			break
		}
		name, isRef := strings.CutPrefix(value, "ref: ")
		if name = strings.TrimSpace(name); !isRef || !isRefName(name) {
			return "", branch
		}
		if b, ok := strings.CutPrefix(name, "refs/heads/"); ok {
			branch = b
		}
		if tables {
			value = tableRef(ctx, filepath.Join(common, "reftable"), name)
			continue
		}
		if value, err = readState(common, name); err != nil {
			value, err = packedRef(ctx, filepath.Join(common, "packed-refs"), name), nil
		}
	}
	if !isHash(value) {
		return "", branch
	}
	return value, branch
}

// isRefName reports whether name is that of a branch or the like, and no path
// that leads elsewhere.
func isRefName(name string) bool {
	if !strings.HasPrefix(name, "refs/") || strings.ContainsAny(name, "\\:\x00") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func packedRef(ctx context.Context, path, name string) string {
	f, err := open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	lines := bufio.NewScanner(io.LimitReader(f, maxPackedRefs))
	for lines.Scan() && ctx.Err() == nil {
		if hash, ref, _ := strings.Cut(lines.Text(), " "); ref == name {
			return hash
		}
	}
	return ""
}

// gitRemote returns the address that a repository was cloned from: that of its
// remote origin, or of the branch's remote, or of the only one.
func gitRemote(common, branch string) string {
	raw, err := read(filepath.Join(common, "config"))
	if err != nil {
		return ""
	}
	addresses, ofBranch, only := map[string]string{}, "", ""
	eachSetting(string(raw), func(section, name, key, value string) {
		switch {
		case section == "remote" && key == "url" && addresses[name] == "":
			addresses[name], only = value, name
		case section == "branch" && key == "remote" && name == branch:
			ofBranch = value
		}
	})
	if a := addresses["origin"]; a != "" {
		return a
	}
	if a := addresses[ofBranch]; a != "" {
		return a
	}
	if len(addresses) == 1 {
		return addresses[only]
	}
	return ""
}

// eachSetting calls fn for each setting of a git configuration, without the files
// that it includes. Section and key are in lower case, as git compares them.
func eachSetting(text string, fn func(section, name, key, value string)) {
	section, name := "", ""
	for text != "" {
		line := strings.TrimLeft(text, " \t\r\n")
		if line == "" {
			return
		}
		switch line[0] {
		case '#', ';':
			_, text, _ = strings.Cut(line, "\n")
			continue
		case '[':
			section, name, text = sectionHeader(line[1:])
			continue
		}
		end := strings.IndexAny(line, "=\n#;")
		if end < 0 {
			return
		}
		key := strings.ToLower(strings.TrimSpace(line[:end]))
		if line[end] != '=' {
			text = line[end:]
			continue // a key without a value
		}
		var value string
		value, text = settingValue(line[end+1:])
		fn(section, name, key, value)
	}
}

// sectionHeader reads what follows a "[", up to the "]".
func sectionHeader(text string) (section, name, rest string) {
	end := strings.IndexAny(text, "]\" \t\n")
	if end < 0 {
		return "", "", ""
	}
	section = strings.ToLower(text[:end])
	text = strings.TrimLeft(text[end:], " \t")
	if in, quoted := strings.CutPrefix(text, `"`); quoted {
		var b strings.Builder
		i := 0
		for ; i < len(in) && in[i] != '"' && in[i] != '\n'; i++ {
			if in[i] == '\\' && i+1 < len(in) {
				i++
			}
			b.WriteByte(in[i])
		}
		name, text = b.String(), in[min(i+1, len(in)):]
	}
	if after, ok := strings.CutPrefix(text, "]"); ok {
		return section, name, after
	}
	_, text, _ = strings.Cut(text, "\n") // not a header that git takes
	return "", "", text
}

// settingValue reads a value up to the end of its line.
func settingValue(text string) (value, rest string) {
	var b strings.Builder
	kept, quoted := 0, false // kept: up to the last character that is no space at the end
	i := 0
	for ; i < len(text) && text[i] != '\n'; i++ {
		c := text[i]
		switch {
		case c == '"':
			quoted = !quoted
			kept = b.Len()
			continue
		case c == '\\' && i+1 < len(text):
			i++
			switch c = text[i]; c {
			case '\n':
				continue
			case 'n':
				c = '\n'
			case 't':
				c = '\t'
			case 'b':
				c = '\b'
			}
			b.WriteByte(c)
			kept = b.Len()
			continue
		case !quoted && (c == '#' || c == ';'):
			_, rest, _ = strings.Cut(text[i:], "\n")
			return b.String()[:kept], rest
		case !quoted && (c == ' ' || c == '\t' || c == '\r'):
			if b.Len() > 0 {
				b.WriteByte(c)
			}
			continue
		}
		b.WriteByte(c)
		kept = b.Len()
	}
	return b.String()[:kept], text[i:]
}
