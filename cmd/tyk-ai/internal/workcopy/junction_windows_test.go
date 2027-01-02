package workcopy

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/links"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

// junction makes one at path, which needs no right.
func junction(t *testing.T, path, to string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	out, err := exec.Command("cmd", "/c", "mklink", "/J", path, to).CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Cleanup(func() { _ = exec.Command("cmd", "/c", "rmdir", path).Run() }) // before its folder
	names, err := os.ReadDir(path)
	require.NoError(t, err)
	require.NotEmpty(t, names, "it leads somewhere")
}

// A working copy is the same through a junction.
func TestDetect_ThroughJunction(t *testing.T) {
	const config = "[remote \"origin\"]\nurl = https://git.example.com/acme/shop\n"
	want := vcsref.Reference{Type: "git", Repository: "https://git.example.com/acme/shop", Revision: hash}
	dir := files(t, map[string]string{
		"shared/net/.git/HEAD": "ref: refs/heads/main", "shared/net/.git/refs/heads/main": hash, "shared/net/.git/config": config,
		"shared/net/.git/worktrees/w/HEAD": hash, "shared/net/.git/worktrees/w/commondir": "../..", "shared/net/src/a.txt": "a",
		"shared/hg/.hg/hgrc": "[paths]\ndefault = https://git.example.com/acme/shop\n", "shared/hg/.hg/dirstate": "aaaaaaaaaaaaaaaaaaaa",
		"tree/a.txt": "a",
	})
	at := func(path string) string { return filepath.Join(dir, filepath.FromSlash(path)) }
	junction(t, at("links/jun"), at("shared/net"))
	junction(t, at("links/par"), at("shared"))
	junction(t, at("links/sub"), at("shared/net/src"))
	junction(t, at("links/two"), at("links/par"))
	for _, path := range []string{"shared/net", "links/jun", "links/par/net", "links/par/net/src", "links/sub", "links/two/net", "links/two/net/src"} {
		assert.Equal(t, want, detected(t, at(path)), path)
	}
	hg := detected(t, at("links/par/hg"))
	assert.Equal(t, detected(t, at("shared/hg")), hg)
	assert.NotEmpty(t, hg.Revision)

	// A linked working tree names its repository through one.
	require.NoError(t, os.WriteFile(at("tree/.git"), []byte("gitdir: "+filepath.ToSlash(at("links/par/net/.git/worktrees/w"))), 0o600))
	assert.Equal(t, want, detected(t, at("tree")))

	// One that leads to itself, or nowhere.
	junction(t, at("links/gone"), at("tree"))
	require.NoError(t, os.Rename(at("tree"), at("moved")))
	assert.Equal(t, vcsref.Reference{Type: vcsref.TypeUnknown}, detected(t, at("links/gone")))
	require.NoError(t, os.Mkdir(at("tree"), 0o755))
	require.NoError(t, os.WriteFile(at("tree/a.txt"), nil, 0o600))
	require.NoError(t, os.Remove(at("links/gone")))
	junction(t, at("links/loop"), at("tree"))
	require.NoError(t, os.RemoveAll(at("tree")))
	require.NoError(t, exec.Command("cmd", "/c", "mklink", "/J", at("tree"), at("links/loop")).Run())
	t.Cleanup(func() { _ = exec.Command("cmd", "/c", "rmdir", at("tree")).Run() })
	assert.Equal(t, vcsref.Reference{Type: vcsref.TypeUnknown}, detected(t, at("links/loop/x")))
	_, err := withoutLinks(at("links/loop/x"))
	assert.ErrorIs(t, err, links.ErrLink)
	_, ok := follow(dir, "links/loop/x")
	assert.False(t, ok)
}

// The cases of TestDetect_LinkedSecret that a junction can make.
func TestDetect_LinkedSecret_Junction(t *testing.T) {
	const text = "abcdefghijklmnopqrstuvwxyz"
	head := map[string]string{".git/HEAD": "ref: refs/heads/main"}
	for name, c := range map[string]struct {
		vcs, secret string
		files       map[string]string
		path, to    string
	}{
		"a branch's folder":             {"git", hash, head, ".git/refs/heads", "keys"},
		"with the same names":           {"git", hash, head, ".git/refs", "refs"},
		"a common folder":               {"git", hash, map[string]string{".git/HEAD": "ref: refs/heads/main", ".git/commondir": "c"}, ".git/c/refs/heads", "keys"},
		"a folder in the branch's name": {"git", hash, map[string]string{".git/HEAD": "ref: refs/heads/heads/main", ".git/refs/heads/x": ""}, ".git/refs/heads/heads", "refs/heads"},
		"git's folder":                  {"git", hash, nil, ".git", "keys"},
		"Mercurial's folder":            {"hg", text, nil, ".hg", "keys"},
	} {
		for _, through := range []bool{false, true} {
			outside := files(t, map[string]string{"keys/main": c.secret, "keys/HEAD": c.secret, "keys/dirstate": c.secret, "refs/heads/main": c.secret})
			dir := files(t, c.files)
			junction(t, filepath.Join(dir, filepath.FromSlash(c.path)), filepath.Join(outside, filepath.FromSlash(c.to)))
			if through {
				link := filepath.Join(t.TempDir(), "link")
				junction(t, link, dir)
				dir = link
			}
			assert.Equal(t, vcsref.Reference{Type: c.vcs}, detected(t, dir), "%s, %v", name, through)
		}
	}
}

// A link to a share is not followed: opening it signs in to its server.
func TestRealPath_Share(t *testing.T) {
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(`\\server.invalid\share\shop`, link); err != nil {
		t.Skip("no links here: ", err)
	}
	for _, path := range []string{link, filepath.Join(link, "src")} {
		_, err := realPath(path)
		assert.ErrorIs(t, err, links.ErrOffDrive, "refused by its name alone")
		_, ok := follow(filepath.Dir(link), path)
		assert.False(t, ok)
		assert.Equal(t, vcsref.Reference{Type: vcsref.TypeUnknown}, detected(t, path))
	}
}

// A file or folder of the repository that is a link to a share is not opened.
func TestDetect_LinkToShare(t *testing.T) {
	const config = "[remote \"origin\"]\nurl = https://git.example.com/acme/shop\n"
	out := files(t, map[string]string{
		"git/HEAD": hash, "git/config": config, "hg/hgrc": "[paths]\ndefault = https://git.example.com/acme/shop\n", "hg/dirstate": "aaaaaaaaaaaaaaaaaaaa", "svn/wc.db": "x",
	})
	// This computer's own share of the drive, which an administrator can open.
	share := `\\localhost\` + strings.Replace(out, ":", "$", 1)
	if _, err := os.Stat(filepath.Join(share, "git", "HEAD")); err != nil {
		t.Log("NOT CHECKED: that a share which can be opened is not: ", err)
	}
	unknown := vcsref.Reference{Type: vcsref.TypeUnknown}
	for name, c := range map[string]struct {
		files    map[string]string
		path, to string
		want     vcsref.Reference
	}{
		"git's folder":       {nil, ".git", "git", unknown},
		"git's settings":     {map[string]string{".git/HEAD": hash}, ".git/config", "git/config", vcsref.Reference{Type: "git", Revision: hash}},
		"git's state":        {map[string]string{".git/config": ""}, ".git/HEAD", "git/HEAD", unknown},
		"git's file":         {map[string]string{".git": "gitdir: link"}, "link", "git", unknown},
		"Mercurial's folder": {nil, ".hg", "hg", unknown},
		"Jujutsu's folder":   {nil, ".jj", "git", unknown},
		"Subversion's":       {nil, ".svn", "svn", unknown},
		"a database":         {map[string]string{".svn/entries": ""}, ".svn/wc.db", "svn/wc.db", vcsref.Reference{Type: "svn"}},
	} {
		dir := files(t, c.files)
		link := filepath.Join(dir, filepath.FromSlash(c.path))
		if err := os.Symlink(filepath.Join(share, filepath.FromSlash(c.to)), link); err != nil {
			t.Skip("NOT CHECKED: no links here: ", err)
		}
		t.Cleanup(func() { _ = os.Remove(link) }) // before its folder
		assert.Equal(t, c.want, detected(t, dir), name)
		_, err := open(link)
		assert.ErrorIs(t, err, links.ErrOffDrive, name)
		_, err = openState(filepath.Dir(link), filepath.Base(link))
		assert.ErrorIs(t, err, links.ErrOffDrive, name)
		assert.False(t, isDir(link), name)
		assert.False(t, isLocal(filepath.Dir(link)), name)
	}
}

// A path that cannot be looked at to its end is not used, unless it does not exist.
func TestFollow_Unchecked(t *testing.T) {
	dir := t.TempDir()
	got, ok := follow(dir, "none/x")
	assert.True(t, ok)
	assert.Equal(t, filepath.Join(dir, "none", "x"), got)

	_, ok = follow(dir, "a<b/x") // a name that Windows refuses
	assert.False(t, ok)

	denied := filepath.Join(t.TempDir(), "denied")
	require.NoError(t, os.MkdirAll(filepath.Join(denied, "x"), 0o755))
	require.NoError(t, exec.Command("icacls", denied, "/deny", os.Getenv("USERNAME")+":(OI)(CI)(RD,RA)").Run())
	t.Cleanup(func() { _ = exec.Command("icacls", denied, "/remove:d", os.Getenv("USERNAME")).Run() })
	if _, err := os.Lstat(filepath.Join(denied, "x")); errors.Is(err, os.ErrPermission) {
		_, ok = follow(dir, filepath.Join(denied, "x", "y"))
		assert.False(t, ok)
	} else {
		t.Log("NOT CHECKED: a folder without the right to look: ", err)
	}

	_, err := realPath(`\\server.invalid\share\shop`)
	assert.ErrorIs(t, err, links.ErrOffDrive)
}

// A repository on a disk that is mounted in a folder keeps its address.
func TestDetect_MountedDisk(t *testing.T) {
	dir := files(t, map[string]string{
		"repo/HEAD": hash, "repo/config": "[remote \"origin\"]\nurl = https://git.example.com/acme/shop\n", "tree/a.txt": "a",
	})
	name := make([]uint16, 64)
	root, err := windows.UTF16PtrFromString(filepath.VolumeName(dir) + `\`)
	require.NoError(t, err)
	require.NoError(t, windows.GetVolumeNameForVolumeMountPoint(root, &name[0], uint32(len(name))))
	mount := filepath.Join(dir, "mount")
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", mount, windows.UTF16ToString(name)).CombinedOutput(); err != nil {
		t.Skipf("NOT CHECKED: no disk mounted: %s", out)
	}
	t.Cleanup(func() { _ = exec.Command("cmd", "/c", "rmdir", mount).Run() })
	repo := mount + filepath.Join(dir, "repo")[len(filepath.VolumeName(dir)):]
	if _, err := os.Stat(filepath.Join(repo, "HEAD")); err != nil {
		t.Skip("NOT CHECKED: no disk mounted: ", err)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tree", ".git"), []byte("gitdir: "+filepath.ToSlash(repo)), 0o600))
	assert.Equal(t, "https://git.example.com/acme/shop", detected(t, filepath.Join(dir, "tree")).Repository)
}
