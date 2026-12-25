// Package secret stores a login's tokens: in the operating system's secret
// store, or in a file only the user can read.
//
// The stores are the operating system's own, without a library: the security
// command on macOS, Credential Manager on Windows, and secret-tool (libsecret)
// on Linux where it is installed. A secret reaches a command through its
// standard input, never its arguments or environment, which other processes
// can read.
package secret

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

// ErrNotFound is returned for a key a store does not hold.
var ErrNotFound = errors.New("not found in the secret store")

// ErrLocked is returned when the store is locked and nobody unlocked it. Only
// SecretTool can tell; the others wait for the user until the context ends.
var ErrLocked = errors.New("the keyring is locked")

// service names tyk-ai's items in the operating system's store.
const service = "tyk-ai"

// Store holds one secret per key.
type Store interface {
	// Name identifies the store in a login's file.
	Name() string
	Get(ctx context.Context, key string) (string, error)
	Set(ctx context.Context, key, secret string) error
	Delete(ctx context.Context, key string) error
}

// FileName is File's Name.
const FileName = "file"

// File keeps secrets in files of its directory (userdir.Dir.Logins).
type File struct{ Dir string }

func (f File) path(key string) string { return filepath.Join(f.Dir, key+".secret") }

func (f File) Name() string { return FileName }

func (f File) Get(_ context.Context, key string) (string, error) {
	b, err := userdir.ReadFile(f.path(key))
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNotFound
	}
	return string(b), err
}

func (f File) Set(_ context.Context, key, secret string) error {
	return userdir.WriteFile(f.path(key), []byte(secret))
}

func (f File) Delete(_ context.Context, key string) error { return userdir.Remove(f.path(key)) }

// runner runs a command with stdin and returns what it wrote. The command
// speaks English whatever the user's language: what it says is matched.
type runner struct {
	bin string
}

func (r runner) run(ctx context.Context, stdin string, args ...string) (stdout, stderr string, err error) {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	var out, errOut bytes.Buffer
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANGUAGE=")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errOut
	// Do not wait for a grandchild that keeps the output open.
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if ctx.Err() != nil {
		err = fmt.Errorf("%s did not answer in time; is the keychain locked?", filepath.Base(r.bin))
	}
	return out.String(), errOut.String(), err
}

// failure describes a failed command without its output on stdout, which may
// hold the secret.
func (r runner) failure(err error, stderr string) error {
	if s := strings.Join(strings.Fields(stderr), " "); s != "" {
		return fmt.Errorf("%s: %w: %s", filepath.Base(r.bin), err, s)
	}
	return fmt.Errorf("%s: %w", filepath.Base(r.bin), err)
}

// Keychain is the macOS keychain through the security command.
type Keychain struct{ r runner }

// NewKeychain uses the security command at bin.
func NewKeychain(bin string) Keychain { return Keychain{runner{bin}} }

func (Keychain) Name() string { return "keychain" }

// securityLineMax is the longest line security -i reads.
const securityLineMax = 4095

func (k Keychain) Get(ctx context.Context, key string) (string, error) {
	out, errOut, err := k.r.run(ctx, "", "find-generic-password", "-s", service, "-a", key, "-w")
	if err != nil {
		if strings.Contains(errOut, "could not be found") {
			return "", ErrNotFound
		}
		return "", k.r.failure(err, errOut)
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(out))
	if err != nil {
		return "", errors.New("the keychain item is not one tyk-ai wrote")
	}
	return string(b), nil
}

func (k Keychain) Set(ctx context.Context, key, secret string) error {
	// Read from standard input by security -i. Base64 needs no quoting.
	line := "add-generic-password -U -s " + service + " -a " + key + " -w " + base64.StdEncoding.EncodeToString([]byte(secret)) + "\n"
	if len(line) > securityLineMax {
		return errors.New("the tokens are too long for the keychain")
	}
	_, errOut, err := k.r.run(ctx, line, "-i")
	if err != nil {
		return k.r.failure(err, errOut)
	}
	return verify(ctx, k, key, secret)
}

func (k Keychain) Delete(ctx context.Context, key string) error {
	_, errOut, err := k.r.run(ctx, "", "delete-generic-password", "-s", service, "-a", key)
	if err != nil && !strings.Contains(errOut, "could not be found") {
		return k.r.failure(err, errOut)
	}
	return nil
}

// SecretTool is the Linux desktop's Secret Service through secret-tool.
type SecretTool struct{ r runner }

// NewSecretTool uses the secret-tool command at bin.
func NewSecretTool(bin string) SecretTool { return SecretTool{runner{bin}} }

func (SecretTool) Name() string { return "secret-service" }

func (s SecretTool) Get(ctx context.Context, key string) (string, error) {
	out, errOut, err := s.r.run(ctx, "", "lookup", "service", service, "account", key)
	if err != nil {
		return "", s.failure(ctx, key, err, errOut)
	}
	return strings.TrimSuffix(out, "\n"), nil
}

func (s SecretTool) Set(ctx context.Context, key, secret string) error {
	_, errOut, err := s.r.run(ctx, secret, "store", "--label=tyk-ai "+key, "service", service, "account", key)
	if err != nil {
		if e := s.failure(ctx, key, err, errOut); !errors.Is(e, ErrNotFound) {
			return e
		}
		return s.r.failure(err, errOut)
	}
	return verify(ctx, s, key, secret)
}

func (s SecretTool) Delete(ctx context.Context, key string) error {
	_, errOut, err := s.r.run(ctx, "", "clear", "service", service, "account", key)
	if err != nil {
		if e := s.failure(ctx, key, err, errOut); !errors.Is(e, ErrNotFound) {
			return e
		}
	}
	return nil
}

// failure says why a command for key failed: ErrLocked, ErrNotFound, or what
// the command said. For a locked keyring secret-tool either says so, or says
// nothing, as it does when there is no item; its search still lists the item.
func (s SecretTool) failure(ctx context.Context, key string, err error, errOut string) error {
	var exit *exec.ExitError
	switch {
	case strings.Contains(errOut, "locked"):
		return ErrLocked
	case !errors.As(err, &exit) || strings.TrimSpace(errOut) != "":
		return s.r.failure(err, errOut)
	}
	// The output is not used for more than this, nor in the error: it can
	// hold the secret.
	out, _, err := s.r.run(ctx, "", "search", "service", service, "account", key)
	switch {
	case err != nil:
		return fmt.Errorf("could not check whether the keyring is locked: %w", s.r.failure(err, ""))
	case strings.TrimSpace(out) != "":
		return ErrLocked
	}
	return ErrNotFound
}

// verify reads a secret back: a command may report success for an item it did
// not store.
func verify(ctx context.Context, s Store, key, want string) error {
	got, err := s.Get(ctx, key)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("the secret store did not keep the tokens")
	}
	return nil
}
