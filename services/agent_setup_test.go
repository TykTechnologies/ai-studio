package services

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type setupFixture struct {
	db      *gorm.DB
	packs   *PolicyPackService
	project *models.Project
	in      AgentSetupInput
}

func newSetupFixture(t *testing.T) *setupFixture {
	t.Helper()
	db := setupTestDB(t)
	packs, project := policyFixture(t, db)
	require.NoError(t, models.EnsureSignInClients(db))
	return &setupFixture{db, packs, project, AgentSetupInput{
		ProjectID: project.ID, ProjectCode: project.BudgetCode,
		GatewayURL: "https://gw.example.com/", StudioURL: "https://studio.example.com",
		SignInURL: exampleSignIn,
	}}
}

func (f *setupFixture) provider(t *testing.T, name string, vendor models.Vendor) uint {
	t.Helper()
	l := &models.LLM{Name: name, Vendor: vendor, Active: true, APIKey: "sk-vendor-secret"}
	require.NoError(t, f.db.Create(l).Error)
	f.in.ProviderIDs = append(f.in.ProviderIDs, l.ID)
	return l.ID
}

func (f *setupFixture) assign(t *testing.T, policy string) {
	t.Helper()
	if _, err := f.packs.Get("p"); err != nil {
		_, err := f.packs.Create("p", "P", "")
		require.NoError(t, err)
	}
	_, err := f.packs.Publish("p", []byte(policy), 1, policyEmitters.AgentTypes()...)
	require.NoError(t, err)
	_, err = f.packs.Assign("", &f.project.ID, "p", policyEmitters.AgentTypes()...)
	require.NoError(t, err)
}

func (f *setupFixture) setups(t *testing.T) (claude, codex AgentSetup) {
	t.Helper()
	out, err := AgentSetups(f.db, f.in)
	require.NoError(t, err)
	require.Len(t, out, 4)
	assert.Equal(t, models.AgentTypeClaudeCode, out[0].AgentType)
	assert.Equal(t, models.AgentTypeCodex, out[1].AgentType)
	assert.Equal(t, models.AgentTypeCopilot, out[2].AgentType)
	assert.Equal(t, models.AgentTypeGeminiCLI, out[3].AgentType)
	for _, s := range out {
		assert.Contains(t, s.Notice, "not enforced")
		assert.Equal(t, s.Unavailable != "", len(s.Files) == 0 && (s.ProviderID != 0 || len(s.Providers) < 2), "%+v", s)
		for _, file := range s.Files {
			assert.NotContains(t, file.Content, "sk-vendor-secret")
		}
	}
	assert.Contains(t, out[0].Notice, "claude -p")
	return out[0], out[1]
}

// copilot is the setup of Copilot, after the checks of setups.
func (f *setupFixture) copilot(t *testing.T) AgentSetup {
	t.Helper()
	f.setups(t)
	out, err := AgentSetups(f.db, f.in)
	require.NoError(t, err)
	return out[2]
}

// Copilot takes providers of both formats, only offers the models in its
// files, and has several of them.
func TestAgentSetupCopilot(t *testing.T) {
	f := newSetupFixture(t)
	assert.Contains(t, f.copilot(t).Unavailable, "with the OpenAI or Anthropic format")

	claude := f.provider(t, "Claude", models.ANTHROPIC)
	require.NoError(t, f.db.Model(&models.LLM{}).Where("id = ?", claude).Update("default_model", "claude-opus-5-6").Error)
	s := f.copilot(t)
	require.Len(t, s.Files, 2, s.Unavailable)
	assert.Equal(t, "~/.copilot/providers.json", s.Files[0].Path)
	assert.JSONEq(t, `{
		"providers": [{
			"name": "tyk-anthropic", "type": "anthropic", "baseUrl": "https://gw.example.com/llm/call/claude",
			"apiKeyCommand": "tyk-ai token --agent copilot --studio \"https://studio.example.com\"",
			"headers": {"X-Tyk-Agent-Type": "copilot", "X-Tyk-Project": "ALPHA"}
		}],
		"models": [{"id": "claude-opus-5-6", "provider": "tyk-anthropic"}]
	}`, s.Files[0].Content)
	assert.Equal(t, "~/.copilot/settings.json", s.Files[1].Path)
	assert.JSONEq(t, `{"model": "tyk-anthropic/claude-opus-5-6"}`, s.Files[1].Content)
	assert.Equal(t, `tyk-ai login --agent copilot --studio "https://studio.example.com"`, s.SignInCommand)
	assert.Empty(t, s.SetupCommand, "tyk-ai setup does not write these files")
	assert.Empty(t, s.KeyEnv)
	assert.Contains(t, warningText(s), "The Microgateway must be version 2.4 or later")

	// With an App's key instead.
	f.in.NoSignIn = true
	s = f.copilot(t)
	require.Len(t, s.Files, 2, s.Unavailable)
	assert.Contains(t, s.Files[0].Content, `"baseUrl": "https://gw.example.com/llm/call/claude"`)
	assert.Contains(t, s.Files[0].Content, `"type": "anthropic"`)
	assert.Equal(t, "TYK_API_KEY", s.KeyEnv)
	f.in.NoSignIn = false

	// Two formats: the user picks the provider, and that decides.
	gpt := f.provider(t, "GPT", models.OPENAI)
	s = f.copilot(t)
	assert.Len(t, s.Providers, 2)
	assert.Empty(t, s.Files)
	f.in.ProviderID = gpt
	s = f.copilot(t)
	require.Len(t, s.Files, 1, "the provider has no default model")
	assert.Contains(t, s.Files[0].Content, `"baseUrl": "https://gw.example.com/llm/call/gpt/v1"`)
	assert.Contains(t, warningText(s), "The policy names no model")

	// The policy's own model and address win, and a denied default stays out.
	f.in.ProviderID = claude
	f.assign(t, `{"schema_version":1,"models":{"allow":["claude-haiku-5-5"]}}`)
	s = f.copilot(t)
	require.Len(t, s.Files, 1)
	assert.NotContains(t, s.Files[0].Content, "claude-opus-5-6")
	assert.Contains(t, s.Files[0].Content, "claude-haiku-5-5")
	assert.Contains(t, warningText(s), "Copilot has no list of allowed models")
	f.assign(t, `{"schema_version":1,"models":{"deny":["claude-opus-5-6"]}}`)
	s = f.copilot(t)
	require.Len(t, s.Files, 1, s.Unavailable)
	assert.NotContains(t, s.Files[0].Content, "claude-opus-5-6")
	f.assign(t, `{"schema_version":1,"credential":{"mode":"static"},"gateway":{"base_urls":{"openai":"https://own.example.com/v1"}},"models":{"default":"m"}}`)
	s = f.copilot(t)
	assert.Empty(t, s.Providers)
	require.Len(t, s.Files, 2, s.Unavailable)
	assert.Contains(t, s.Files[0].Content, `"apiKeyCommand": "printenv TYK_API_KEY"`)
	assert.Equal(t, "TYK_API_KEY", s.KeyEnv)
	assert.Contains(t, warningText(s), "in plain text", "on Windows")

	for _, mode := range []string{"gateway_login", "oauth"} {
		f.assign(t, `{"schema_version":1,"credential":{"mode":"`+mode+`"}}`)
		assert.Contains(t, f.copilot(t).Unavailable, "does not have. Ask your administrator to set the token helper", mode)
	}
}

// Gemini CLI has no file for the gateway: a script of the setup starts it.
func TestAgentSetupGeminiCLI(t *testing.T) {
	f := newSetupFixture(t)
	setup := func() AgentSetup {
		f.setups(t)
		out, err := AgentSetups(f.db, f.in)
		require.NoError(t, err)
		return out[3]
	}
	f.provider(t, "Vertex", models.VERTEX)
	assert.Contains(t, setup().Unavailable, "with the Google AI format")

	f.provider(t, "Google", models.GOOGLEAI)
	s := setup()
	require.Len(t, s.Files, 3, s.Unavailable)
	for i, path := range []string{"~/.gemini/tyk-gemini.sh", "~/.gemini/tyk-gemini.ps1", "~/.gemini/settings.json"} {
		assert.Equal(t, path, s.Files[i].Path)
	}
	for _, want := range []string{"export GOOGLE_GEMINI_BASE_URL='https://gw.example.com/llm/call/google'", "'tyk-ai' 'token' '--agent' 'gemini-cli'", "X-Tyk-Project: ALPHA"} {
		assert.Contains(t, s.Files[0].Content, want)
	}
	assert.Equal(t, "sh ~/.gemini/tyk-gemini.sh", s.StartCommand)
	assert.Equal(t, `tyk-ai login --agent gemini-cli --studio "https://studio.example.com"`, s.SignInCommand)
	assert.Empty(t, s.SetupCommand, "tyk-ai setup does not write these files")
	assert.Contains(t, s.Notice, "an environment variable, which you can change")
	assert.Contains(t, warningText(s), "has to start Gemini CLI again")

	f.in.NoSignIn = true
	s = setup()
	assert.Equal(t, "TYK_API_KEY", s.KeyEnv)
	assert.Contains(t, s.Files[0].Content, "TYK_API_KEY")
	assert.Empty(t, s.SignInCommand)
	f.in.NoSignIn = false

	f.assign(t, `{"schema_version":1,"gateway":{"base_urls":{"google_ai":"https://own.example.com/g"}},"permissions":{"deny":["shell:rm *"]}}`)
	s = setup()
	assert.Empty(t, s.Providers)
	require.Len(t, s.Files, 4, s.Unavailable)
	assert.Contains(t, s.Files[0].Content, "https://own.example.com/g")
	assert.Equal(t, "~/.gemini/policies/tyk.toml", s.Files[3].Path)
	f.assign(t, `{"schema_version":1,"credential":{"mode":"oauth"}}`)
	s = setup()
	assert.Contains(t, s.Unavailable, "set the token helper")
	assert.Empty(t, s.StartCommand)
}

func warningText(s AgentSetup) string {
	var out []string
	for _, w := range s.Warnings {
		out = append(out, w.Message)
	}
	return strings.Join(out, "\n")
}

func warnsOfHints(s AgentSetup) bool {
	return slices.ContainsFunc(s.Warnings, func(w emit.Warning) bool { return w.Field == "headers.hints" })
}

func TestAgentSetupWithoutPolicy(t *testing.T) {
	f := newSetupFixture(t)
	// One that the project may not use.
	require.NoError(t, f.db.Create(&models.LLM{Name: "Other", Vendor: models.ANTHROPIC, Active: true}).Error)
	claude, codex := f.setups(t)
	assert.Empty(t, claude.Files)
	assert.Empty(t, claude.Providers)
	assert.Empty(t, claude.SetupCommand)
	assert.Contains(t, claude.Unavailable, "Anthropic format")
	assert.Contains(t, codex.Unavailable, "OpenAI format")

	anthropic := f.provider(t, "My Claude", models.ANTHROPIC)
	f.provider(t, "GPT", models.OPENAI)
	inactive := f.provider(t, "Off", models.ANTHROPIC)
	require.NoError(t, f.db.Model(&models.LLM{}).Where("id = ?", inactive).Update("active", false).Error)

	claude, codex = f.setups(t)
	require.Len(t, claude.Files, 1)
	assert.Equal(t, "~/.claude/settings.json", claude.Files[0].Path)
	assert.Nil(t, claude.Policy)
	assert.Equal(t, anthropic, claude.ProviderID)
	assert.Equal(t, `tyk-ai login --agent claude-code --studio "https://studio.example.com"`, claude.SignInCommand)
	assert.Equal(t, `tyk-ai setup claude-code --studio "https://studio.example.com" --project ALPHA`, claude.SetupCommand)
	assert.JSONEq(t, `{
		"apiKeyHelper": "tyk-ai token --agent claude-code --studio \"https://studio.example.com\"",
		"env": {
			"ANTHROPIC_BASE_URL": "https://gw.example.com/llm/call/my-claude",
			"ANTHROPIC_CUSTOM_HEADERS": "X-Tyk-Project: ALPHA\nX-Tyk-Agent-Type: claude_code",
			"CLAUDE_CODE_GATEWAY_HINT_HEADERS": "1"
		}
	}`, claude.Files[0].Content)

	require.Len(t, codex.Files, 1)
	assert.Equal(t, "~/.codex/config.toml", codex.Files[0].Path)
	for _, want := range []string{"'https://gw.example.com/llm/call/gpt/v1'", "X-Tyk-Project = 'ALPHA'", "command = 'tyk-ai'", "model_provider = 'tyk'"} {
		assert.Contains(t, codex.Files[0].Content, want)
	}
	assert.False(t, warnsOfHints(claude) || warnsOfHints(codex), "the default asks for nothing that the agent lacks")
}

// An App has no project, and here no sign-in: the user brings the App's key.
func TestAgentSetupForApp(t *testing.T) {
	f := newSetupFixture(t)
	f.assign(t, `{"schema_version":1,"models":{"default":"the-projects"}}`)
	f.in.ProjectID, f.in.ProjectCode, f.in.NoSignIn = 0, "", true
	claude, _ := f.setups(t)
	assert.Contains(t, claude.Unavailable, "this App has none")

	f.provider(t, "Claude", models.ANTHROPIC)
	f.provider(t, "GPT", models.OPENAI)
	claude, codex := f.setups(t)
	for _, s := range []AgentSetup{claude, codex} {
		require.Len(t, s.Files, 1, s.Unavailable)
		assert.Nil(t, s.Policy, "a project's policy is not for Apps")
		assert.NotContains(t, s.Files[0].Content, "X-Tyk-Project", "a gateway without projects refuses it")
		assert.Contains(t, s.Files[0].Content, "X-Tyk-Agent-Type")
		assert.Equal(t, s.AgentType == models.AgentTypeClaudeCode, strings.Contains(s.Files[0].Content, "HINT_HEADERS"))
		assert.NotContains(t, s.Files[0].Content, "tyk-ai")
		assert.Empty(t, s.SignInCommand)
		assert.Empty(t, s.SetupCommand)
		assert.Empty(t, s.Project)
		assert.NotContains(t, warningText(s), "long-lived")
		assert.NotContains(t, warningText(s), "Microgateway")
	}
	assert.Equal(t, "ANTHROPIC_AUTH_TOKEN", claude.KeyEnv)
	assert.Equal(t, "TYK_API_KEY", codex.KeyEnv)

	// One for the whole Studio is followed, but not its project header.
	_, err := f.packs.Create("all", "All", "")
	require.NoError(t, err)
	assign := func(policy string) {
		_, err := f.packs.Publish("all", []byte(policy), 1, policyEmitters.AgentTypes()...)
		require.NoError(t, err)
		_, err = f.packs.Assign(models.AgentTypeClaudeCode, nil, "all", policyEmitters.AgentTypes()...)
		require.NoError(t, err)
	}
	assign(`{"schema_version":1,"headers":{"project":true,"agent_type":true}}`)
	claude, codex = f.setups(t)
	require.NotNil(t, claude.Policy)
	assert.Equal(t, "all", claude.Policy.PackID)
	assert.Nil(t, codex.Policy)
	require.Len(t, claude.Files, 1, claude.Unavailable)
	assert.NotContains(t, claude.Files[0].Content, "X-Tyk-Project")
	assign(`{"schema_version":1,"credential":{"mode":"helper"}}`)
	claude, _ = f.setups(t)
	assert.Contains(t, claude.Unavailable, "The policy needs sign-in")
}

func TestAgentSetupPicksProvider(t *testing.T) {
	f := newSetupFixture(t)
	f.provider(t, "A", models.ANTHROPIC)
	bedrock := f.provider(t, "B", models.BEDROCK)
	openAI := f.provider(t, "C", models.OPENAI)

	claude, codex := f.setups(t)
	assert.Len(t, claude.Providers, 2)
	assert.Zero(t, claude.ProviderID, "the user picks")
	assert.Empty(t, claude.Files)
	assert.Equal(t, openAI, codex.ProviderID)

	f.in.ProviderID = openAI
	claude, _ = f.setups(t)
	assert.Zero(t, claude.ProviderID, "the wrong format")

	f.in.ProviderID = bedrock
	claude, codex = f.setups(t)
	require.Len(t, claude.Files, 1)
	assert.Contains(t, claude.Files[0].Content, `"https://gw.example.com/anthropic/b"`)
	assert.Contains(t, claude.SetupCommand, fmt.Sprintf(" --project ALPHA --provider %d", bedrock))
	assert.NotContains(t, codex.SetupCommand, "--provider")
	assert.Equal(t, openAI, codex.ProviderID)

	f.in.GatewayURL = ""
	claude, codex = f.setups(t)
	assert.Contains(t, claude.Unavailable, "PROXY_URL")
	assert.Contains(t, codex.Unavailable, "PROXY_URL")
}

// A policy keeps all it says, and only gets what it leaves open.
func TestAgentSetupWithPolicy(t *testing.T) {
	f := newSetupFixture(t)
	f.provider(t, "Claude", models.ANTHROPIC)
	f.assign(t, `{"schema_version":1,"permissions":{"deny":["shell:curl *"]},"models":{"default":"claude-opus-5-6"}}`)
	claude, codex := f.setups(t)
	assert.Equal(t, &SetupPolicy{PackID: "p", PackVersion: "1", Locked: []string{}}, claude.Policy)
	require.Len(t, claude.Files, 1)
	for _, want := range []string{"claude-opus-5-6", "Bash(curl *)", "https://gw.example.com/llm/call/claude", "tyk-ai token"} {
		assert.Contains(t, claude.Files[0].Content, want)
	}
	assert.NotContains(t, claude.Files[0].Content, "X-Tyk-Project", "the policy sets no headers")
	assert.NotContains(t, claude.Files[0].Content, "HINT_HEADERS", "the policy sets no headers")
	assert.NotEmpty(t, codex.Unavailable)

	f.assign(t, `{"schema_version":1,"headers":{"hints":true}}`)
	claude, _ = f.setups(t)
	require.Len(t, claude.Files, 1)
	assert.Contains(t, claude.Files[0].Content, `"CLAUDE_CODE_GATEWAY_HINT_HEADERS": "1"`)
	assert.False(t, warnsOfHints(claude))

	// Its own address and credential win.
	f.assign(t, `{"schema_version":1,"credential":{"mode":"static"},"gateway":{"base_urls":{"anthropic":"https://own.example.com/a"}}}`)
	claude, _ = f.setups(t)
	assert.Empty(t, claude.Providers)
	assert.Empty(t, claude.SignInCommand)
	require.Len(t, claude.Files, 1)
	assert.Contains(t, claude.Files[0].Content, "https://own.example.com/a")
	assert.NotContains(t, claude.Files[0].Content, "apiKeyHelper")
	assert.Equal(t, "ANTHROPIC_AUTH_TOKEN", claude.KeyEnv)
	assert.Contains(t, warningText(claude), "asks for a long-lived key, although sign-in is available")
	assert.NotContains(t, warningText(claude), "environment variable", "KeyEnv says it")

	// The other vendor's default model is left out.
	f.assign(t, `{"schema_version":1,"models":{"default":"gpt-5.6-luna"}}`)
	claude, _ = f.setups(t)
	require.Len(t, claude.Files, 1)
	assert.NotContains(t, claude.Files[0].Content, "gpt-5.6-luna")

	// After the gateway login the agent needs no address.
	f.in.ProviderIDs = nil
	f.assign(t, `{"schema_version":1,"credential":{"mode":"gateway_login"}}`)
	claude, _ = f.setups(t)
	require.Len(t, claude.Files, 1)
	assert.Contains(t, claude.Files[0].Content, "https://studio.example.com/x/claude-code")
	assert.Empty(t, claude.SignInCommand)
}

// Where the policy has nothing for an agent that the user could fill in, that
// agent has no setup. The other one has.
func TestAgentSetupPolicyWithoutAgent(t *testing.T) {
	f := newSetupFixture(t)
	f.provider(t, "Claude", models.ANTHROPIC)
	f.provider(t, "GPT", models.OPENAI)
	f.assign(t, `{"schema_version":1,"credential":{"mode":"oauth"}}`)
	claude, codex := f.setups(t)
	assert.Contains(t, claude.Unavailable, "sign-in that Claude Code does not have")
	assert.Empty(t, claude.Files)
	assert.Len(t, codex.Files, 1, codex.Unavailable)

	// Written directly, because the Community Edition publishes no locks.
	lock := func(version, credential string) {
		require.NoError(t, f.db.Create(&models.PolicyPackVersion{PackID: "p", Version: version, Checksum: "sha256:" + version, PublishedBy: 1, PublishedAt: time.Now(),
			Content: `{"schema_version":1,"credential":{"mode":"` + credential + `"},"gateway":{"enforcement":"lock","base_urls":{"openai_responses":"https://own.example.com/v1"}}}`}).Error)
		require.NoError(t, f.db.Model(&models.PolicyPack{}).Where("id = ?", "p").Update("current_version", version).Error)
	}
	lock("8", "helper")
	claude, codex = f.setups(t)
	assert.Equal(t, []string{"gateway"}, claude.Policy.Locked)
	assert.Contains(t, claude.Unavailable, "has no address for Claude Code")
	assert.Empty(t, claude.Providers, "the user does not choose what the policy locks")
	require.Len(t, codex.Files, 1, codex.Unavailable)
	assert.Contains(t, codex.Files[0].Content, "https://own.example.com/v1")

	// The gateway login needs no address.
	lock("9", "gateway_login")
	claude, _ = f.setups(t)
	require.Len(t, claude.Files, 1, claude.Unavailable)
	assert.Contains(t, claude.Files[0].Content, `"forceLoginGatewayUrl": "https://studio.example.com/x/claude-code"`)
}

func TestAgentSetupUnavailable(t *testing.T) {
	f := newSetupFixture(t)
	f.provider(t, "Claude", models.ANTHROPIC)
	f.provider(t, "GPT", models.OPENAI)

	f.in.StudioURL = "http://studio.example.com"
	claude, _ := f.setups(t)
	assert.Contains(t, claude.Unavailable, "must use https")
	f.in.StudioURL = "https://studio.example.com"

	// Without sign-in the user brings a key, unless the policy needs sign-in.
	require.NoError(t, f.db.Where("agent_type = ?", models.AgentTypeCodex).Delete(&models.OAuthClient{}).Error)
	claude, codex := f.setups(t)
	assert.Contains(t, warningText(claude), "needs a Microgateway address")
	assert.NotContains(t, warningText(claude), "in the machine file")
	assert.Empty(t, claude.KeyEnv)
	assert.Equal(t, "TYK_API_KEY", codex.KeyEnv)
	require.Len(t, codex.Files, 1)
	assert.Contains(t, codex.Files[0].Content, "env_key = 'TYK_API_KEY'")
	assert.NotContains(t, codex.Files[0].Content, "tyk-ai")
	assert.Empty(t, codex.SignInCommand)
	assert.Empty(t, codex.SetupCommand, "tyk-ai setup signs in")
	assert.NotContains(t, warningText(codex), "environment variable", "KeyEnv says it")
	assert.NotContains(t, warningText(codex), "Microgateway")
	assert.NotContains(t, warningText(codex), "long-lived")
	f.assign(t, `{"schema_version":1,"credential":{"mode":"helper"}}`)
	_, codex = f.setups(t)
	assert.Contains(t, codex.Unavailable, "The policy needs sign-in")
	require.NoError(t, f.db.Where("1 = 1").Delete(&models.AgentPolicyAssignment{}).Error)

	// With a key the files do not need Studio's address, but the command does.
	f.assign(t, `{"schema_version":1,"credential":{"mode":"static"}}`)
	claude, _ = f.setups(t)
	assert.NotEmpty(t, claude.SetupCommand)
	f.in.StudioURL = "http://studio.example.com"
	claude, _ = f.setups(t)
	assert.Len(t, claude.Files, 1, claude.Unavailable)
	assert.Empty(t, claude.SetupCommand)
	f.in.StudioURL = "https://studio.example.com"
	require.NoError(t, f.db.Where("1 = 1").Delete(&models.AgentPolicyAssignment{}).Error)

	// A policy that cannot be read is an error, not "no policy".
	require.NoError(t, f.db.Create(&models.AgentPolicyAssignment{AgentType: models.AgentTypeCodex, PackID: "gone", PackVersion: "1"}).Error)
	_, err := AgentSetups(f.db, f.in)
	require.ErrorIs(t, err, models.ErrAgentPolicyNotPublished)
}
