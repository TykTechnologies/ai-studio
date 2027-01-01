package toolrule

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// windowsPaths are the cases for all that look at a path of Windows.
func windowsPaths(t *testing.T) map[WindowsPlace][]string {
	raw, err := os.ReadFile("testdata/windows_paths.json")
	require.NoError(t, err)
	var named map[string][]string
	require.NoError(t, json.Unmarshal(raw, &named))
	out := map[WindowsPlace][]string{}
	for place, name := range []string{"elsewhere", "on_drive", "on_share", "relative", "partly"} {
		require.NotEmpty(t, named[name])
		out[WindowsPlace(place)] = named[name]
	}
	return out
}

func TestPlaceOnWindows(t *testing.T) {
	for want, paths := range windowsPaths(t) {
		for _, p := range paths {
			mixed := []byte(p)
			for i, n := 0, 0; i < len(mixed); i++ {
				if mixed[i] == '\\' {
					if n++; n%2 == 0 {
						mixed[i] = '/'
					}
				}
			}
			for _, form := range []string{p, strings.ReplaceAll(p, `\`, "/"), string(mixed), strings.ReplaceAll(p, "UNC", "unc")} {
				assert.Equal(t, want, PlaceOnWindows(form), "%q", form)
			}
		}
	}
	// Windows does not change what comes after exactly this start.
	assert.Equal(t, OnDrive, PlaceOnWindows(`\\?\C:\x`))
	assert.Equal(t, OnShare, PlaceOnWindows(`\\?\UNC\host\share\x`))
	assert.Equal(t, OnDrive, PlaceOnWindows(`//?/C:/x`))
	assert.Equal(t, Elsewhere, PlaceOnWindows(`\\?\C:\a/b`))
}

// A path that can be another one than its text says is a gap for a rule that
// restricts, unless the rule matches it anyway, and nothing allows it.
func TestEvaluate_WindowsPlace(t *testing.T) {
	eval := func(rule string, c Call) Decision {
		c.Kind, c.OS = permission.Read, "windows"
		if c.Cwd == "" {
			c.Cwd = `C:\w`
		}
		if c.Home == "" {
			c.Home = `C:\Users\dev`
		}
		return rules(t, rule).Evaluate(c)
	}
	gap, places := Decision{Gap: NotEvaluable}, windowsPaths(t)
	for _, p := range places[Elsewhere][1:] {
		for _, form := range []string{p, strings.ReplaceAll(p, `\`, "/")} {
			for _, rule := range []string{"deny read:~/.ssh/**", "ask read:C:/Secrets/**", "deny read:src/**", "deny read:**/.env"} {
				assert.Equal(t, gap, eval(rule, Call{Path: form}), "%s on %q", rule, form)
			}
			assert.Equal(t, Decision{}, eval("allow read:**", Call{Path: form}), "%q", form)
		}
	}
	for _, p := range places[OnShare] {
		assert.Equal(t, gap, eval("deny read:~/.ssh/**", Call{Path: p}), "%q", p)
	}
	for _, p := range places[OnDrive] {
		if strings.Contains(p, ".. ") {
			continue // it can lead up or not, but stays on the drive
		}
		assert.Equal(t, Decision{}, eval("deny read:~/.ssh/**", Call{Path: p}), "%q", p)
	}
	deny := Decision{Outcome: Deny, RuleID: "0"}
	assert.Equal(t, deny, eval("deny read:~/.ssh/**", Call{Path: `\\.\C:\w\..\Users\dev\.ssh\id`}), "it matches as well")
	assert.Equal(t, deny, eval("deny read:**/.env", Call{Path: `\\.\C:\..\GLOBALROOT\x\.env`}))
	// The same for the directories that a rule starts from.
	odd := `\\.\C:\..\D:\w`
	assert.Equal(t, gap, eval("deny read:src/**", Call{Path: `C:\src\a`, Cwd: odd}))
	assert.Equal(t, gap, eval("deny read:**/.env", Call{Path: "a", Cwd: odd}))
	assert.Equal(t, Decision{}, eval("deny read:**/.env", Call{Path: `C:\a`, Cwd: odd}))
	assert.Equal(t, gap, eval("deny read:~/.ssh/**", Call{Path: `\src\a`, Cwd: odd}), "a path with only its root is on the drive of the directory")
	assert.Equal(t, Decision{}, eval("allow read:**", Call{Path: `\src\a`, Cwd: odd}))
	assert.Equal(t, gap, eval("deny read:~/.ssh/**", Call{Path: `C:\src\a`, Home: odd}))
	assert.Equal(t, Decision{}, eval("allow read:~/**", Call{Path: odd + `\a`, Home: odd}))
	assert.Equal(t, gap, eval("deny read:~/.ssh/**", Call{Path: `C:\a`, ResolvedPath: odd + `\a`}))
}
