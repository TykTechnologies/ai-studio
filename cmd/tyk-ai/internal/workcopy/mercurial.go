package workcopy

import (
	"context"
	"encoding/hex"
	"io"
	"path/filepath"
	"strings"
)

func mercurial(_ context.Context, root string) (address, revision string, ok bool) {
	dir := filepath.Join(root, ".hg")
	if !isDir(dir) {
		return "", "", false
	}
	address = hgDefault(dir)
	if address == "" { // hg share: the settings can be those of the shared repository
		if to, err := readLine(filepath.Join(dir, "sharedpath")); err == nil {
			if shared, ok := follow(dir, to); ok {
				address = hgDefault(shared)
			}
		}
	}
	return address, hgParent(dir), true
}

// hgDefault returns the path "default" of a repository's settings, without the
// files that they include.
func hgDefault(dir string) string {
	raw, err := read(filepath.Join(dir, "hgrc"))
	if err != nil {
		return ""
	}
	section, address := "", ""
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimRight(line, " \t\r\n")
		if name, ok := strings.CutPrefix(line, "["); ok {
			section, _, _ = strings.Cut(name, "]")
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if ok && section == "paths" && strings.TrimRight(key, " \t") == "default" {
			address = strings.TrimSpace(value)
		}
	}
	return address
}

// hgParent returns the hash of the commit that is checked out, "" before the first
// one. It is the first thing in the dirstate, in the newer format after a mark.
func hgParent(dir string) string {
	f, err := openState(dir, "dirstate")
	if err != nil {
		return ""
	}
	defer f.Close()
	const mark, size = "dirstate-v2\n", 20
	start := make([]byte, len(mark)+size)
	n, _ := io.ReadFull(f, start)
	start = start[:n]
	if rest, ok := strings.CutPrefix(string(start), mark); ok {
		start = []byte(rest)
	}
	if len(start) < size {
		return ""
	}
	hash := hex.EncodeToString(start[:size])
	if strings.Trim(hash, "0") == "" {
		return ""
	}
	return hash
}
