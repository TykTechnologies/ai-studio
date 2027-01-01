package services

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

// Claude Code has a sandbox and OpenCode has none, so it can still do what
// this forbids.
const policySandbox = `{"schema_version":1,"sandbox":{"mode":"workspace_write","enforcement":"lock"}}`

func previewInput(in PolicyPreviewInput) PolicyPreviewInput {
	in.StudioURL, in.SignInURL = exampleStudio, exampleSignIn
	return in
}

func agentTypes(p *PolicyPreview) (out []string) {
	for _, a := range p.Agents {
		out = append(out, a.AgentType)
	}
	return out
}

func TestPolicyPreview(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	draft := `{"schema_version":1,"permissions":{"deny":["shell:rm *","shell:curl *"]},"headers":{"project":true},"gateway":{"base_urls":{"anthropic":"https://gw.example.com/a","openai_responses":"https://gw.example.com/v1"}}}`

	// A new pack: everything is a change, and nothing is assigned.
	p, err := s.Preview("eng", previewInput(PolicyPreviewInput{Policy: []byte(draft), ProjectID: &project.ID}))
	require.NoError(t, err)
	require.Equal(t, []string{models.AgentTypeClaudeCode, models.AgentTypeCodex, models.AgentTypeCopilot, models.AgentTypeGeminiCLI, models.AgentTypeGrokBuild, models.AgentTypeOpenCode}, agentTypes(p))
	assert.Empty(t, p.CurrentVersion)
	delivery, note := map[string]emit.Delivery{models.AgentTypeClaudeCode: emit.Served, models.AgentTypeCodex: emit.Served, models.AgentTypeOpenCode: emit.Machine}, ""
	if !config.IsEnterprise() {
		delivery, note = map[string]emit.Delivery{models.AgentTypeClaudeCode: emit.User, models.AgentTypeCodex: emit.User, models.AgentTypeOpenCode: emit.User}, CommunityPolicyNote
	}
	assert.Equal(t, note, p.Note)
	assert.Len(t, p.Checksum, 64)
	if config.IsEnterprise() {
		// Studio does not serve Copilot its settings, and on a machine it has
		// no gateway, refuses in CI what no rule allows, and runs no extensions of
		// the user's own.
		a := p.Agents[2]
		assert.Equal(t, emit.Machine, a.Delivery)
		require.Len(t, a.Files, 1)
		assert.Equal(t, "managed-settings.json", a.Files[0].Name)
		assert.Contains(t, a.Files[0].Unchecked, "GitHub publishes no schema")
		assert.Len(t, a.MayFail, 3)
		assert.True(t, a.NeedsConfirmation)
		// Nor Gemini CLI, whose gateway is in no file.
		a = p.Agents[3]
		assert.Equal(t, emit.Machine, a.Delivery)
		require.Len(t, a.Files, 1)
		assert.Equal(t, "policies/tyk.toml", a.Files[0].Name)
		assert.False(t, a.NeedsConfirmation)
	}
	grok := p.Agents[4]
	assert.Empty(t, grok.Files, "it only gets tool rules")
	assert.NotEmpty(t, grok.Warnings)
	assert.Empty(t, grok.Refused)
	for _, a := range slices.Delete(slices.Clone(p.Agents), 2, 5) {
		assert.Equal(t, delivery[a.AgentType], a.Delivery, a.AgentType)
		assert.NotEmpty(t, a.Files, a.AgentType)
		assert.NotEmpty(t, a.Changes, a.AgentType)
		assert.False(t, a.Assigned || a.NeedsConfirmation, a.AgentType)
		assert.Empty(t, a.Refused, a.AgentType)
		var content string
		for _, f := range a.Files {
			content += f.Content
		}
		assert.Contains(t, content, "ALPHA", "%s: the project's code", a.AgentType)
	}

	// Another order is no change for Claude Code.
	_, err = s.Publish("eng", []byte(draft), 1)
	require.NoError(t, err)
	_, err = s.Assign("", &project.ID, "eng", models.AgentTypeCopilot)
	require.NoError(t, err)
	p, err = s.Preview("eng", previewInput(PolicyPreviewInput{
		Policy:     []byte(`{"schema_version":1,"permissions":{"deny":["shell:curl *","shell:rm *","shell:wget *"]},"headers":{"project":true},"gateway":{"base_urls":{"anthropic":"https://gw.example.com/a","openai_responses":"https://gw.example.com/v1"}}}`),
		AgentTypes: []string{models.AgentTypeClaudeCode, models.AgentTypeCodex}, Delivery: emit.User}))
	require.NoError(t, err)
	assert.Equal(t, "1", p.CurrentVersion)
	require.Len(t, p.Agents, 2)
	assert.True(t, p.Agents[0].Assigned && p.Agents[1].Assigned, "through the project")
	assert.Equal(t, emit.User, p.Agents[0].Delivery)
	assert.Equal(t, []emit.Change{
		{Kind: emit.Added, File: "settings.json", Path: []string{"permissions", "deny"}, List: emit.Union, New: "Bash(wget *)"},
		{Kind: emit.Added, File: "settings.json", Path: []string{"permissions", "deny"}, List: emit.Union, New: "PowerShell(wget *)"},
	}, p.Agents[0].Changes)

	// The current version, and one by its number.
	p, err = s.Preview("eng", previewInput(PolicyPreviewInput{}))
	require.NoError(t, err)
	assert.Equal(t, "1", p.Version)
	for _, a := range p.Agents {
		assert.Empty(t, a.Changes, a.AgentType)
	}
	_, err = s.Publish("eng", []byte(`{"schema_version":1}`), 1)
	require.NoError(t, err)
	p, err = s.Preview("eng", previewInput(PolicyPreviewInput{Version: "1"}))
	require.NoError(t, err)
	assert.Equal(t, "2", p.CurrentVersion)
	assert.NotEmpty(t, p.Agents[0].Changes, "what a rollback changes")

	// A type without settings is shown where the pack is assigned to it.
	_, err = s.Assign(models.AgentTypeGeneric, nil, "eng")
	require.NoError(t, err)
	p, err = s.Preview("eng", previewInput(PolicyPreviewInput{}))
	require.NoError(t, err)
	require.Len(t, p.Agents, 7)
	assert.Equal(t, strings.TrimSpace(note+" "+WholeProjectNote), p.Note, "it is assigned to a project too")
	for _, a := range p.Agents {
		if a.AgentType == models.AgentTypeGeneric {
			assert.Equal(t, emit.ErrNoEmitter.Error(), a.Refused)
			assert.False(t, a.NeedsConfirmation, "nothing is locked")
		}
	}

	var versions int64
	require.NoError(t, db.Model(&models.PolicyPackVersion{}).Count(&versions).Error)
	assert.EqualValues(t, 2, versions, "a preview stores nothing")

	_, err = s.Create("empty", "Empty", "")
	require.NoError(t, err)
	missing := uint(999)
	var input *PolicyPackInputError
	for name, c := range map[string]struct {
		id string
		in PolicyPreviewInput
	}{
		"nothing published":  {"empty", PolicyPreviewInput{}},
		"both":               {"eng", PolicyPreviewInput{Policy: []byte(draft), Version: "1"}},
		"no such delivery":   {"eng", PolicyPreviewInput{Delivery: "mail"}},
		"no such agent type": {"eng", PolicyPreviewInput{AgentTypes: []string{"nope"}}},
		"no such project":    {"eng", PolicyPreviewInput{ProjectID: &missing}},
	} {
		_, err := s.Preview(c.id, previewInput(c.in))
		assert.ErrorAs(t, err, &input, name)
	}
	_, err = s.Preview("nope", previewInput(PolicyPreviewInput{}))
	assert.ErrorIs(t, err, ErrPolicyPackNotFound)
	_, err = s.Preview("eng", previewInput(PolicyPreviewInput{Version: "9"}))
	assert.ErrorIs(t, err, ErrPolicyPackVersionNotFound)
}

// needed returns the agent types that a *PolicyConfirmationError names.
func needed(t *testing.T, err error) (out []string) {
	t.Helper()
	var confirm *PolicyConfirmationError
	require.ErrorAs(t, err, &confirm)
	for _, r := range confirm.Reports {
		assert.True(t, r.NeedsConfirmation && (len(r.NotEnforced)+len(r.MayFail) > 0 || r.Refused != ""), r.AgentType)
		assert.Contains(t, err.Error(), r.AgentType)
		out = append(out, r.AgentType)
	}
	return out
}

// Served settings do with it, so it can be published, but the policy helper's
// do not, and the preview says so.
func TestPolicyPreview_LockedGatewayWithoutURL(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("locks need the Enterprise Edition")
	}
	db := pgtest.OpenSQLite(t)
	s, _ := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	p, err := s.Preview("eng", previewInput(PolicyPreviewInput{
		Policy: []byte(`{"schema_version":1,"gateway":{"enforcement":"lock","base_urls":{"openai_responses":"https://gw.example.com/v1"}}}`)}))
	require.NoError(t, err)
	about := func(a AgentPolicyPreview) bool {
		return slices.ContainsFunc(a.Warnings, func(w emit.Warning) bool {
			return w.Code == emit.WarnRequires && strings.Contains(w.Message, "tyk-ai-policy, Claude Code does not start")
		})
	}
	for _, a := range p.Agents {
		assert.Equal(t, a.AgentType == models.AgentTypeClaudeCode, about(a), a.AgentType)
	}
	assert.Empty(t, p.Agents[0].Refused)
	assert.False(t, p.Agents[0].NeedsConfirmation)
}

// Without the edition's check of locks, for both editions.
func TestPolicyConfirmation(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("only the Enterprise Edition has locks and serves settings")
	}
	id := uint(4)
	claude, codex, copilot, geminiCLI, grok, opencode, generic := models.AgentTypeClaudeCode, models.AgentTypeCodex, models.AgentTypeCopilot, models.AgentTypeGeminiCLI, models.AgentTypeGrokBuild, models.AgentTypeOpenCode, models.AgentTypeGeneric
	const sandbox, allowed = policySandbox, `{"schema_version":1,"models":{"allow":["claude-opus-5-6"],"enforcement":"lock"}}`
	for name, c := range map[string]struct {
		policy      string
		assignments []models.AgentPolicyAssignment
		confirmed   []string
		want        []string
	}{
		"not assigned":             {sandbox, nil, nil, nil},
		"enforced":                 {allowed, []models.AgentPolicyAssignment{{AgentType: claude}}, nil, nil},
		"not enforced":             {allowed, []models.AgentPolicyAssignment{{AgentType: claude}, {AgentType: codex}}, nil, []string{codex}},
		"the user can loosen it":   {sandbox, []models.AgentPolicyAssignment{{AgentType: claude}}, nil, []string{claude}},
		"confirmed":                {sandbox, []models.AgentPolicyAssignment{{AgentType: codex}}, []string{codex}, nil},
		"another one is confirmed": {sandbox, []models.AgentPolicyAssignment{{AgentType: codex}}, []string{claude}, []string{codex}},
		"a whole project":          {allowed, []models.AgentPolicyAssignment{{ProjectID: &id}}, nil, []string{codex, copilot, geminiCLI, grok, opencode}},
		"OpenCode":                 {sandbox, []models.AgentPolicyAssignment{{AgentType: opencode}}, nil, []string{opencode}},
		"no settings at all":       {sandbox, []models.AgentPolicyAssignment{{AgentType: generic}}, nil, []string{generic}},
		"a default": {`{"schema_version":1,"sandbox":{"mode":"workspace_write"},"mcp":{"allow":[{"name":"a"}]}}`,
			[]models.AgentPolicyAssignment{{ProjectID: &id}, {AgentType: generic}}, nil, []string{copilot, geminiCLI}},
		"tool rules": {`{"schema_version":1,"tool_rules":{"enforcement":"lock","rules":[{"id":"r","rule":"shell:rm *","outcome":"deny"}]}}`,
			[]models.AgentPolicyAssignment{{AgentType: copilot}}, nil, []string{copilot}},
		"off forbids nothing": {`{"schema_version":1,"sandbox":{"mode":"off","enforcement":"lock"}}`,
			[]models.AgentPolicyAssignment{{ProjectID: &id}}, nil, nil},
		"another section is locked": {`{"schema_version":1,"sandbox":{"mode":"workspace_write"},"permissions":{"deny":["shell:curl *"],"enforcement":"lock"}}`,
			[]models.AgentPolicyAssignment{{ProjectID: &id}}, nil, []string{copilot, geminiCLI, grok}},
		"may not work": {`{"schema_version":1,"permissions":{"deny":["read:.env"],"enforcement":"lock"}}`,
			[]models.AgentPolicyAssignment{{ProjectID: &id}}, nil, []string{codex, copilot, geminiCLI, grok, opencode}},
		"may not work, without a lock": {`{"schema_version":1,"permissions":{"deny":["read:.env"]}}`,
			[]models.AgentPolicyAssignment{{AgentType: claude}, {AgentType: codex}}, nil, []string{codex}},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkConfirmed(c.assignments, c.confirmed, &models.PolicyPackVersion{Content: c.policy})
			if c.want == nil {
				assert.NoError(t, err)
				return
			}
			assert.Equal(t, c.want, needed(t, err))
		})
	}
}

// Every warning about a restriction in a locked section either asks for a
// confirmation or does not. A new code or a new warning has to be put on one
// side here.
func TestPolicyConfirmation_EveryWarning(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("only the Enterprise Edition has locks")
	}
	const notEnforced, notLockable, partial, alwaysLocked, requires, mayFail = emit.WarnNotEnforced, emit.WarnNotLockable, emit.WarnPartial, emit.WarnAlwaysLocked, emit.WarnRequires, emit.WarnMayFail
	codes := map[emit.WarningCode]bool{
		notEnforced: true, notLockable: true,
		partial: false, alwaysLocked: false, requires: false,
		// It does if the section is locked, also about a field that restricts
		// nothing: see TestPolicyConfirmation_OpenCodeGateway.
		emit.WarnExposes:     true,
		emit.WarnUnsupported: false, emit.WarnIgnored: false, emit.WarnUnsupportedVersion: false,
		emit.WarnNotWritten: false, emit.WarnRecommended: false, mayFail: true,
	}
	file, err := parser.ParseFile(token.NewFileSet(), "../pkg/agentpolicy/emit/emit.go", nil, 0)
	require.NoError(t, err)
	declared := 0
	ast.Inspect(file, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok || v.Type == nil {
			return true
		}
		if name, ok := v.Type.(*ast.Ident); !ok || name.Name != "WarningCode" {
			return true
		}
		declared++
		code, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
		require.NoError(t, err)
		want, ok := codes[emit.WarningCode(code)]
		assert.True(t, ok, "%s: does it ask for a confirmation?", code)
		assert.Equal(t, want, unenforced(emit.WarningCode(code)) || emit.WarningCode(code) == emit.WarnExposes || emit.WarningCode(code) == mayFail, code)
		return true
	})
	assert.Equal(t, len(codes), declared)

	type warnings map[emit.Field][]emit.WarningCode
	const mode, hosts, noHosts = "sandbox.mode", "sandbox.network.allow", "sandbox.network.deny"
	const network = `,"network":{"allow":["a.example.com"],"deny":["b.example.com"]}`
	for sections, want := range map[string]map[string]warnings{
		`"sandbox":{"enforcement":"lock","mode":"workspace_write"}`: {
			"claude_code": {mode: {notLockable, requires}},
			"codex":       {mode: {notLockable, requires, partial, mayFail}},
			"opencode":    {mode: {notEnforced}},
			"copilot":     {mode: {requires}},
			"gemini_cli":  {mode: {notEnforced}},
		},
		`"sandbox":{"enforcement":"lock","mode":"read_only"` + network + `}`: {
			"claude_code": {mode: {notLockable, requires, notEnforced}},
			"codex":       {mode: {notLockable, requires, mayFail}, hosts: {emit.WarnNotWritten}, noHosts: {emit.WarnNotWritten}},
			"opencode":    {mode: {notEnforced}, hosts: {notEnforced}, noHosts: {notEnforced}},
			"copilot":     {mode: {requires, notEnforced}, hosts: {notEnforced}, noHosts: {partial, notEnforced}},
			"gemini_cli":  {mode: {notEnforced}, hosts: {notEnforced}, noHosts: {notEnforced}},
		},
		`"sandbox":{"enforcement":"lock","mode":"off"` + network + `}`: {
			"claude_code": {hosts: {notEnforced}, noHosts: {notEnforced}},
			"codex":       {hosts: {notEnforced}, noHosts: {notEnforced}},
			"opencode":    {hosts: {notEnforced}, noHosts: {notEnforced}},
			"copilot":     {hosts: {notEnforced}, noHosts: {notEnforced}},
			"gemini_cli":  {hosts: {notEnforced}, noHosts: {notEnforced}},
		},
		`"sandbox":{"enforcement":"lock","mode":"workspace_write","network":{"deny":["b.example.com"]}}`: {
			"claude_code": {mode: {notLockable, requires}, noHosts: {notLockable}},
			"codex":       {mode: {notLockable, requires, mayFail}},
			"opencode":    {mode: {notEnforced}, noHosts: {notEnforced}},
			"copilot":     {mode: {requires}, noHosts: {partial, notEnforced}},
			"gemini_cli":  {mode: {notEnforced}, noHosts: {notEnforced}},
		},
		`"mcp":{"enforcement":"lock","allow":[{"name":"a"}]}`: {
			"claude_code": {"mcp.allow": {notEnforced}},
			"codex":       {"mcp.allow": {notEnforced}},
			"opencode":    {"mcp.allow": {notEnforced}},
			"copilot":     {"mcp.allow": {notEnforced, notEnforced}},
			"gemini_cli":  {"mcp.allow": {notEnforced, mayFail, requires}},
		},
		`"mcp":{"enforcement":"lock","allow":[{"name":"a"},{"url":"https://b.example.com/*"}]}`: {
			"claude_code": {"mcp.allow": {notEnforced}},
			"codex":       {"mcp.allow": {notEnforced, partial}},
			"opencode":    {"mcp.allow": {notEnforced, partial}},
			"copilot":     {"mcp.allow": {notEnforced, notEnforced}},
			"gemini_cli":  {"mcp.allow": {notEnforced, partial, mayFail, requires}},
		},
		`"mcp":{"enforcement":"lock","allow":[{"name":"a"},{"url":"https://b.example.com/*"},{"command":["c"]}]}`: {
			"claude_code": {"mcp.allow": {partial}},
			"codex":       {"mcp.allow": {notEnforced, partial, partial}},
			"opencode":    {"mcp.allow": {notEnforced, partial, partial}},
			"copilot":     {"mcp.allow": {partial, notEnforced}},
			"gemini_cli":  {"mcp.allow": {notEnforced, partial, partial, mayFail, requires}},
		},
		`"mcp":{"enforcement":"lock","allow":[{"url":"https://b.example.com/*"}],"deny":[{"url":"https://b.example.com/x"}]}`: {
			"claude_code": {},
			"codex":       {"mcp.allow": {partial}, "mcp.deny": {emit.WarnUnsupported}},
			"opencode":    {"mcp.allow": {partial}, "mcp.deny": {emit.WarnNotWritten}},
			"copilot":     {"mcp.allow": {notEnforced}},
			"gemini_cli":  {"mcp.allow": {partial}, "mcp.deny": {emit.WarnNotWritten}},
		},
		// With an allowlist, another name only gets the user what the list allows.
		`"mcp":{"enforcement":"lock","allow":[{"url":"https://b.example.com/*"}],"deny":[{"name":"a"}]}`: {
			"claude_code": {},
			"codex":       {"mcp.allow": {partial}, "mcp.deny": {emit.WarnUnsupported}},
			"opencode":    {"mcp.allow": {partial}},
			"copilot":     {"mcp.allow": {notEnforced}},
			"gemini_cli":  {"mcp.allow": {partial}, "mcp.deny": {requires}},
		},
		`"mcp":{"enforcement":"lock","deny":[{"name":"a"}]}`: {
			"claude_code": {"mcp.deny": {notEnforced}},
			"codex":       {"mcp.deny": {notEnforced}},
			"opencode":    {"mcp.deny": {notEnforced}},
			"copilot":     {"mcp.deny": {notEnforced}},
			"gemini_cli":  {"mcp.deny": {notEnforced, requires}},
		},
		`"mcp":{"enforcement":"lock","deny":[{"url":"https://b.example.com/*"}]}`: {
			"claude_code": {},
			"codex":       {"mcp.deny": {notEnforced}},
			"opencode":    {"mcp.deny": {notEnforced}},
			"copilot":     {},
			"gemini_cli":  {"mcp.deny": {notEnforced}},
		},
		`"models":{"enforcement":"lock","allow":["claude-opus-5-6","best"],"deny":["claude-opus-5"]}`: {
			"claude_code": {"models.allow": {partial}, "models.deny": {partial}},
			"codex":       {"models.allow": {notEnforced}, "models.deny": {notEnforced}},
			"opencode":    {"models.allow": {notEnforced}, "models.deny": {notEnforced}},
			"copilot":     {"models.allow": {notEnforced}, "models.deny": {notEnforced}},
			"gemini_cli":  {"models.allow": {notEnforced}, "models.deny": {notEnforced}},
		},
		`"permissions":{"enforcement":"lock","ask":["shell:git push *"],"deny":["read:.env","mcp:jira/delete_*"]}`: {
			"claude_code": {},
			"codex":       {"permissions.deny": {notEnforced, partial, mayFail}},
			"opencode":    {"permissions.ask": {requires}, "permissions.deny": {notEnforced, partial, requires}},
			"copilot":     {"permissions.ask": {mayFail}, "permissions.deny": {notEnforced, requires, requires, mayFail}},
		},
		// Gemini CLI has no rule for some tools of a server (TestLockedEntries).
		`"permissions":{"enforcement":"lock","ask":["shell:git push *"],"deny":["read:.env","mcp:jira/delete"]}`: {
			"gemini_cli": {"permissions.ask": {requires, mayFail}, "permissions.deny": {notEnforced, partial, notEnforced}},
		},
	} {
		for agentType, want := range want {
			policy, err := agentpolicy.Parse([]byte(`{"schema_version":1,` + sections + `}`))
			require.NoError(t, err)
			r, _ := reportPolicy(emit.Input{
				Policy: policy, AgentType: agentType, Delivery: policyDelivery(agentType),
				AgentSlug: models.AgentTypeSlug(agentType), StudioURL: exampleStudio, SignInURL: exampleSignIn(agentType),
			})
			require.Empty(t, r.Refused, "%s: %s", agentType, sections)
			got, counted := warnings{}, false
			for _, w := range r.Warnings {
				counted = counted || w.Code == mayFail
				if emit.Restricts(w.Field, policy) {
					got[w.Field] = append(got[w.Field], w.Code)
					counted = counted || codes[w.Code]
					assert.Equal(t, codes[w.Code], slices.Contains(r.NotEnforced, w) || slices.Contains(r.MayFail, w), "%s: %s: %+v", agentType, sections, w)
				}
			}
			assert.Equal(t, want, got, "%s: %s", agentType, sections)
			assert.Equal(t, counted, r.NeedsConfirmation, "%s: %s", agentType, sections)
		}
	}
}

// On a machine with the token helper, the admin accepts that the user can still
// sign in to a personal account. The gateway login refuses that.
func TestPolicyConfirmation_LockedHelper(t *testing.T) {
	report := func(mode, enforcement string, d emit.Delivery) AgentPolicyReport {
		policy, err := agentpolicy.Parse([]byte(`{"schema_version":1,"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://gw.example.com/a"}},
			"credential":{"enforcement":"` + enforcement + `","mode":"` + mode + `"}}`))
		require.NoError(t, err)
		claude := models.AgentTypeClaudeCode
		r, _ := reportPolicy(emit.Input{
			Policy: policy, AgentType: claude, Delivery: d,
			AgentSlug: models.AgentTypeSlug(claude), StudioURL: exampleStudio, SignInURL: exampleSignIn(claude),
		})
		require.Empty(t, r.Refused)
		return r
	}
	r := report("helper", "lock", emit.Machine)
	assert.True(t, r.NeedsConfirmation)
	assert.True(t, slices.ContainsFunc(r.NotEnforced, func(w emit.Warning) bool {
		return w.Field == "credential.mode" && strings.Contains(w.Message, "personal sign-in")
	}))
	assert.False(t, report("helper", "default", emit.Machine).NeedsConfirmation)
	assert.False(t, report("helper", "lock", emit.Served).NeedsConfirmation)
	assert.False(t, report("gateway_login", "lock", emit.Machine).NeedsConfirmation)
}

func TestPolicyConfirmation_Lifecycle(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("locks need the Enterprise Edition")
	}
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	require.NoError(t, models.EnsureSignInClients(db))
	for _, id := range []string{"eng", "other"} {
		_, err := s.Create(id, id, "")
		require.NoError(t, err)
	}
	codex := models.AgentTypeCodex
	state := func() []any {
		var packs []models.PolicyPack
		var assignments []models.AgentPolicyAssignment
		var versions int64
		require.NoError(t, db.Order("id").Find(&packs).Error)
		require.NoError(t, db.Order("id").Find(&assignments).Error)
		require.NoError(t, db.Model(&models.PolicyPackVersion{}).Count(&versions).Error)
		return []any{packs, assignments, versions}
	}
	// step runs one that needs types confirmed: without all, nothing changes.
	step := func(name string, types []string, run func(confirmed ...string) error) {
		t.Helper()
		before := state()
		assert.Equal(t, types, needed(t, run()), name)
		assert.Equal(t, types[1:], needed(t, run(types[0])), name)
		assert.Equal(t, before, state(), name)
		require.NoError(t, run(types...), name)
	}
	all := []string{models.AgentTypeClaudeCode, codex, models.AgentTypeCopilot, models.AgentTypeGeminiCLI, models.AgentTypeGrokBuild, models.AgentTypeOpenCode}
	_, err := s.Publish("eng", []byte(policySandbox), 1)
	require.NoError(t, err, "assigned nowhere")
	step("assign", all, func(c ...string) error { _, err := s.Assign("", &project.ID, "eng", c...); return err })
	assignClient := func(c ...string) error {
		_, err := NewSignInClientService(db).AssignPolicy(codex, nil, "eng", "1", c...)
		return err
	}
	before := state()
	assert.Equal(t, []string{codex}, needed(t, assignClient()))
	assert.Equal(t, before, state())
	require.NoError(t, assignClient(codex))
	step("publish", all, func(c ...string) error { _, err := s.Publish("eng", []byte(policySandbox), 1, c...); return err })
	step("roll back", all, func(c ...string) error { _, _, err := s.Rollback("eng", "1", 1, c...); return err })

	p, err := s.Preview("eng", previewInput(PolicyPreviewInput{Policy: []byte(policySandbox)}))
	require.NoError(t, err)
	for _, a := range p.Agents {
		assert.True(t, a.NeedsConfirmation, "%s: the preview says so before", a.AgentType)
	}
}

// An assignment to OpenCode counts like any other.
func TestPolicyPreview_OpenCodeAssignment(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("locks need the Enterprise Edition")
	}
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(`{"schema_version":1}`), 1)
	require.NoError(t, err)
	opencode := models.AgentTypeOpenCode
	existing := []models.AgentPolicyAssignment{
		{AgentType: opencode, PackID: "eng", PackVersion: "1"},
		{AgentType: opencode, ProjectID: &project.ID, PackID: "eng", PackVersion: "1"},
	}
	require.NoError(t, db.Create(&existing).Error)

	_, err = s.Publish("eng", []byte(policySandbox), 1)
	assert.Equal(t, []string{opencode}, needed(t, err))
	_, err = s.Publish("eng", []byte(policySandbox), 1, opencode)
	require.NoError(t, err)
	p, err := s.Preview("eng", previewInput(PolicyPreviewInput{AgentTypes: []string{opencode}}))
	require.NoError(t, err)
	assert.True(t, p.Agents[0].Assigned)
	assert.Equal(t, emit.Machine, p.Agents[0].Delivery)
	_, _, err = s.Rollback("eng", "1", 1)
	require.NoError(t, err, "nothing is locked there")
	_, _, err = s.Rollback("eng", "2", 1)
	assert.Equal(t, []string{opencode}, needed(t, err))
	for _, a := range existing {
		_, err = s.Unassign(a.ID)
		require.NoError(t, err)
	}
}

// Nothing locks the gateway or the credential on OpenCode. A policy that locks
// them has to be confirmed, and one that does not says so too.
func TestPolicyConfirmation_OpenCodeGateway(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("only the Enterprise Edition has locks")
	}
	const gateway, credential = "gateway.base_urls.openai_responses", "credential.mode"
	exposed := func(ws []emit.Warning) (out []emit.Field) {
		for _, w := range ws {
			if w.Code == emit.WarnExposes {
				out = append(out, w.Field)
				assert.Contains(t, w.Message, "another address")
			}
		}
		return out
	}
	for _, tc := range []struct {
		gateway, credential string
		notEnforced         []emit.Field
	}{
		{"default", "default", nil},
		{"lock", "default", []emit.Field{gateway}},
		{"default", "lock", []emit.Field{credential}},
		{"lock", "lock", []emit.Field{gateway, credential}},
	} {
		policy, err := agentpolicy.Parse([]byte(`{"schema_version":1,"gateway":{"enforcement":"` + tc.gateway + `","base_urls":{"openai_responses":"https://gw.example.com/v1"}},
			"credential":{"enforcement":"` + tc.credential + `","mode":"helper"}}`))
		require.NoError(t, err)
		for _, agentType := range policyEmitters.AgentTypes() {
			r, _ := reportPolicy(emit.Input{
				Policy: policy, AgentType: agentType, Delivery: policyDelivery(agentType),
				AgentSlug: models.AgentTypeSlug(agentType), StudioURL: exampleStudio, SignInURL: exampleSignIn(agentType),
			})
			switch agentType {
			case models.AgentTypeOpenCode:
			case models.AgentTypeCopilot, models.AgentTypeGeminiCLI, models.AgentTypeGrokBuild:
				// The policy's gateway is not in the settings at all.
				var want []emit.Field
				if tc.gateway == "lock" {
					want = []emit.Field{gateway}
				}
				assert.Equal(t, want, exposed(r.Warnings), "%s, %+v", agentType, tc)
				assert.Equal(t, want, exposed(r.NotEnforced), "%s, %+v", agentType, tc)
				continue
			default:
				assert.Empty(t, exposed(r.Warnings), agentType)
				continue
			}
			assert.ElementsMatch(t, []emit.Field{gateway, credential}, exposed(r.Warnings), "%+v", tc)
			assert.ElementsMatch(t, tc.notEnforced, exposed(r.NotEnforced), "%+v", tc)
			assert.Equal(t, len(tc.notEnforced) > 0, r.NeedsConfirmation, "%+v", tc)
		}
	}
}

// Assigned to a whole project, the pack is in force for every agent type, and
// the ones that get no settings are in a note, not in a confirmation.
func TestPolicyPreview_WholeProject(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("locks need the Enterprise Edition")
	}
	s, project := policyFixture(t, pgtest.OpenSQLite(t))
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(`{"schema_version":1,"models":{"default":"m"}}`), 1)
	require.NoError(t, err)
	generic := PolicyPreviewInput{Policy: []byte(policySandbox), AgentTypes: []string{models.AgentTypeGeneric}}

	p, err := s.Preview("eng", previewInput(generic))
	require.NoError(t, err)
	assert.False(t, p.Agents[0].Assigned)
	assert.True(t, p.Agents[0].NeedsConfirmation, "to assign it to this type")
	assert.Empty(t, p.Note)

	_, err = s.Assign("", &project.ID, "eng", models.AgentTypeCopilot)
	require.NoError(t, err)
	p, err = s.Preview("eng", previewInput(generic))
	require.NoError(t, err)
	assert.True(t, p.Agents[0].Assigned)
	assert.False(t, p.Agents[0].NeedsConfirmation)
	assert.Equal(t, emit.ErrNoEmitter.Error(), p.Agents[0].Refused)
	assert.Contains(t, p.Note, "only these get settings from it: claude_code, codex, copilot, gemini_cli, grok_build, opencode. ")
	assert.Contains(t, p.Note, "AI Studio does not send copilot, gemini_cli, grok_build and opencode their settings")

	// A refused draft takes away the settings of the current version.
	p, err = s.Preview("eng", previewInput(PolicyPreviewInput{AgentTypes: []string{models.AgentTypeCodex},
		Policy: []byte(`{"schema_version":1,"permissions":{"deny":["shell:rm -rf ~"],"enforcement":"lock"}}`)}))
	require.NoError(t, err)
	assert.NotEmpty(t, p.Agents[0].Refused)
	assert.Empty(t, p.Agents[0].Files)
	var model []any
	for _, c := range p.Agents[0].Changes {
		assert.Equal(t, emit.Removed, c.Kind)
		if slices.Equal(c.Path, []string{"model"}) {
			model = append(model, c.Old)
		}
	}
	assert.Equal(t, []any{"m"}, model)
}

// The Community Edition has no sign-in: the preview shows the user's own
// settings, and a policy that needs sign-in has to be confirmed.
func TestPolicyPreview_Community(t *testing.T) {
	if config.IsEnterprise() {
		t.Skip("about the Community Edition")
	}
	s, _ := policyFixture(t, pgtest.OpenSQLite(t))
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	all := []string{models.AgentTypeClaudeCode, models.AgentTypeCodex, models.AgentTypeCopilot, models.AgentTypeOpenCode}
	doc := func(mode string) []byte {
		return []byte(`{"schema_version":1,"credential":{"mode":"` + mode + `"},"gateway":{"base_urls":{"anthropic":"https://gw.example.com/a","openai_responses":"https://gw.example.com/v1"}}}`)
	}

	for _, mode := range []string{"gateway_login", "helper", "oauth"} {
		p, err := s.Preview("eng", previewInput(PolicyPreviewInput{Policy: doc(mode)}))
		require.NoError(t, err)
		require.Equal(t, []string{models.AgentTypeClaudeCode, models.AgentTypeCodex, models.AgentTypeCopilot, models.AgentTypeGeminiCLI, models.AgentTypeGrokBuild, models.AgentTypeOpenCode}, agentTypes(p))
		assert.False(t, p.Agents[4].NeedsConfirmation, "it gets no credential from a policy")
		for _, a := range slices.Delete(slices.Clone(p.Agents), 4, 5) {
			assert.Contains(t, a.Refused, "needs the Enterprise Edition", "%s: %s", mode, a.AgentType)
			assert.True(t, a.NeedsConfirmation, a.AgentType)
			assert.Empty(t, a.Files, a.AgentType)
		}
	}
	p, err := s.Preview("eng", previewInput(PolicyPreviewInput{Policy: doc("static")}))
	require.NoError(t, err)
	for i, file := range map[int]string{0: "settings.json", 1: "config.toml", 2: "providers.json", 5: "opencode.json"} {
		assert.Empty(t, p.Agents[i].Refused)
		require.Len(t, p.Agents[i].Files, 1)
		assert.Equal(t, file, p.Agents[i].Files[0].Name)
	}

	// Assigning and publishing ask first.
	_, err = s.Publish("eng", doc("helper"), 1)
	require.NoError(t, err, "not assigned")
	for _, agentType := range all {
		_, err = s.Assign(agentType, nil, "eng")
		assert.Equal(t, []string{agentType}, needed(t, err))
		_, err = s.Assign(agentType, nil, "eng", agentType)
		require.NoError(t, err)
	}
	_, err = s.Publish("eng", doc("oauth"), 1)
	assert.Equal(t, all, needed(t, err))
	_, err = s.Publish("eng", doc("static"), 1)
	require.NoError(t, err)
	_, _, err = s.Rollback("eng", "1", 1)
	assert.Equal(t, all, needed(t, err))
}

// One policy goes to all agents, but each only gets a default model that its
// wire format is for. Copilot has more than one.
func TestDefaultModelForEachAgent(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  map[string][]emit.WarningCode // an agent type without an entry gets no default
	}{
		{"claude-haiku-5-5", map[string][]emit.WarningCode{models.AgentTypeClaudeCode: nil, models.AgentTypeCopilot: {emit.WarnRequires}}},
		{"gpt-5.6-luna", map[string][]emit.WarningCode{models.AgentTypeCodex: nil, models.AgentTypeCopilot: {emit.WarnRequires}}},
		{"company-default", map[string][]emit.WarningCode{models.AgentTypeClaudeCode: {emit.WarnRequires}, models.AgentTypeCodex: {emit.WarnRequires}, models.AgentTypeCopilot: {emit.WarnRequires}, models.AgentTypeGeminiCLI: {emit.WarnRequires}}},
		{"gemini-2.5-pro", map[string][]emit.WarningCode{models.AgentTypeClaudeCode: {emit.WarnRequires}, models.AgentTypeCodex: {emit.WarnRequires}, models.AgentTypeCopilot: {emit.WarnRequires}, models.AgentTypeGeminiCLI: nil}},
	} {
		policy, err := agentpolicy.Parse([]byte(`{"schema_version":1,"models":{"default":"` + tc.model + `"}}`))
		require.NoError(t, err)
		for _, agentType := range policyEmitters.AgentTypes() {
			for _, delivery := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
				if delivery == emit.Served && (agentType == models.AgentTypeCopilot || agentType == models.AgentTypeGeminiCLI) {
					continue // they have none
				}
				name := tc.model + " " + agentType + " " + string(delivery)
				r, res := reportPolicy(emit.Input{
					Policy: policy, AgentType: agentType, Delivery: delivery,
					AgentSlug: models.AgentTypeSlug(agentType), StudioURL: exampleStudio, SignInURL: exampleSignIn(agentType),
				})
				require.NotNil(t, res, "%s: %s", name, r.Refused)
				written := slices.ContainsFunc(res.Files, func(f emit.File) bool { return strings.Contains(f.Content, tc.model) })
				var codes []emit.WarningCode
				for _, w := range r.Warnings {
					if w.Field == "models.default" && w.Platform == "" {
						codes = append(codes, w.Code)
					}
				}
				want, usable := tc.want[agentType]
				if !usable {
					want = []emit.WarningCode{emit.WarnNotWritten}
				}
				if agentType == models.AgentTypeGrokBuild {
					want = []emit.WarningCode{emit.WarnUnsupported}
				}
				assert.Equal(t, usable, written, name)
				assert.Equal(t, want, codes, name)
				// Any file that an administrator installs for Copilot has an
				// effect on VS Code.
				assert.Equal(t, agentType == models.AgentTypeCopilot && delivery == emit.Machine, r.NeedsConfirmation, name)
			}
		}
	}
}

// The first tool rules of an assigned pack need new files on the machines.
func TestPolicyPreview_FirstToolRules(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("tool rules need the Enterprise Edition")
	}
	s, _ := policyFixture(t, pgtest.OpenSQLite(t))
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	const without = `{"schema_version":1,"models":{"default":"m"}}`
	const empty = `{"schema_version":1,"tool_rules":{"rules":[]}}`
	const with = `{"schema_version":1,"tool_rules":{"rules":[{"id":"no-rm","rule":"shell:rm *","outcome":"deny"}]}}`
	const more = `{"schema_version":1,"tool_rules":{"rules":[{"id":"no-rm","rule":"shell:rm *","outcome":"deny"},{"id":"no-dd","rule":"shell:dd *","outcome":"deny"}]}}`
	note := func(policy string) string {
		t.Helper()
		p, err := s.Preview("eng", PolicyPreviewInput{Policy: []byte(policy), StudioURL: exampleStudio, SignInURL: exampleSignIn})
		require.NoError(t, err)
		return p.Note
	}
	assert.Empty(t, note(with), "nothing is published")
	_, err = s.Publish("eng", []byte(without), 1)
	require.NoError(t, err)
	assert.Empty(t, note(with), "it is not assigned")
	_, err = s.Assign(models.AgentTypeCodex, nil, "eng", models.AgentTypeCodex)
	require.NoError(t, err)
	assert.Equal(t, FirstToolRulesNote, note(with))
	assert.Empty(t, note(without))
	assert.Empty(t, note(empty))
	_, err = s.Publish("eng", []byte(with), 1, models.AgentTypeCodex)
	require.NoError(t, err)
	assert.Empty(t, note(more), "the machines have the hook")
	assert.Empty(t, note(without))
}

// An agent that does not keep to a locked gateway refuses the policy, or the
// administrator confirms it, also if no address is in a format that it uses.
func TestPolicyConfirmation_LockedGateway(t *testing.T) {
	for _, format := range []string{"anthropic", "openai", "openai_responses", "google_ai"} {
		policy, err := agentpolicy.Parse([]byte(`{"schema_version":1,"gateway":{"enforcement":"lock","base_urls":{"` + format + `":"https://gw.example.com/v1"}}}`))
		require.NoError(t, err)
		for _, agentType := range policyEmitters.AgentTypes() {
			r, res := reportPolicy(emit.Input{Policy: policy, AgentType: agentType, Delivery: emit.Machine,
				AgentSlug: models.AgentTypeSlug(agentType), StudioURL: exampleStudio, SignInURL: exampleSignIn(agentType)})
			locked := false
			if res != nil {
				for _, f := range res.Files {
					locked = locked || strings.Contains(string(f.Content), "https://gw.example.com/v1")
				}
			}
			t.Logf("%s, %s: refused %t, locked %t, asks %t", format, agentType, r.Refused != "", locked, r.NeedsConfirmation)
			assert.True(t, r.Refused != "" || locked || r.NeedsConfirmation, "%s, %s: %v", format, agentType, r.Warnings)
		}
	}
}
