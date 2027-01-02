package links

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTarget(t *testing.T) {
	const top, at = `\\?\C:`, `\\?\C:\w\link`
	for to, want := range map[string]string{
		`C:\x`: `\\?\C:\x`, `C:\`: `\\?\C:\`, `D:\x\`: `\\?\D:\x`, `\\?\D:\x`: `\\?\D:\x`, `x`: `\\?\C:\w\x`, `.`: `\\?\C:\w`, `.\x`: `\\?\C:\w\x`,
		`..`: `\\?\C:\`, `..\x`: `\\?\C:\x`, `.\..\x`: `\\?\C:\x`, `x. \y`: `\\?\C:\w\x. \y`, `xy:s`: `\\?\C:\w\xy:s`,
	} {
		got, err := target(top, at, to)
		assert.NoError(t, err, to)
		assert.Equal(t, want, got, to)
	}
	for to, want := range map[string]error{
		`\\s\x`: ErrOffDrive, `//s/x`: ErrOffDrive, `\\s`: ErrOffDrive, `\\?\UNC\s\x`: ErrOffDrive, `\\?\unc\s\x`: ErrOffDrive, `\??\UNC\s\x`: ErrOffDrive,
		`\\.\UNC\s\x`: ErrOffDrive, `\\?\GLOBALROOT\Device\Mup\s\x`: ErrOffDrive, `\\.\pipe\x`: ErrOffDrive, `\\?\Volume{1}\x`: ErrOffDrive, `C:\NUL`: ErrLink,
		`..\aux`: ErrOffDrive, `C:x`: ErrLink, `C:`: ErrLink, ``: ErrLink, `/x`: ErrLink, `../x`: ErrLink, `C:/x`: ErrLink,
		`\x`: ErrLink, `\`: ErrLink, `\Device\x`: ErrLink, `..\..\x`: ErrLink, `..\..`: ErrLink, `..\.\..\x`: ErrLink, `a\..\x`: ErrLink, `C:\a\..\x`: ErrLink,
	} {
		_, err := target(top, at, to)
		assert.ErrorIs(t, err, want, to)
	}
	// On a disk that is mounted in a folder.
	const mount = `\\?\C:\m\disk`
	got, err := target(mount, mount+`\a\link`, `..\x`)
	assert.NoError(t, err)
	assert.Equal(t, mount+`\x`, got)
	got, err = target(mount, mount+`\a\link`, `..`)
	assert.NoError(t, err)
	assert.Equal(t, mount, got)
	for _, to := range []string{`..\..\x`, `..\..`, `\x`} {
		_, err = target(mount, mount+`\a\link`, to)
		assert.ErrorIs(t, err, ErrLink, to)
	}
	_, err = target(mount, mount+`\link`, `..\x`)
	assert.ErrorIs(t, err, ErrLink)
	assert.True(t, isVolume(`\\?\Volume{1-2}\`))
	for _, to := range []string{`\\?\Volume{1-2}`, `\\?\Volume{1-2}\x`, `\\?\Volume{1}\{2}\`, `\\?\Volume{`, `C:\`} {
		assert.False(t, isVolume(to), to)
	}
}

func TestFollow(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	long := strings.Repeat("n", 200)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "a", long), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a", "file"), nil, 0o600))
	junction := func(name, to string) {
		t.Helper()
		out, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(dir, name), to).CombinedOutput()
		require.NoError(t, err, "%s", out)
		t.Cleanup(func() { _ = exec.Command("cmd", "/c", "rmdir", filepath.Join(dir, name)).Run() }) // before its folder
	}
	junction("j", filepath.Join(dir, "a"))
	junction("two", filepath.Join(dir, "j"))
	junction("loop", filepath.Join(dir, "loop"))
	junction("none", filepath.Join(dir, "gone"))
	for path, want := range map[string]string{
		`a`: `a`, `j`: `a`, `j\file`: `a\file`, `two\file`: `a\file`, `J\..\a`: `a`, `a. `: `a`, `j\file:s`: `a\file:s`, `j:s\file`: ``,
		`j\` + long: `a\` + long, `loop`: ``, `loop\x`: ``, `none`: ``, `none\x`: ``, `gone`: ``, `a\file\x`: ``, `gone\..\two\file`: `a\file`,
	} {
		for _, form := range []string{dir + `\` + path, `\\.\` + dir + `\` + path, filepath.ToSlash(dir + `\` + path)} {
			if strings.HasPrefix(form, `\\.\`) && strings.Contains(path, `..`) {
				continue // not clearly on a drive
			}
			got, err := Follow(form)
			if want != "" {
				assert.NoError(t, err, form)
				assert.Equal(t, Literal+dir+`\`+want, got, form)
			} else if strings.HasPrefix(path, "loop") {
				assert.ErrorIs(t, err, ErrLink, form)
			} else if path != `j:s\file` {
				assert.ErrorIs(t, err, os.ErrNotExist, form)
			}
		}
	}
	for _, path := range []string{`\\server.invalid\share\x`, `x`, `\x`, `C:x`, ``, filepath.Join(dir, "NUL")} {
		_, err := Follow(path)
		assert.ErrorIs(t, err, ErrOffDrive, path)
	}
}

func TestLstat(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	for name, to := range map[string]string{"here": dir, "none": filepath.Join(dir, "gone")} {
		link := filepath.Join(dir, name)
		if err := os.Symlink(to, link); err != nil {
			t.Skip("NOT CHECKED: no symbolic links here: ", err)
		}
		t.Cleanup(func() { _ = os.Remove(link) }) // before its folder
	}
	for path, exists := range map[string]bool{
		`file`: true, `here\file`: true, `here\here`: true, `here\none`: true, `none`: true, `new\..\file`: true,
		`new`: false, `here\new`: false, `new\x`: false, `none\x`: false, `new\..\none\x`: false,
	} {
		info, err := Lstat(dir + `\` + path)
		if exists {
			assert.NoError(t, err, path)
			assert.True(t, info != nil && !info.IsDir(), "%s: the link itself", path)
		} else {
			assert.ErrorIs(t, err, os.ErrNotExist, path)
		}
	}
	top := filepath.Join(dir, "top")
	require.NoError(t, os.Symlink(`\no such folder\x`, top))
	t.Cleanup(func() { _ = os.Remove(top) })
	_, err = Lstat(top)
	assert.NoError(t, err)
	if to, err := os.Readlink(top); err == nil && to[0] == '\\' {
		_, err = Lstat(top + `\x`)
		assert.ErrorIs(t, err, ErrLink, "a link from the top of the drive")
	} else {
		t.Log("NOT CHECKED: a link from the top of the drive: ", to, err)
	}
	_, err = Lstat(filepath.VolumeName(dir) + `\`)
	assert.NoError(t, err)
	_, err = Lstat(`\\server.invalid\share\x`)
	assert.ErrorIs(t, err, ErrOffDrive)
}

// A link on a drive that is a folder of another one is followed on that drive
// only if Windows stays there too.
func TestFollow_Subst(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	proj := filepath.Join(root, "proj")
	rooted := root[len(filepath.VolumeName(root)):] + `\secret`
	// Files of the same names that the links do not lead to.
	for _, name := range []string{filepath.Join(root, "secret"), proj + rooted, filepath.Join(proj, "secret")} {
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o700))
		require.NoError(t, os.WriteFile(name, nil, 0o600))
	}
	for name, to := range map[string]string{"rooted": rooted, "above": `..\secret`, "below": "secret"} {
		link := filepath.Join(proj, name)
		if err := os.Symlink(to, link); err != nil {
			t.Skip("NOT CHECKED: no symbolic links here: ", err)
		}
		t.Cleanup(func() { _ = os.Remove(link) }) // before its folder
	}
	drive := ""
	for c := 'Y'; c > 'D' && drive == ""; c-- {
		if _, err := os.Stat(string(c) + `:\`); errors.Is(err, os.ErrNotExist) {
			drive = string(c) + ":"
		}
	}
	require.NotEmpty(t, drive)
	out, err := exec.Command("subst", drive, proj).CombinedOutput()
	require.NoError(t, err, "%s", out)
	t.Cleanup(func() { _ = exec.Command("subst", drive, "/D").Run() })
	if _, err := os.Stat(drive + `\secret`); err != nil {
		t.Skip("NOT CHECKED: subst has no effect here: ", err)
	}
	for _, name := range []string{"rooted", "above"} {
		got, err := Follow(drive + `\` + name)
		assert.ErrorIs(t, err, ErrLink, "%s: %s", name, got)
	}
	got, err := Follow(drive + `\below`)
	assert.NoError(t, err)
	assert.Equal(t, Literal+drive+`\secret`, got)
}
