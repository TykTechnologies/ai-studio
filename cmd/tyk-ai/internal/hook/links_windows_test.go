package hook

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/links"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// shares are ways to write a link to a share. Nobody has the server, unless
// HOOK_TEST_SHARE names one.
func shares() []string {
	share := os.Getenv("HOOK_TEST_SHARE")
	if share == "" {
		share = `\\server.invalid\share`
	}
	return []string{share, strings.ReplaceAll(share, `\`, "/"), `\\?\UNC` + share[1:], `\??\UNC` + share[1:]}
}

// linkToShare makes a symbolic link, which needs a right. os.Symlink would ask
// the server whether it is a folder.
func linkToShare(t *testing.T, to, path string) {
	t.Helper()
	const unprivileged = 2 // in the developer mode of Windows
	from, err := windows.UTF16PtrFromString(path)
	require.NoError(t, err)
	target, err := windows.UTF16PtrFromString(to)
	require.NoError(t, err)
	if err := windows.CreateSymbolicLink(from, target, windows.SYMBOLIC_LINK_FLAG_DIRECTORY|unprivileged); err != nil {
		t.Skip("NOT CHECKED: no symbolic links here: ", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) }) // before its folder
}

// symlink makes a symbolic link, which needs a right.
func symlink(t *testing.T, to, path string) {
	t.Helper()
	if err := os.Symlink(to, path); err != nil {
		t.Skip("NOT CHECKED: no symbolic links here: ", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) }) // before its folder
}

func makeJunction(t *testing.T, path, to string) {
	t.Helper()
	out, err := exec.Command("cmd", "/c", "mklink", "/J", path, to).CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Cleanup(func() { _ = exec.Command("cmd", "/c", "rmdir", path).Run() }) // before its folder
}

// A path that leads to a share is not known, and each rule answers as for any
// path that could not be checked.
func TestLinks_Share(t *testing.T) {
	work, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(work, "src"), 0o700))
	paths := []string{"src/two/a", "src/jun/link0/a", "src/link0/../a", "src/link0/new/../a"}
	for i, to := range shares() {
		link := "src/link" + string(rune('0'+i))
		linkToShare(t, to, filepath.Join(work, link))
		t.Log(os.Readlink(filepath.Join(work, link)))
		paths = append(paths, link, link+"/a", link+"/deep/new/a", link+":stream")
	}
	linkToShare(t, filepath.Join(work, "src", "link0"), filepath.Join(work, "src", "two"))
	makeJunction(t, filepath.Join(work, "src", "jun"), filepath.Join(work, "src"))

	m := machine{resolve: resolve}
	for _, p := range paths {
		assert.Empty(t, m.target(toolrule.Call{Path: p, Cwd: work}), p)
		_, err := follow(work + `\` + p)
		assert.ErrorIs(t, err, links.ErrOffDrive, "%s: refused by the text of the link", p)
	}
	assert.ErrorIs(t, lstat(filepath.Join(work, "src", "link0", "a")), links.ErrOffDrive)
	assert.ErrorIs(t, lstat(work+`\src\none\..\link0\a`), links.ErrOffDrive)
	assert.Equal(t, toolrule.Unresolved, m.directory(filepath.Join(work, "src", "link0")))

	written, behind := "write:src/**", "write:C:/elsewhere/**"
	none := [2]string{"", GapUnresolved}
	decider{work: work, tools: writes}.each(t, func(check func(string) (toolrule.Outcome, string), rules func(...toolrule.Rule), name string) {
		for _, c := range []struct {
			name  string
			rules []toolrule.Rule
			want  [2]string
		}{
			{"deny, as written", []toolrule.Rule{deny("r", written)}, [2]string{"deny", ""}},
			{"deny, behind the link", []toolrule.Rule{deny("r", behind)}, none},
			{"deny, behind the link, closed", []toolrule.Rule{closed(deny("r", behind))}, [2]string{"deny", GapUnresolved}},
			{"ask, as written", []toolrule.Rule{with(toolrule.Ask, deny("r", written))}, [2]string{"ask", GapUnresolved}},
			{"ask, as written, and a closed rule", []toolrule.Rule{with(toolrule.Ask, deny("r", written)), closed(deny("c", behind))}, [2]string{"deny", GapUnresolved}},
			{"ask, behind the link", []toolrule.Rule{with(toolrule.Ask, deny("r", behind))}, none},
			{"allow, as written", []toolrule.Rule{with(toolrule.Allow, deny("r", written))}, none},
			{"allow, as written, and a closed rule", []toolrule.Rule{with(toolrule.Allow, deny("r", written)), closed(deny("c", behind))}, [2]string{"deny", GapUnresolved}},
			{"allow, behind the link", []toolrule.Rule{with(toolrule.Allow, deny("r", behind))}, [2]string{}},
		} {
			rules(c.rules...)
			for _, p := range paths {
				if strings.Contains(p, "..") {
					continue // some clients send it, but not relative
				}
				outcome, gap := check(p)
				assert.Equal(t, c.want, [2]string{string(outcome), gap}, "%s, %s: %s", name, p, c.name)
			}
		}
	})
}

// Links that stay on a drive are followed, except from its top.
func TestLinks_Drive(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	work, out := filepath.Join(root, "work"), filepath.Join(root, "out")
	require.NoError(t, os.MkdirAll(filepath.Join(work, "src"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(out, "deep"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(out, "deep", "file"), nil, 0o600))
	long := strings.Repeat("n", 100)
	require.NoError(t, os.MkdirAll(filepath.Join(out, long, long, long), 0o700))
	for link, to := range map[string]string{
		"src/abs": out, "src/rel": `..\..\out`, "src/root": out[len(filepath.VolumeName(out)):], "src/file": filepath.Join(out, "deep", "file"),
		"src/again": filepath.Join(work, "src", "abs", "deep"), "src/none": filepath.Join(out, "none"), "src/self": "self", "src/long": filepath.Join(out, long),
	} {
		symlink(t, to, filepath.Join(work, filepath.FromSlash(link)))
	}
	m := machine{resolve: resolve}
	if to, err := os.Readlink(filepath.Join(work, "src", "root")); err != nil || to[0] != '\\' {
		t.Log("NOT CHECKED: a link from the top of the drive: ", to, err)
	} else {
		assert.Empty(t, m.target(toolrule.Call{Path: "src/root/deep/file", Cwd: work}))
	}
	for p, want := range map[string]string{
		"src/abs": out, "src/abs/deep/file": out + "/deep/file", "src/rel/deep/file": out + "/deep/file",
		"src/file": out + "/deep/file", "src/again/file": out + "/deep/file", "src/abs/new/a": out + "/new/a", "src/again/new": out + "/deep/new",
		"src/none": "", "src/none/a": "", "src/self": "", "src/self/a": "", "src/new/a": work + "/src/new/a",
		"src/long/" + long + "/" + long: filepath.Join(out, long, long, long), "src/long/" + long + "/" + long + "/a": filepath.Join(out, long, long, long, "a"),
		"src/again/..": "", "src/rel/deep/../deep/file": out + "/deep/file",
	} {
		assert.Equal(t, filepath.FromSlash(want), m.target(toolrule.Call{Path: p, Cwd: work}), p)
	}
}
