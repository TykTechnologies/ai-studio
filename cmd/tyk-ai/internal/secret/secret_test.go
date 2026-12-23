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

const fakeSecretTool = `
case "$1" in
store) cat > "$D/$6.item";;
lookup) [ -f "$D/$5.item" ] || exit 1; cat "$D/$5.item";;
clear) [ -f "$D/$5.item" ] || exit 1; rm "$D/$5.item";;
esac
`

func TestStores(t *testing.T) {
	const value = `{"access_token":"mcpat_secret-one","refresh_token":"mcprt_secret 'two' \"$x"}`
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
				for _, secret := range []string{"secret-one", "two", base64.StdEncoding.EncodeToString([]byte(value))[:20]} {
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
