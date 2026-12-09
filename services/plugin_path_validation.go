package services

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/services/plugin_security"
	"github.com/rs/zerolog/log"
)

// pluginAllowedDirsEnv lists directories (separated by os.PathListSeparator)
// that local plugin executables may be launched from. Any plugin command
// resolving outside them is refused. When unset, the directories plugins may
// be registered from apply (plugin_security.BuiltinPluginDirs and the
// relative plugins directory), checked after symlinks are resolved.
const pluginAllowedDirsEnv = "AI_STUDIO_PLUGIN_ALLOWED_DIRS"

// defaultPluginDirs are the launch directories when AI_STUDIO_PLUGIN_ALLOWED_DIRS
// is unset.
func defaultPluginDirs() []string {
	dirs := slices.Clone(plugin_security.BuiltinPluginDirs)
	return append(dirs, plugin_security.RelativePluginDir)
}

// validatePluginExecutablePath validates a local plugin executable path
// before it is handed to exec.Command, and returns the fully resolved
// absolute path that was validated. Callers MUST execute the returned path —
// not the original input — so that the binary that runs is exactly the one
// that was checked (no PATH-vs-cwd or symlink discrepancy).
//
// Bare command names (no path separator) are resolved through PATH via
// exec.LookPath, matching exec.Command semantics. Symlinks are always
// resolved before validation. It returns an error when the path is empty,
// contains traversal segments, does not point at a regular executable file,
// or resolves outside the allowed plugin directories (AI_STUDIO_PLUGIN_ALLOWED_DIRS,
// or defaultPluginDirs when it is unset).
func validatePluginExecutablePath(path string) (string, error) {
	if path == "" {
		return "", fmt.Errorf("plugin executable path is empty")
	}

	// Reject traversal sequences outright — plugin commands are stored
	// configuration and have no legitimate need for "..".
	for _, seg := range strings.Split(filepath.ToSlash(path), "/") {
		if seg == ".." {
			return "", fmt.Errorf("plugin executable path %q contains a path traversal segment", path)
		}
	}

	// Resolve the path the same way exec.Command would: bare names go
	// through PATH, everything else is relative to the working directory.
	abs := path
	if !strings.ContainsRune(path, os.PathSeparator) {
		found, err := exec.LookPath(path)
		if err != nil {
			return "", fmt.Errorf("plugin executable %q not found in PATH: %w", path, err)
		}
		abs = found
	}
	abs, err := filepath.Abs(abs)
	if err != nil {
		return "", fmt.Errorf("failed to resolve plugin executable path %q: %w", path, err)
	}

	// Follow symlinks so the path we validate is the file that will run.
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("failed to resolve symlinks for plugin executable %q: %w", path, err)
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("plugin executable %q is not accessible: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("plugin executable %q is not a regular file", path)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("plugin executable %q is not executable", path)
	}

	allowedDirs := os.Getenv(pluginAllowedDirsEnv)
	dirs := filepath.SplitList(allowedDirs)
	if allowedDirs == "" {
		dirs = defaultPluginDirs()
	}

	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		dirAbs, err := filepath.Abs(dir)
		if err != nil {
			log.Warn().Err(err).Str("dir", dir).Msgf("ignoring unresolvable entry in %s", pluginAllowedDirsEnv)
			continue
		}
		dirResolved, err := filepath.EvalSymlinks(dirAbs)
		if err != nil {
			log.Warn().Err(err).Str("dir", dir).Msgf("ignoring inaccessible entry in %s", pluginAllowedDirsEnv)
			continue
		}
		rel, err := filepath.Rel(dirResolved, resolved)
		if err != nil {
			continue
		}
		if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return resolved, nil
		}
	}

	if allowedDirs == "" {
		return "", fmt.Errorf("plugin executable %q (%s) is outside the allowed plugin directories (%s is unset, so %s): set %s to the directories plugins are installed in", path, resolved, pluginAllowedDirsEnv, strings.Join(dirs, ", "), pluginAllowedDirsEnv)
	}
	return "", fmt.Errorf("plugin executable %q (%s) is outside the allowed plugin directories (%s=%s)", path, resolved, pluginAllowedDirsEnv, allowedDirs)
}
