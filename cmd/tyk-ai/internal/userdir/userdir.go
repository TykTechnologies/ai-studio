// Package userdir is tyk-ai's per-user directory:
//
//	logins/<key>.json    one login: which Studio, agent and secret store
//	logins/<key>.secret  its tokens, only when there is no keychain
//	logins/<key>.lock    held by the process that changes it
//	policies/<key>/      cached policies; not secret
//	rules/<key>/         signed tool rules, and decisions to upload; not secret
//	setups/<agent>-*     what tyk-ai setup added to a settings file; not secret
//
// Directories are 0700 and files 0600. On Windows, where modes mean little,
// the directory is under %LocalAppData%, which other users cannot read and
// which does not roam.
package userdir

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Dir is the per-user directory. It need not exist yet.
type Dir string

// Default is the current user's directory.
func Default() (Dir, error) {
	base, err := os.UserConfigDir()
	if runtime.GOOS == "windows" {
		base, err = os.UserCacheDir() // %LocalAppData%
	}
	if err != nil {
		return "", err
	}
	return Dir(filepath.Join(base, "tyk-ai")), nil
}

// Key names one agent at one Studio in file names and the keychain. studio is
// the normalized URL (cliflags.NormalizeStudio).
func Key(agent, studio string) string {
	sum := sha256.Sum256([]byte(studio))
	return agent + "-" + hex.EncodeToString(sum[:8])
}

// Logins is the directory of the stored logins.
func (d Dir) Logins() string { return filepath.Join(string(d), "logins") }

// Policies is the directory of the cached policies for a Key.
func (d Dir) Policies(key string) string { return filepath.Join(string(d), "policies", key) }

// Rules is the directory of the tool rules for a Key.
func (d Dir) Rules(key string) string { return filepath.Join(string(d), "rules", key) }

// Setup is the file that says what was added to agent's settings file.
func (d Dir) Setup(agent, settingsFile string) string {
	return filepath.Join(string(d), "setups", Key(agent, settingsFile)+".json")
}

// MakeDir creates path and its parents, private to the user.
func MakeDir(path string) error { return os.MkdirAll(path, 0o700) }

// WriteFile replaces path with data, readable by the user only, so that a
// reader or a crash sees the old content or the new, never a part. It creates
// the directory.
func WriteFile(path string, data []byte) error { return WriteFileMode(path, data, 0o600) }

// WriteFileMode is WriteFile for a file with other permissions.
func WriteFileMode(path string, data []byte, mode fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := MakeDir(dir); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*") // 0600
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if _, err = f.Write(data); err != nil {
		return err
	}
	if mode != 0o600 {
		if err = f.Chmod(mode); err != nil {
			return err
		}
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return Rename(f.Name(), path)
}

// Rename gives the file from the name to, in place of the one that has it.
func Rename(from, to string) error {
	return retry(busy, func() error { return os.Rename(from, to) })
}

// ReadFile reads a file that WriteFile may be replacing.
func ReadFile(path string) (b []byte, err error) {
	err = retry(busy, func() error { b, err = os.ReadFile(path); return err })
	return b, err
}

// busyTime is how long a file in use is tried again. On Windows a file cannot
// be replaced or deleted while another process reads it.
const busyTime = time.Second

func retry(again func(error) bool, do func() error) error {
	for end := time.Now().Add(busyTime); ; time.Sleep(10 * time.Millisecond) {
		if err := do(); err == nil || !again(err) || time.Now().After(end) {
			return err
		}
	}
}

// Remove deletes path; a file that is not there is not an error.
func Remove(path string) error {
	if err := retry(busy, func() error { return os.Remove(path) }); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
