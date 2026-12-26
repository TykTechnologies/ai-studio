package secret

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTool writes a stand-in for a secret store's command. It logs its
// arguments and environment, keeps one item per key, and is what the test can
// say about a machine without the real command.
func fakeTool(t *testing.T, script string) (bin, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs /bin/sh")
	}
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "tool"), filepath.Join(dir, "log")
	head := "#!/bin/sh\nD='" + dir + "'\n{ printf '%s\\n' \"$0\" \"$@\"; env; } >> '" + log + "'\n"
	require.NoError(t, os.WriteFile(bin, []byte(head+script), 0o700))
	return bin, log
}

const fakeSecurity = `
case "$1" in
-i) read -r cmd u s service a key w value; [ "$cmd" = add-generic-password ] || exit 1; printf '%s' "$value" > "$D/$key.item";;
find-generic-password) [ -f "$D/$5.item" ] || { echo "security: The specified item could not be found in the keychain." >&2; exit 44; }; cat "$D/$5.item"; echo;;
delete-generic-password) [ -f "$D/$5.item" ] || { echo "security: The specified item could not be found in the keychain." >&2; exit 44; }; rm "$D/$5.item";;
esac
`

// With a file "locked" beside the items it answers as secret-tool 0.21.4 does
// for a locked GNOME keyring.
const fakeSecretTool = `
case "$1" in
store) [ ! -e "$D/locked" ] || { [ "$LC_ALL$LANGUAGE" = C ] && echo "secret-tool: Cannot create an item in a locked collection" >&2 || echo "secret-tool: Element kann nicht erstellt werden" >&2; exit 1; }; cat > "$D/$6.item";;
lookup) [ -f "$D/$5.item" ] && [ ! -e "$D/locked" ] || exit 1; cat "$D/$5.item";;
search) [ -f "$D/$5.item" ] || exit 0; echo "[/1]"; echo "label = "; [ ! -e "$D/locked" ] || echo "secret-tool: Cannot get secret of a locked object" >&2;;
clear) [ -f "$D/$5.item" ] && [ ! -e "$D/locked" ] || exit 1; rm "$D/$5.item";;
esac
`

func TestStores(t *testing.T) {
	const value = `{"access_token":"mcpat_secret-one","refresh_token":"mcprt_secret 'number-two' \"$x"}`
	for name, make := range map[string]func(t *testing.T) (Store, string){
		"keychain":       func(t *testing.T) (Store, string) { b, l := fakeTool(t, fakeSecurity); return NewKeychain(b), l },
		"secret-service": func(t *testing.T) (Store, string) { b, l := fakeTool(t, fakeSecretTool); return NewSecretTool(b), l },
		"file":           func(t *testing.T) (Store, string) { return File{Dir: filepath.Join(t.TempDir(), "new")}, "" },
	} {
		t.Run(name, func(t *testing.T) {
			s, log := make(t)
			ctx := t.Context()
			assert.Equal(t, name, s.Name())
			_, err := s.Get(ctx, "claude-code-1")
			require.ErrorIs(t, err, ErrNotFound)
			require.NoError(t, s.Delete(ctx, "claude-code-1"), "nothing to delete")
			for _, v := range []string{"first", value} {
				require.NoError(t, s.Set(ctx, "claude-code-1", v))
				got, err := s.Get(ctx, "claude-code-1")
				require.NoError(t, err)
				assert.Equal(t, v, got)
			}
			_, err = s.Get(ctx, "claude-code-2")
			require.ErrorIs(t, err, ErrNotFound)
			require.NoError(t, s.Delete(ctx, "claude-code-1"))
			_, err = s.Get(ctx, "claude-code-1")
			require.ErrorIs(t, err, ErrNotFound)

			if log != "" {
				// Neither the arguments nor the environment of any command
				// held the secret; ps shows both.
				b, err := os.ReadFile(log)
				require.NoError(t, err)
				require.Contains(t, string(b), "claude-code-1", "the log works")
				for _, secret := range []string{"secret-one", "number-two", base64.StdEncoding.EncodeToString([]byte(value))[:20]} {
					assert.NotContains(t, string(b), secret)
				}
			}
		})
	}
}

func TestFileIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no modes")
	}
	dir := filepath.Join(t.TempDir(), "tyk-ai", "logins")
	require.NoError(t, File{Dir: dir}.Set(t.Context(), "k", "v"))
	fi, err := os.Stat(filepath.Join(dir, "k.secret"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	fi, err = os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
	left, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, left, 1, "no temporary file stays")
}

// A command that hangs, such as one asking to unlock the keychain, ends with
// the context; a failure names no secret.
func TestCommandFailures(t *testing.T) {
	bin, _ := fakeTool(t, "sleep 30\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := NewKeychain(bin).Get(ctx, "k")
	assert.ErrorContains(t, err, "locked")
	assert.Less(t, time.Since(start), 5*time.Second)

	bin, _ = fakeTool(t, "echo stdout-secret; echo 'no such interface' >&2; exit 1\n")
	for _, s := range []Store{NewKeychain(bin), NewSecretTool(bin)} {
		err := s.Set(t.Context(), "k", "the-secret")
		assert.ErrorContains(t, err, "no such interface")
		assert.NotContains(t, err.Error(), "secret-")
		assert.NotContains(t, err.Error(), "-secret")
	}
	// Reports success but keeps nothing.
	bin, _ = fakeTool(t, "cat >/dev/null; exit 0\n")
	assert.Error(t, NewSecretTool(bin).Set(t.Context(), "k", "the-secret"))
	assert.Error(t, NewKeychain(bin).Set(t.Context(), "k", strings.Repeat("x", 5000)))
}

func TestSecretTool_Locked(t *testing.T) {
	t.Setenv("LC_ALL", "de_DE.UTF-8")
	t.Setenv("LANGUAGE", "de:fr")
	bin, log := fakeTool(t, fakeSecretTool)
	s := NewSecretTool(bin)
	require.NoError(t, s.Set(t.Context(), "k", "v"))
	locked := filepath.Join(filepath.Dir(log), "locked")
	require.NoError(t, os.WriteFile(locked, nil, 0o600))
	_, err := s.Get(t.Context(), "k")
	require.ErrorIs(t, err, ErrLocked)
	_, err = s.Get(t.Context(), "other")
	require.ErrorIs(t, err, ErrNotFound)
	require.ErrorIs(t, s.Set(t.Context(), "k", "v2"), ErrLocked)
	require.ErrorIs(t, s.Delete(t.Context(), "k"), ErrLocked)
	require.NoError(t, s.Delete(t.Context(), "other"))
	require.NoError(t, os.Remove(locked))
	got, err := s.Get(t.Context(), "k")
	require.NoError(t, err)
	assert.Equal(t, "v", got)
}

// When the search for a locked item fails or takes too long, nobody knows
// whether there is one: that is neither "not found" nor a success.
func TestSecretTool_SearchFails(t *testing.T) {
	for name, search := range map[string]string{
		"exit 1":  "echo secret-out; echo secret-err >&2; exit 1",
		"timeout": "exec sleep 30",
	} {
		t.Run(name, func(t *testing.T) {
			bin, _ := fakeTool(t, "[ \"$1\" = search ] || exit 1\n"+search+"\n")
			s := NewSecretTool(bin)
			get := func(ctx context.Context) error { _, err := s.Get(ctx, "k"); return err }
			for call, f := range map[string]func(context.Context) error{
				"get":    get,
				"delete": func(ctx context.Context) error { return s.Delete(ctx, "k") },
			} {
				ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
				err := f(ctx)
				cancel()
				require.Error(t, err, call)
				assert.NotErrorIs(t, err, ErrNotFound, call)
				assert.NotErrorIs(t, err, ErrLocked, call)
				assert.ErrorContains(t, err, "whether the keyring is locked", call)
				assert.NotContains(t, err.Error(), "secret-out", call)
				assert.NotContains(t, err.Error(), "secret-err", call)
			}
		})
	}
}

// Other versions may say it where this one says nothing, or in other words.
func TestSecretTool_SaysLocked(t *testing.T) {
	bin, _ := fakeTool(t, "cat >/dev/null; echo 'secret-tool: Cannot get secret of a locked object' >&2; exit 1\n")
	s := NewSecretTool(bin)
	_, err := s.Get(t.Context(), "k")
	require.ErrorIs(t, err, ErrLocked)
	require.ErrorIs(t, s.Set(t.Context(), "k", "v"), ErrLocked)
	require.ErrorIs(t, s.Delete(t.Context(), "k"), ErrLocked)
	// A store that fails without a word is a failure, not a missing item.
	bin, _ = fakeTool(t, "cat >/dev/null; [ \"$1\" = search ] || exit 1\n")
	err = NewSecretTool(bin).Set(t.Context(), "k", "v")
	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrNotFound)
}
