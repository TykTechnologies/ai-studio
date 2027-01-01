package grokbuild

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/emittest"
)

func registry(t *testing.T) *emit.Registry {
	t.Helper()
	r, err := emit.NewRegistry(Emitter{})
	require.NoError(t, err)
	return r
}

func TestGolden(t *testing.T) { emittest.Golden(t, registry(t), "testdata") }

func TestConstants(t *testing.T) {
	assert.Equal(t, models.AgentTypeGrokBuild, AgentType)
	assert.Equal(t, "/opt/tyk-ai/tyk-ai hook "+models.AgentTypeSlug(AgentType), DesktopCommand("/opt/tyk-ai/tyk-ai", false, false))
}

func inputs() []emit.Input {
	in := emit.Input{AgentType: AgentType, AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com"}
	var out []emit.Input
	for _, in.Delivery = range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
		for _, in.Platform = range []string{"", "windows"} {
			out = append(out, in)
		}
	}
	return out
}

func TestEmptyLists(t *testing.T) { emittest.EmptyLists(t, registry(t), inputs()...) }

// Every field is in the settings or in a warning, and so is a lock.
func TestWritten(t *testing.T) {
	emittest.Written(t, registry(t), emittest.Exceptions{}, inputs()...)
}

// Studio does not serve Grok Build its settings.
func TestServed(t *testing.T) {
	for _, sections := range []string{rules("lock", `{"id":"a","rule":"shell:rm *","outcome":"deny"}`), `"permissions":{"deny":["shell:a"]}`} {
		assert.Equal(t, compile(t, "", emit.Machine, sections), compile(t, "", emit.Served, sections))
	}
}

func compile(t *testing.T, platform string, d emit.Delivery, sections string) *emit.Result {
	t.Helper()
	p, err := agentpolicy.Parse([]byte(`{"schema_version":1,` + sections + `}`))
	require.NoError(t, err)
	res, err := registry(t).Compile(emit.Input{Policy: p, AgentType: AgentType, Delivery: d, Platform: platform})
	require.NoError(t, err)
	return res
}

func decode(t *testing.T, res *emit.Result) map[string]map[string]any {
	t.Helper()
	files := map[string]map[string]any{}
	for _, f := range res.Files {
		var m map[string]any
		if f.Name == RequirementsFile {
			require.NoError(t, toml.Unmarshal([]byte(f.Content), &m))
		} else {
			require.NoError(t, json.Unmarshal([]byte(f.Content), &m))
		}
		files[f.Name] = m
	}
	return files
}

func rules(enforcement, rules string) string {
	return `"tool_rules":{"enforcement":"` + enforcement + `","rules":[` + rules + `]}`
}

// The hook is in both files, on Windows only in the desktop app's, and stops
// calls on a failure only if a rule says so.
func TestToolHook(t *testing.T) {
	const open, closed = `{"id":"a","rule":"shell:rm *","outcome":"deny"}`, `{"id":"b","rule":"shell:rm *","outcome":"deny","on_unavailable":"deny"}`
	for sections, want := range map[string]struct{ hook, closed, locked bool }{
		rules("lock", closed): {true, true, true}, rules("lock", open): {true, false, true},
		rules("default", open+","+closed): {true, true, false}, rules("default", ""): {hook: true},
		`"mcp":{"allow":[],"mode":"log_only"}`: {hook: true},
		`"mcp":{"allow":[]}`:                   {}, `"permissions":{"enforcement":"lock","deny":["shell:a"]}`: {},
	} {
		for _, platform := range []string{"", "linux", "macos", "windows"} {
			at := fmt.Sprint(sections, platform)
			assert.Empty(t, compile(t, platform, emit.User, sections).Files, at)
			files := decode(t, compile(t, platform, emit.Machine, sections))
			if !want.hook {
				assert.Empty(t, files, at)
				continue
			}
			program := "/opt/tyk-ai/tyk-ai"
			if platform == "windows" {
				program = `& 'C:\Program Files\tyk-ai\tyk-ai.exe'`
			}
			entry := func(more map[string]any) []any {
				h := map[string]any{"command": program + " hook grok-build", "timeout": 10.0}
				if more != nil && want.closed {
					h["command"] = program + " hook --fail-closed grok-build"
				}
				for k, v := range more {
					h[k] = v
				}
				return []any{h}
			}
			call := map[string]any{}
			assert.Equal(t, map[string]any{"version": 1.0, "hooks": map[string]any{
				"sessionStart": entry(nil), "beforeShellExecution": entry(call), "beforeMCPExecution": entry(call), "beforeReadFile": entry(call),
				"preToolUse": entry(map[string]any{"matcher": "^(Write|Delete|Grep)$"}),
			}}, files[HooksFile], at)

			if platform == "windows" {
				assert.NotContains(t, files, RequirementsFile, at)
				continue
			}
			group := func(closed bool) []any {
				h := map[string]any{"type": "command", "command": "/opt/tyk-ai/tyk-ai", "args": []any{"hook", "grok-build"}, "timeout": int64(10)}
				if closed {
					h["failClosed"] = true
				}
				return []any{map[string]any{"hooks": []any{h}}}
			}
			terminal := map[string]any{"hooks": map[string]any{"PreToolUse": group(want.closed), "SessionStart": group(false)}}
			if want.locked {
				terminal["allow_managed_hooks_only"] = true
			}
			assert.Equal(t, terminal, files[RequirementsFile], at)
		}
	}
}

// What the rules do not reach is said, and for which platform.
func TestToolRuleWarnings(t *testing.T) {
	has := func(rule string, code emit.WarningCode, platform, text string) bool {
		return slices.ContainsFunc(compile(t, "", emit.Machine, rules("lock", rule)).Warnings, func(w emit.Warning) bool {
			return w.Field == emit.ToolRules && w.Code == code && w.Platform == platform && strings.Contains(w.Message, text)
		})
	}
	const shell = `{"id":"q","rule":"shell:rm *","outcome":"ask"}`
	assert.True(t, has(shell, emit.WarnNotEnforced, "windows", "Tool rules do not apply to the terminal command grok on Windows"))
	assert.True(t, has(shell, emit.WarnRequires, "", "with shell commands and MCP calls only"))
	const closed = `{"id":"q","rule":"shell:rm *","outcome":"deny","on_unavailable":"deny"}`
	for _, text := range []string{"the terminal command grok therefore blocks every tool call", "the hook itself denies the calls",
		"If tyk-ai is missing, is stopped or does not answer in time, calls in the desktop app run unchecked.", "until the new machine pack is installed"} {
		assert.True(t, has(closed, emit.WarnRequires, "", text), text)
		assert.False(t, has(shell, emit.WarnRequires, "", text), text)
	}
	assert.True(t, has(shell, emit.WarnRequires, "", "Without tyk-ai or the installed rules, tool calls run unchecked."))
	for rule, want := range map[string]bool{
		shell: false,
		`{"id":"q","rule":"mcp:a/b","outcome":"deny"}`:       false,
		`{"id":"q","rule":"read:**/.env","outcome":"deny"}`:  true,
		`{"id":"q","rule":"write:**/.env","outcome":"deny"}`: true,
	} {
		assert.Equal(t, want, has(rule, emit.WarnRequires, "", `its documentation says: "q"`), rule)
	}
	assert.True(t, has(shell, emit.WarnRequires, "", "also if the section is locked"))
	for rule, want := range map[string]bool{
		shell: false,
		`{"id":"q","rule":"mcp:a/b","outcome":"ask"}`:                   true,
		`{"id":"q","rule":"read:**/.env","outcome":"ask"}`:              true,
		`{"id":"q","rule":"mcp:a/b","outcome":"ask","mode":"log_only"}`: false,
		`{"id":"q","rule":"mcp:a/b","outcome":"deny"}`:                  false,
	} {
		assert.Equal(t, want, has(rule, emit.WarnMayFail, "", `"q"`), rule)
	}
	for rule, want := range map[string]bool{
		shell: false,
		`{"id":"q","rule":"read:**/.env","outcome":"deny"}`:                   true,
		`{"id":"q","rule":"read:**/.env","outcome":"allow"}`:                  false,
		`{"id":"q","rule":"read:**/.env","outcome":"deny","mode":"log_only"}`: false,
	} {
		assert.Equal(t, want, has(rule, emit.WarnNotEnforced, "", "Tab"), rule)
	}
}

// A list that is only logged stops nothing, and no warning says that it does.
func TestLogOnlyMCPWarnings(t *testing.T) {
	const logOnly = `"mcp":{"allow":[],"mode":"log_only"}`
	texts := func(d emit.Delivery, sections string) (all, windows string) {
		for _, w := range compile(t, "", d, sections).Warnings {
			if w.Field == "mcp.mode" {
				all += w.Message + "\n"
				if w.Platform == "windows" {
					windows += w.Message + "\n"
				}
			}
		}
		return all, windows
	}
	for _, sections := range []string{logOnly, logOnly + "," + rules("lock", `{"id":"a","rule":"shell:rm *","outcome":"deny"}`)} {
		all, windows := texts(emit.Machine, sections)
		assert.Contains(t, all, "records the calls to servers that they do not allow, and stops none")
		assert.NotContains(t, all, "enforced")
		assert.Contains(t, windows, "Calls in the terminal command grok are not recorded.")
	}
	all, windows := texts(emit.User, logOnly)
	assert.Contains(t, all, "Nothing records the calls to MCP servers")
	assert.Empty(t, windows)
}
