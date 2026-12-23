package services

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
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
	assert.Equal(t, []string{models.AgentTypeClaudeCode, models.AgentTypeCodex, models.AgentTypeOpenCode}, agentTypes(p))
	assert.Empty(t, p.CurrentVersion)
	assert.Len(t, p.Checksum, 64)
	for i, delivery := range []emit.Delivery{emit.Served, emit.Served, emit.Machine} {
		a := p.Agents[i]
		assert.Equal(t, delivery, a.Delivery, a.AgentType)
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
	_, err = s.Assign("", &project.ID, "eng")
	require.NoError(t, err)
	p, err = s.Preview("eng", previewInput(PolicyPreviewInput{
		Policy:     []byte(`{"schema_version":1,"permissions":{"deny":["shell:curl *","shell:rm *","shell:wget *"]},"headers":{"project":true},"gateway":{"base_urls":{"anthropic":"https://gw.example.com/a","openai_responses":"https://gw.example.com/v1"}}}`),
		AgentTypes: []string{models.AgentTypeClaudeCode, models.AgentTypeOpenCode}, Delivery: emit.User}))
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
	require.Len(t, p.Agents, 4)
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
		assert.True(t, r.NeedsConfirmation && (len(r.NotEnforced) > 0 || r.Refused != ""), r.AgentType)
		assert.Contains(t, err.Error(), r.AgentType)
		out = append(out, r.AgentType)
	}
	return out
}

// Without the edition's check of locks, for both editions.
func TestPolicyConfirmation(t *testing.T) {
	id := uint(4)
	claude, opencode, generic := models.AgentTypeClaudeCode, models.AgentTypeOpenCode, models.AgentTypeGeneric
	sandbox := policySandbox
	for name, c := range map[string]struct {
		policy      string
		assignments []models.AgentPolicyAssignment
		confirmed   []string
		want        []string
	}{
		"not assigned":             {sandbox, nil, nil, nil},
		"enforced":                 {sandbox, []models.AgentPolicyAssignment{{AgentType: claude}}, nil, nil},
		"not enforced":             {sandbox, []models.AgentPolicyAssignment{{AgentType: claude}, {AgentType: opencode}}, nil, []string{opencode}},
		"confirmed":                {sandbox, []models.AgentPolicyAssignment{{AgentType: opencode}}, []string{opencode}, nil},
		"another one is confirmed": {sandbox, []models.AgentPolicyAssignment{{AgentType: opencode}}, []string{claude}, []string{opencode}},
		"a whole project":          {sandbox, []models.AgentPolicyAssignment{{ProjectID: &id}}, nil, []string{opencode}},
		"no settings at all":       {sandbox, []models.AgentPolicyAssignment{{AgentType: generic}}, nil, []string{generic}},
		"a default": {`{"schema_version":1,"sandbox":{"mode":"workspace_write"}}`,
			[]models.AgentPolicyAssignment{{AgentType: opencode}, {AgentType: generic}}, nil, nil},
		"another section is locked": {`{"schema_version":1,"sandbox":{"mode":"workspace_write"},"mcp":{"deny":[{"name":"a"}],"enforcement":"lock"}}`,
			[]models.AgentPolicyAssignment{{AgentType: opencode}}, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			err := checkConfirmed(&models.PolicyPackVersion{Content: c.policy}, c.assignments, c.confirmed)
			if c.want == nil {
				assert.NoError(t, err)
				return
			}
			assert.Equal(t, c.want, needed(t, err))
		})
	}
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
	opencode := models.AgentTypeOpenCode
	state := func() []any {
		var packs []models.PolicyPack
		var assignments []models.AgentPolicyAssignment
		var versions int64
		require.NoError(t, db.Order("id").Find(&packs).Error)
		require.NoError(t, db.Order("id").Find(&assignments).Error)
		require.NoError(t, db.Model(&models.PolicyPackVersion{}).Count(&versions).Error)
		return []any{packs, assignments, versions}
	}
	// step runs one that needs opencode confirmed: without, nothing changes.
	step := func(name string, run func(confirmed ...string) error) {
		t.Helper()
		before := state()
		assert.Equal(t, []string{opencode}, needed(t, run()), name)
		assert.Equal(t, before, state(), name)
		require.NoError(t, run(opencode), name)
	}
	_, err := s.Publish("eng", []byte(policySandbox), 1)
	require.NoError(t, err, "assigned nowhere")
	step("assign", func(c ...string) error { _, err := s.Assign("", &project.ID, "eng", c...); return err })
	step("assign to a sign-in client", func(c ...string) error {
		_, err := NewSignInClientService(db).AssignPolicy(opencode, nil, "eng", "1", c...)
		return err
	})
	step("publish", func(c ...string) error { _, err := s.Publish("eng", []byte(policySandbox), 1, c...); return err })
	step("roll back", func(c ...string) error { _, err := s.Rollback("eng", "1", c...); return err })

	p, err := s.Preview("eng", previewInput(PolicyPreviewInput{Policy: []byte(policySandbox)}))
	require.NoError(t, err)
	for _, a := range p.Agents {
		assert.Equal(t, a.AgentType == opencode, a.NeedsConfirmation, "%s: the preview says so before", a.AgentType)
	}
}
