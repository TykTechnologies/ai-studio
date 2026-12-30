package workcopy

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"

	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

const (
	secret = "s3cret"
	shop   = "https://github.com/acme/shop"
	hash   = "1e2334e44e824deffa65d3b89f99f2487561bb9e"
)

// checkouts unpacks the working copies of testdata/checkouts.sh. With
// TYK_AI_CHECKOUTS, they are those that the script made in that folder just now.
func checkouts(t *testing.T) string {
	t.Helper()
	if dir := os.Getenv("TYK_AI_CHECKOUTS"); dir != "" {
		return dir
	}
	dir := t.TempDir()
	f, err := os.Open("testdata/checkouts.tar.gz")
	require.NoError(t, err)
	defer f.Close()
	z, err := gzip.NewReader(f)
	require.NoError(t, err)
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err == io.EOF {
			return dir
		}
		require.NoError(t, err)
		path := filepath.Join(dir, filepath.FromSlash(h.Name))
		if h.Typeflag == tar.TypeDir {
			require.NoError(t, os.MkdirAll(path, 0o755))
			continue
		}
		if h.Typeflag != tar.TypeReg { // Mercurial's test for links
			continue
		}
		raw, err := io.ReadAll(r)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(path, raw, 0o600))
	}
}

func detected(t *testing.T, dir string) vcsref.Reference {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ref := Detect(ctx, dir)
	require.NoError(t, ctx.Err())
	assert.NotContains(t, ref.Repository+ref.Revision, secret)
	return ref
}

// What the real programs say about their working copies.
func TestDetect(t *testing.T) {
	dir := checkouts(t)
	raw, err := os.ReadFile(filepath.Join(dir, "want"))
	require.NoError(t, err)
	_, noSVN := exec.LookPath("svn")
	seen := map[string]bool{}
	for line := range strings.Lines(string(raw)) {
		w := strings.Split(strings.TrimSpace(line), "|")
		require.Len(t, w, 4)
		want := vcsref.Reference{Type: w[1], Repository: w[2], Revision: w[3]}
		if want.Type == vcsref.TypeSVN && noSVN != nil {
			want.Repository, want.Revision = "", ""
		}
		assert.Equal(t, want, detected(t, filepath.Join(dir, "work", filepath.FromSlash(w[0]))), w[0])
		seen[want.Type] = true
	}
	assert.Len(t, seen, 5)
}

// files makes a folder with files, by their paths.
func files(t *testing.T, content map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for path, text := range content {
		path = filepath.Join(dir, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	}
	return dir
}

func TestDetect_Remotes(t *testing.T) {
	for config, want := range map[string]string{
		"[remote \"origin\"]\n\turl = https://alice:s3cret@github.com/acme/shop.git\n":                         shop,
		"[Remote \"origin\"] URL=git@github.com:acme/shop.git":                                                 shop,
		"[remote \"origin\"]\nurl = \"https://github.com/acme/\\\nshop\" ; x\n":                                shop,
		"[remote \"origin\"]\n; url = a\nurl = https://github.com/acme/shop#x \r\n":                            shop,
		"[remote \"origin\"]\nmirror\nurl = " + shop + "\nurl = https://b/c\n":                                 shop,
		"[remote \"up\"]\nurl = " + shop:                                                                       shop,
		"[remote \"up\"]\nurl = https://b/c\n[remote \"origin\"]\nurl = " + shop:                               shop,
		"[remote \"a\"]\nurl = https://b/c\n[remote \"b\"]\nurl = " + shop:                                     "",
		"[remote \"a\"]\nurl = https://b/c\n[remote \"b\"]\nurl = " + shop + "\n[branch \"main\"]\nremote = b": shop,
		"[remote \"a\"]\nurl = https://b/c\n[remote \"b\"]\nurl = " + shop + "\n[branch \"next\"]\nremote = b": "",
		"[remote \"origin\"]\nurl = /home/alice/s3cret":                                                        "",
		"[remote \"origin\"]\nurl = https://alice:s3/cret@github.com/acme/shop":                                "",
		"[remote \"origin\"]\nurl = ext::sh -c s3cret":                                                         "",
		"[remote.origin]\nurl = " + shop:                                                                       "",
		"[remote \"origin\"\nurl = " + shop:                                                                    "",
		"[remote \"ori\\\"gin\"]\nurl = https://b/c\n[remote \"origin\"]\nurl = " + shop:                       shop,
		"[include]\npath = other\n":                                                                            "",
		"":                                                                                                     "", "[": "", "[remote \"": "", "[remote \"origin\"]\nurl = \"": "", "a = \\": "",
	} {
		dir := files(t, map[string]string{".git/HEAD": "ref: refs/heads/main\n", ".git/config": config, "other": "[remote \"origin\"]\nurl = https://b/c"})
		assert.Equal(t, vcsref.Reference{Type: "git", Repository: want}, detected(t, dir), config)
	}
}

// What a repository names is only read as what it should be: nothing of another
// file gets out, and nothing keeps the reader waiting.
func TestDetect_Untrusted(t *testing.T) {
	const found = "https://github.com/acme/shop"
	config := "[remote \"origin\"]\nurl = " + found
	for name, tc := range map[string]struct {
		files    map[string]string
		revision string
	}{
		"a branch":              {map[string]string{".git/refs/heads/a/b": hash + "\n", ".git/HEAD": "ref: refs/heads/a/b\n"}, hash},
		"a packed branch":       {map[string]string{".git/packed-refs": "# pack-refs\n" + hash + " refs/heads/a\n", ".git/HEAD": "ref: refs/heads/a\n"}, hash},
		"a name of a name":      {map[string]string{".git/refs/heads/a": "ref: refs/heads/b", ".git/refs/heads/b": hash, ".git/HEAD": "ref: refs/heads/a"}, hash},
		"a circle":              {map[string]string{".git/refs/heads/a": "ref: refs/heads/a", ".git/HEAD": "ref: refs/heads/a"}, ""},
		"a path":                {map[string]string{"key": hash, ".git/HEAD": "ref: refs/../../key"}, ""},
		"an absolute path":      {map[string]string{".git/HEAD": "ref: /etc/passwd"}, ""},
		"no hash":               {map[string]string{".git/refs/heads/a": "s3cret", ".git/HEAD": "ref: refs/heads/a"}, ""},
		"no hash, packed":       {map[string]string{".git/packed-refs": "s3cret refs/heads/a", ".git/HEAD": "ref: refs/heads/a"}, ""},
		"no hash as HEAD":       {map[string]string{".git/HEAD": "s3cret"}, ""},
		"a bad table":           {map[string]string{".git/HEAD": "ref: refs/heads/.invalid", ".git/reftable/tables.list": "a.ref\n", ".git/reftable/a.ref": "REFT\x01\x00\x10\x00" + strings.Repeat("\x00", 16) + "r\x00\x00\x40" + strings.Repeat("\xff", 40)}, ""},
		"a table in a folder":   {map[string]string{".git/HEAD": "ref: refs/heads/.invalid", ".git/reftable/tables.list": "../../a.ref\n", "a.ref": "REFT"}, ""},
		"a very large branch":   {map[string]string{".git/refs/heads/a": strings.Repeat("a", maxFile+1), ".git/HEAD": "ref: refs/heads/a"}, ""},
		"a common folder of it": {map[string]string{".git/HEAD": hash, ".git/commondir": "\x00"}, hash},
	} {
		if tc.files[".git/config"] == "" {
			tc.files[".git/config"] = config
		}
		assert.Equal(t, vcsref.Reference{Type: "git", Repository: found, Revision: tc.revision}, detected(t, files(t, tc.files)), name)
	}

	for name, f := range map[string]map[string]string{
		"no HEAD":            {".git/config": config},
		"nothing in it":      {".git": ""},
		"another file":       {".git": "gitdir: key", "key": "s3cret"},
		"nowhere":            {".git": "gitdir: ../../../nowhere"},
		"not even a pointer": {".git": "s3cret"},
		"a jj without repo":  {".jj/a": ""},
	} {
		assert.Equal(t, vcsref.Reference{Type: "unknown"}, detected(t, files(t, f)), name)
	}
	assert.Equal(t, "unknown", detected(t, "relative").Type)
	assert.Equal(t, "unknown", detected(t, filepath.Join(t.TempDir(), "gone")).Type)

	// Broken files of the others.
	for name, tc := range map[string]struct {
		files map[string]string
		want  vcsref.Reference
	}{
		"hg":               {map[string]string{".hg/dirstate": "short", ".hg/hgrc": "[paths]\ndefault=/s3cret\n"}, vcsref.Reference{Type: "hg"}},
		"hg, shared":       {map[string]string{".hg/sharedpath": "../a", "a/hgrc": "[paths]\ndefault = " + found}, vcsref.Reference{Type: "hg", Repository: found}},
		"hg, other paths":  {map[string]string{".hg/hgrc": "[paths]\ndefault-push = https://b/c\n"}, vcsref.Reference{Type: "hg"}},
		"jj":               {map[string]string{".jj/repo/store/type": "Simple"}, vcsref.Reference{Type: "jj"}},
		"jj, broken state": {map[string]string{".jj/repo/store/git_target": "git", ".jj/repo/store/git/HEAD": "x", ".jj/repo/store/git/config": config, ".jj/working_copy/checkout": "\x12\xff\xff"}, vcsref.Reference{Type: "jj", Repository: found}},
	} {
		assert.Equal(t, tc.want, detected(t, files(t, tc.files)), name)
	}
}

// A working copy cannot have a program of its own run, or a file that never ends
// read.
func TestDetect_NoProgramOfTheRepository(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	theirs := func(path string) string {
		t.Helper()
		path = filepath.Join(home, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\ntouch "+home+"/ran\n"), 0o755))
		return filepath.Dir(path)
	}
	outside := func(program string) string {
		t.Helper()
		dir := t.TempDir()
		require.NoError(t, os.Symlink(program, filepath.Join(dir, "svn")))
		return dir
	}
	folder := func(path string) string {
		t.Helper()
		path = filepath.Join(home, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(path, 0o755))
		return path
	}
	dir := folder("src/shop")
	folder("src/shop/.svn")
	bin := theirs("src/shop/bin/svn")
	refused := func(dir string, paths ...string) {
		t.Helper()
		for _, path := range paths {
			t.Setenv("PATH", path)
			assert.Equal(t, vcsref.Reference{Type: "svn"}, detected(t, dir), path)
		}
		assert.NoFileExists(t, filepath.Join(home, "ran"))
	}
	refused(dir, bin, "bin", ".", outside(filepath.Join(bin, "svn")))

	// Nor is one of a project around the working copy, with git or with nothing.
	folder("src/web/.git")
	inner := folder("src/web/a/sub")
	folder("src/web/a/sub/.svn")
	bin = theirs("src/web/node_modules/.bin/svn")
	refused(inner, bin, outside(filepath.Join(bin, "svn")))
	inner = folder("src/unpacked/sub")
	folder("src/unpacked/sub/.svn")
	refused(inner, theirs("src/unpacked/bin/svn"))

	// One in the user's home is the user's, if that is no working copy.
	bin = folder("bin")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "svn"), []byte("#!/bin/sh\necho '<info><entry revision=\"7\"/></info>'\n"), 0o755))
	t.Setenv("PATH", bin)
	assert.Equal(t, vcsref.Reference{Type: "svn", Revision: "7"}, detected(t, dir))
	folder(".git")
	refused(dir, bin)

	// One that is installed is asked, and stopped when it takes too long.
	program := filepath.Join(t.TempDir(), "svn")
	t.Setenv("HOME", filepath.Dir(filepath.Dir(program))) // the test's folders have one above them
	dir = files(t, map[string]string{".svn/wc.db": ""})
	t.Setenv("PATH", filepath.Dir(program))
	answer := func(script string) { require.NoError(t, os.WriteFile(program, []byte("#!/bin/sh\n"+script), 0o755)) }
	answer(`echo '<info><entry revision="7"><repository><root>svn://alice:s3cret@svn.example.com/shop</root></repository></entry></info>'`)
	assert.Equal(t, vcsref.Reference{Type: "svn", Repository: "svn://svn.example.com/shop", Revision: "7"}, detected(t, dir))
	answer("echo s3cret; exit 1")
	assert.Equal(t, vcsref.Reference{Type: "svn"}, detected(t, dir))
	answer("exec /bin/sleep 60")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	assert.Empty(t, Detect(ctx, dir).Repository)
	assert.Less(t, time.Since(start), 5*time.Second)
}

// Some secrets look like a revision. No file that a link leads to is read as one.
func TestDetect_LinkedSecret(t *testing.T) {
	home := t.TempDir()
	token := filepath.Join(home, "keys", "main")
	require.NoError(t, os.MkdirAll(filepath.Dir(token), 0o755))
	link := func(dir, path, to string) {
		t.Helper()
		path = filepath.Join(dir, filepath.FromSlash(path))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		if err := os.Symlink(to, path); err != nil {
			t.Skip("no links here: ", err)
		}
	}
	none := func(name, vcs, secret string, files map[string]string, path, to string) {
		t.Helper()
		require.NoError(t, os.WriteFile(token, []byte(secret), 0o600))
		dir := t.TempDir()
		for file, text := range files {
			file = filepath.Join(dir, filepath.FromSlash(file))
			require.NoError(t, os.MkdirAll(filepath.Dir(file), 0o755))
			require.NoError(t, os.WriteFile(file, []byte(text), 0o600))
		}
		link(dir, path, to)
		assert.Equal(t, vcsref.Reference{Type: vcs}, detected(t, dir), name)
	}
	const text = "made-up.secretabcdefghijklmnopqrstuvwxyz"
	none("hg", "hg", text, map[string]string{".hg/hgrc": ""}, ".hg/dirstate", token)
	none("hg, newer format", "hg", "dirstate-v2\n"+text, map[string]string{".hg/hgrc": ""}, ".hg/dirstate", token)
	head := map[string]string{".git/HEAD": "ref: refs/heads/main"}
	none("git, HEAD", "git", hash, map[string]string{".git/config": ""}, ".git/HEAD", token)
	none("git, a branch", "git", hash, head, ".git/refs/heads/main", token)
	none("git, the folder of a branch", "git", hash, head, ".git/refs/heads", filepath.Dir(token))
	none("git, a common folder", "git", hash, map[string]string{".git/HEAD": "ref: refs/heads/main", ".git/commondir": "c"}, ".git/c/refs/heads", filepath.Dir(token))
}

// The cases are the ones of toolrule, so that both agree.
func TestOnDrive(t *testing.T) {
	raw, err := os.ReadFile("../../../../pkg/agentpolicy/toolrule/testdata/windows_paths.json")
	require.NoError(t, err)
	var places map[string][]string
	require.NoError(t, json.Unmarshal(raw, &places))
	for _, place := range []string{"on_drive", "on_share", "relative", "partly", "elsewhere"} {
		require.NotEmpty(t, places[place], place)
	}
	for place, paths := range places {
		for _, p := range paths {
			for _, form := range []string{p, strings.ReplaceAll(p, `\`, "/")} {
				if p != "" { // follow refuses it
					assert.Equal(t, place == "on_drive" || place == "relative", onDrive(`C:\w`, form), "%s %q", place, form)
				}
				assert.Equal(t, place == "on_drive", onDrive(form, "a"), "%s %q", place, form)
				assert.Equal(t, place == "on_drive", onDrive(form, ""), "%s %q", place, form)
				if runtime.GOOS == "windows" && place != "on_drive" {
					assert.Equal(t, vcsref.Reference{Type: vcsref.TypeUnknown}, Detect(t.Context(), form), "%q", form)
					_, ok := follow(`C:\w`, form)
					assert.Equal(t, place == "relative", ok, "%q", form)
				}
			}
		}
	}
}

func FuzzDetect(f *testing.F) {
	f.Add("[remote \"a\"]\nurl = b\\\nc", []byte("REFT"), []byte{0x12, 1, 2})
	f.Fuzz(func(_ *testing.T, config string, table, message []byte) {
		eachSetting(config, func(_, _, _, _ string) {})
		findRef(table, "refs/heads/main")
		eachField(message, func(protowire.Number, []byte) {})
	})
}
