//go:build !windows

package workcopy

import (
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reading a pipe would wait for a writer.
func TestDetect_Pipe(t *testing.T) {
	dir := files(t, map[string]string{".git/HEAD": hash})
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, ".git", "config"), 0o600))
	assert.Equal(t, hash, detected(t, dir).Revision)
}
