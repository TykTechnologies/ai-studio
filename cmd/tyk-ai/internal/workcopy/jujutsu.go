package workcopy

import (
	"bufio"
	"compress/zlib"
	"context"
	"encoding/hex"
	"io"
	"path/filepath"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
)

// jujutsu finds a working copy of jj that keeps its commits in a git repository,
// which all have that are not a test. The revision is the change id of the working
// copy, which stays the same when the commit is rewritten.
func jujutsu(_ context.Context, root string) (address, revision string, ok bool) {
	dir := filepath.Join(root, ".jj")
	repo := filepath.Join(dir, "repo")
	if !isDir(dir) {
		return "", "", false
	}
	if !isDir(repo) { // that of another workspace
		to, err := readLine(repo)
		if err != nil {
			return "", "", false
		}
		if repo, ok = follow(dir, to); !ok {
			return "", "", false
		}
	}
	store := filepath.Join(repo, "store")
	target, err := readLine(filepath.Join(store, "git_target"))
	if err != nil {
		return "", "", true
	}
	path, ok := follow(store, target)
	if !ok {
		return "", "", true
	}
	if path, ok = gitDir(path); !ok {
		return "", "", true
	}
	common := gitCommon(path)
	return gitRemote(common, ""), changeID(common, workingCommit(dir, repo)), true
}

// The numbers of the fields that are read, from jj's local_working_copy.proto and
// simple_op_store.proto.
const (
	checkoutOperation = 2
	checkoutWorkspace = 3
	operationView     = 1
	viewWorkingCopies = 8 // a map
	mapKey, mapValue  = 1, 2
)

// workingCommit returns the hash of the working copy's commit.
func workingCommit(dir, repo string) string {
	raw, err := read(filepath.Join(dir, "working_copy", "checkout"))
	if err != nil {
		return ""
	}
	var operation, view []byte
	workspace := "default"
	eachField(raw, func(n protowire.Number, v []byte) {
		switch n {
		case checkoutOperation:
			operation = v
		case checkoutWorkspace:
			workspace = string(v)
		}
	})
	stored := func(kind string, id []byte) []byte {
		if len(id) == 0 {
			return nil
		}
		raw, _ := read(filepath.Join(repo, "op_store", kind, hex.EncodeToString(id)))
		return raw
	}
	eachField(stored("operations", operation), func(n protowire.Number, v []byte) {
		if n == operationView {
			view = v
		}
	})
	commit := ""
	eachField(stored("views", view), func(n protowire.Number, v []byte) {
		if n != viewWorkingCopies {
			return
		}
		var name, id []byte
		eachField(v, func(n protowire.Number, v []byte) {
			switch n {
			case mapKey:
				name = v
			case mapValue:
				id = v
			}
		})
		if string(name) == workspace {
			commit = hex.EncodeToString(id)
		}
	})
	return commit
}

// eachField calls fn for the fields of a protobuf message that are text, bytes or
// messages.
func eachField(raw []byte, fn func(protowire.Number, []byte)) {
	for len(raw) > 0 {
		number, kind, n := protowire.ConsumeTag(raw)
		if n < 0 {
			return
		}
		raw = raw[n:]
		if kind == protowire.BytesType {
			v, n := protowire.ConsumeBytes(raw)
			if n < 0 {
				return
			}
			fn(number, v)
			raw = raw[n:]
			continue
		}
		if n = protowire.ConsumeFieldValue(number, kind, raw); n < 0 {
			return
		}
		raw = raw[n:]
	}
}

// maxCommitHeader is the most that is read of a commit.
const maxCommitHeader = 1 << 20

// changeID returns the change id in the header of a commit, or the commit's hash
// if it has none, or is packed with others.
func changeID(gitDir, commit string) string {
	if !isHash(commit) {
		return ""
	}
	f, err := open(filepath.Join(gitDir, "objects", commit[:2], commit[2:]))
	if err != nil {
		return commit
	}
	defer f.Close()
	z, err := zlib.NewReader(f)
	if err != nil {
		return commit
	}
	defer z.Close()
	lines := bufio.NewScanner(io.LimitReader(z, maxCommitHeader))
	for lines.Scan() && lines.Text() != "" { // the message follows an empty line
		if id, ok := strings.CutPrefix(lines.Text(), "change-id "); ok && id != "" && isRevision(id) {
			return id
		}
	}
	return commit
}
