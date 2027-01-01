package services

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/mdmpack"
)

// packBuilder records what it is asked to build.
type packBuilder struct {
	got []mdmpack.Input
	err error
}

func (b *packBuilder) Build(in mdmpack.Input) (*mdmpack.Pack, error) {
	b.got = append(b.got, in)
	return &mdmpack.Pack{Name: "pack.zip"}, b.err
}

func TestPolicyMDMPack(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-secret")
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(`{"schema_version":1,"permissions":{"deny":["shell:rm *"]},"headers":{"project":true},"gateway":{"base_urls":{"anthropic":"https://gw.example.com/a"}}}`), 1)
	require.NoError(t, err)
	newest, err := s.Publish("eng", []byte(`{"schema_version":1,"permissions":{"deny":["shell:curl *"]}}`), 1)
	require.NoError(t, err)

	b := &packBuilder{}
	build := func(in PolicyMDMPackInput) (*mdmpack.Pack, error) {
		in.StudioURL, in.SignInURL = exampleStudio, exampleSignIn
		return s.MDMPack(b, "eng", in)
	}
	// An older version is built as it was published.
	p, err := build(PolicyMDMPackInput{Version: "1", AgentType: models.AgentTypeClaudeCode, Platform: mdmpack.Linux, Delivery: emit.Machine, ProjectID: &project.ID})
	require.NoError(t, err)
	assert.Equal(t, "pack.zip", p.Name)
	require.Len(t, b.got, 1)
	in := b.got[0]
	assert.Equal(t, []string{"eng", "1", models.AgentTypeClaudeCode}, []string{in.PackID, in.Version, in.AgentType})
	assert.Equal(t, emit.Machine, in.Delivery)
	assert.NotEqual(t, newest.Checksum, in.Checksum)
	first, err := s.Version("eng", "1")
	require.NoError(t, err)
	assert.Equal(t, first.Checksum, in.Checksum)
	var content string
	for _, f := range in.Files {
		content += f.Content
	}
	assert.Contains(t, content, "ALPHA", "the project's code")
	assert.Contains(t, content, "rm *")
	assert.NotContains(t, content, "curl")

	// By default, what the machine needs next to the served settings.
	_, err = build(PolicyMDMPackInput{Version: "2", AgentType: models.AgentTypeClaudeCode, Platform: mdmpack.MacOS})
	require.NoError(t, err)
	assert.Equal(t, policyDelivery(models.AgentTypeClaudeCode), b.got[1].Delivery)

	assert.Nil(t, b.got[1].Seed, "no rules for the hook")
	_, err = s.Publish("eng", []byte(`{"schema_version":1,"tool_rules":{"rules":[{"id":"r","rule":"shell:rm *","outcome":"deny"}]}}`), 1)
	require.NoError(t, err)
	_, err = build(PolicyMDMPackInput{Version: "3", AgentType: models.AgentTypeClaudeCode, Platform: mdmpack.MacOS, Confirmed: []string{models.AgentTypeClaudeCode}})
	require.NoError(t, err)
	assert.Equal(t, exampleStudio, b.got[2].StudioURL)
	var seed toolrule.Seed
	require.NoError(t, json.Unmarshal(b.got[2].Seed, &seed))
	rules, err := toolrule.Verify(seed.Bundle, seed.Keys, time.Now())
	require.NoError(t, err)
	assert.Equal(t, []string{"eng", "3", "shell:rm *"}, []string{rules.PackID, rules.Version, rules.Rules[0].Rule})
	// The hook in the files is for the pack's platform.
	for platform, goos := range map[mdmpack.Platform]string{mdmpack.Linux: "linux", mdmpack.Windows: "windows"} {
		files := &packBuilder{}
		_, err = s.MDMPack(files, "eng", PolicyMDMPackInput{Version: "3", AgentType: models.AgentTypeCodex, Platform: platform, Confirmed: []string{models.AgentTypeCodex},
			StudioURL: exampleStudio, SignInURL: exampleSignIn, Delivery: emit.Machine})
		require.NoError(t, err)
		require.Len(t, files.got[0].Files, 1)
		var file struct {
			Hooks map[string][]struct{ Hooks []struct{ Command string } }
		}
		require.NoError(t, toml.Unmarshal([]byte(files.got[0].Files[0].Content), &file))
		assert.Contains(t, file.Hooks["PreToolUse"][0].Hooks[0].Command, toolrule.ProgramPath(goos))
		for _, w := range files.got[0].Warnings {
			assert.NotContains(t, w.Message, "use the machine pack for Windows")
		}
	}

	var input *PolicyPackInputError
	b.err = mdmpack.ErrNothing
	_, err = build(PolicyMDMPackInput{Version: "2", AgentType: models.AgentTypeClaudeCode, Platform: mdmpack.MacOS})
	require.ErrorAs(t, err, &input)
	b.err = mdmpack.ErrSigning
	_, err = build(PolicyMDMPackInput{Version: "2", AgentType: models.AgentTypeClaudeCode, Platform: mdmpack.MacOS})
	require.ErrorIs(t, err, mdmpack.ErrSigning)
	assert.Len(t, b.got, 5)
	for _, bad := range []PolicyMDMPackInput{
		{Version: "1", Platform: mdmpack.Linux},
		{Version: "1", AgentType: models.AgentTypeCodex, Platform: "beos"},
		{AgentType: models.AgentTypeCodex, Platform: mdmpack.Linux},
		{Version: "1", AgentType: models.AgentTypeCodex, Platform: mdmpack.Linux, Delivery: emit.User},
	} {
		_, err = build(bad)
		require.ErrorAs(t, err, &input, "%+v", bad)
	}
	// Studio serves OpenCode nothing, so there is no pack for the rest.
	_, err = build(PolicyMDMPackInput{Version: "1", AgentType: models.AgentTypeOpenCode, Platform: mdmpack.Linux, Delivery: emit.Served})
	require.ErrorAs(t, err, &input)
	assert.Contains(t, input.Msg, "AI Studio does not send opencode its settings")
	assert.Len(t, b.got, 5, "nothing was built")
	b.err = nil
	for i, platform := range mdmpack.Platforms {
		_, err = build(PolicyMDMPackInput{Version: "1", AgentType: models.AgentTypeOpenCode, Platform: platform, Delivery: emit.Machine})
		require.NoError(t, err, platform)
		require.Len(t, b.got, 6+i)
		assert.Equal(t, emit.Machine, b.got[5+i].Delivery)
	}
}

// A pack puts the policy in force, so it needs the same confirmation.
func TestPolicyMDMPack_Confirmation(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("only the Enterprise Edition publishes locked policies")
	}
	s, project := policyFixture(t, pgtest.OpenSQLite(t))
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(policySandbox), 1)
	require.NoError(t, err)
	b := &packBuilder{}
	build := func(confirmed ...string) error {
		_, err := s.MDMPack(b, "eng", PolicyMDMPackInput{
			Version: "1", AgentType: models.AgentTypeCodex, Delivery: emit.Machine, Platform: mdmpack.Linux,
			StudioURL: exampleStudio, SignInURL: exampleSignIn, Confirmed: confirmed,
		})
		return err
	}
	assert.Equal(t, []string{models.AgentTypeCodex}, needed(t, build()))
	assert.Equal(t, []string{models.AgentTypeCodex}, needed(t, build(models.AgentTypeClaudeCode)))
	assert.Empty(t, b.got)
	require.NoError(t, build(models.AgentTypeCodex))
	assert.Len(t, b.got, 1)

	// An assignment to all agent types of a project changes nothing here.
	_, err = s.Assign("", &project.ID, "eng", policyEmitters.AgentTypes()...)
	require.NoError(t, err)
	assert.Equal(t, []string{models.AgentTypeCodex}, needed(t, build()))
	assert.Len(t, b.got, 1)
	require.NoError(t, build(models.AgentTypeCodex))
	assert.Len(t, b.got, 2)
	generic := PolicyMDMPackInput{Version: "1", AgentType: models.AgentTypeGeneric, Platform: mdmpack.Linux, StudioURL: exampleStudio, SignInURL: exampleSignIn}
	var input *PolicyPackInputError
	_, err = s.MDMPack(b, "eng", generic)
	require.ErrorAs(t, err, &input, "a type without settings gets no pack")
	assert.Len(t, b.got, 2)
}

// That an agent may not work on Windows is no matter for a pack for other
// machines.
func TestPolicyMDMPack_OtherPlatform(t *testing.T) {
	s, _ := policyFixture(t, pgtest.OpenSQLite(t))
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(`{"schema_version": 1, "permissions": {"deny": ["read:.env"]}}`), 1)
	require.NoError(t, err)
	for _, platform := range mdmpack.Platforms {
		b := &packBuilder{}
		build := func(confirmed ...string) error {
			_, err := s.MDMPack(b, "eng", PolicyMDMPackInput{
				Version: "1", AgentType: models.AgentTypeCodex, Delivery: emit.Machine, Platform: platform,
				StudioURL: exampleStudio, SignInURL: exampleSignIn, Confirmed: confirmed,
			})
			return err
		}
		windows := platform == mdmpack.Windows
		if windows {
			assert.Equal(t, []string{models.AgentTypeCodex}, needed(t, build()))
			require.NoError(t, build(models.AgentTypeCodex))
		} else {
			require.NoError(t, build(), platform)
		}
		require.Len(t, b.got, 1)
		assert.Equal(t, windows, slices.ContainsFunc(b.got[0].Warnings, func(w emit.Warning) bool { return w.Code == emit.WarnMayFail }), platform)
	}
}

// On Windows, Gemini CLI does not use the settings files. The admin confirms that a
// lock in them does not hold, whatever it is about, and only the pack for Windows
// says so.
func TestPolicyMDMPack_GeminiOnWindows(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("locks need the Enterprise Edition")
	}
	for section, field := range map[string]emit.Field{
		`"telemetry": {"enforcement": "lock", "enabled": true, "log_prompts": true, "endpoint": "https://otel.example.com"}`: "telemetry.endpoint",
		`"mcp": {"enforcement": "lock", "required": [{"name": "jira", "url": "https://jira.example.com/mcp"}]}`:              "mcp.required",
		`"permissions": {"enforcement": "lock", "allow": ["shell:git status"]}`:                                              "permissions.allow",
	} {
		s, _ := policyFixture(t, pgtest.OpenSQLite(t))
		_, err := s.Create("eng", "Engineering", "")
		require.NoError(t, err)
		_, err = s.Publish("eng", []byte(`{"schema_version": 1, `+section+`}`), 1)
		require.NoError(t, err)
		for _, platform := range mdmpack.Platforms {
			b := &packBuilder{}
			build := func(confirmed ...string) error {
				_, err := s.MDMPack(b, "eng", PolicyMDMPackInput{
					Version: "1", AgentType: models.AgentTypeGeminiCLI, Delivery: emit.Machine, Platform: platform,
					StudioURL: exampleStudio, SignInURL: exampleSignIn, Confirmed: confirmed,
				})
				return err
			}
			windows := platform == mdmpack.Windows
			if windows {
				assert.Equal(t, []string{models.AgentTypeGeminiCLI}, needed(t, build()))
				require.NoError(t, build(models.AgentTypeGeminiCLI))
			} else {
				require.NoError(t, build(), "%s: %s", platform, section)
			}
			require.Len(t, b.got, 1)
			assert.Equal(t, windows, slices.ContainsFunc(b.got[0].NotEnforced, func(w emit.Warning) bool { return w.Field == field && w.Platform == "windows" }), "%s: %s", platform, section)
			assert.Equal(t, windows, slices.ContainsFunc(b.got[0].Warnings, func(w emit.Warning) bool { return strings.Contains(w.Message, "Windows, Gemini CLI does not use") }), platform)
		}
	}
}
