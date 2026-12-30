package services

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

func TestSettingsChecksum(t *testing.T) {
	for settings, client := range map[string]string{
		`{"a":"é<>&"}`:           `{"a":"é<>&"}`,
		`{"a":"x\u2028y\u2029"}`: "{\"a\":\"x\u2028y\u2029\"}",
		`{"a":"\\u2028\"\n"}`:    `{"a":"\\u2028\"\n"}`, // a backslash, not an escape
	} {
		sum := sha256.Sum256([]byte(client))
		assert.Equal(t, "sha256:"+hex.EncodeToString(sum[:]), settingsChecksum([]byte(settings)), settings)
	}
}

// Every policy compiles to settings with content, and once only.
func TestManagedSettingsService(t *testing.T) {
	const studio, signIn = "https://studio.example.com", "https://studio.example.com/x/claude-code"
	db := setupTestDB(t)
	require.NoError(t, models.EnsureAgentTypes(db))
	packs, s := NewPolicyPackService(db), NewManagedSettingsService(db)
	_, err := s.ForClaudeCode(nil, 0, studio, signIn)
	require.ErrorIs(t, err, models.ErrAgentPolicyAssignmentNotFound)

	_, err = packs.Create("p", "P", "")
	require.NoError(t, err)
	_, err = packs.Publish("p", []byte(`{"schema_version":1}`), 1)
	require.NoError(t, err)
	_, err = packs.Assign(models.AgentTypeClaudeCode, nil, "p")
	require.NoError(t, err)
	got, err := s.ForClaudeCode(nil, 0, studio, signIn)
	require.NoError(t, err)
	assert.JSONEq(t, `{"managedSourcesBehavior":"merge"}`, string(got.Settings))
	assert.Equal(t, "1", got.PackVersion)
	again, err := s.ForClaudeCode(nil, 0, studio, signIn)
	require.NoError(t, err)
	assert.Same(t, got, again, "from the cache")

	helper, err := s.ForClaudeCodeHelper(nil, 0, studio, signIn)
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(helper.Settings), "the machine's settings, cached apart from the served ones")
	got, err = s.ForClaudeCode(nil, 0, studio, signIn)
	require.NoError(t, err)
	assert.Same(t, again, got)

	// Another sign-in URL is another result, and a bad one is an error.
	_, err = s.ForClaudeCode(nil, 0, "http://studio.example.com", "http://studio.example.com/x/claude-code")
	require.Error(t, err)
	assert.NotErrorIs(t, err, models.ErrAgentPolicyAssignmentNotFound)

	for range maxCompiledSettings {
		s.compiled[managedSettingsKey{version: string(rune('a' + len(s.compiled)))}] = got
	}
	_, err = packs.Publish("p", []byte(`{"schema_version":1,"permissions":{"deny":["shell:x"]}}`), 1)
	require.NoError(t, err)
	_, err = s.ForClaudeCode(nil, 0, studio, signIn)
	require.NoError(t, err)
	assert.Len(t, s.compiled, 1, "the cache is bounded")
}

// A rule that the agent cannot follow is left out, and the log says so once
// per version.
func TestManagedSettingsWarnings(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	const studio, signIn = "https://studio.example.com", "https://studio.example.com/x/claude-code"
	db := setupTestDB(t)
	require.NoError(t, models.EnsureAgentTypes(db))
	packs, s := NewPolicyPackService(db), NewManagedSettingsService(db)
	_, err := packs.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = packs.Publish("eng", []byte(`{"schema_version":1,"permissions":{"deny":["shell:word:x","shell:rm *"]}}`), 1)
	require.NoError(t, err)
	for _, agentType := range []string{models.AgentTypeClaudeCode, models.AgentTypeCodex} {
		_, err = packs.Assign(agentType, nil, "eng")
		require.NoError(t, err)
	}
	for range 3 {
		_, err := s.ForCodex(nil, 0, studio, "https://studio.example.com/x/codex")
		require.NoError(t, err)
		got, err := s.ForClaudeCode(nil, 0, studio, signIn)
		require.NoError(t, err)
		assert.Contains(t, string(got.Settings), "rm *")
		assert.NotContains(t, string(got.Settings), "word:x")
	}
	// What each agent makes of the first rule.
	for agentType, message := range map[string]string{
		models.AgentTypeClaudeCode: "word:x: left out", models.AgentTypeCodex: "word:x also applies",
	} {
		var lines []string
		for line := range strings.Lines(log.String()) {
			if strings.Contains(line, message) {
				lines = append(lines, line)
			}
		}
		require.Len(t, lines, 1, log.String())
		for _, want := range []string{"level=WARN", "agent_type=" + agentType, "pack_id=eng", "pack_version=1", "code=partial", "field=permissions.deny"} {
			assert.Contains(t, lines[0], want)
		}
	}
	assert.NotContains(t, log.String(), "keyring", "true of every policy for Codex")

	// What a policy needs is logged for both.
	log.Reset()
	_, err = packs.Publish("eng", []byte(`{"schema_version":1,"telemetry":{"enabled":true,"endpoint":"http://otel.example.com"}}`), 1)
	require.NoError(t, err)
	_, err = s.ForCodex(nil, 0, studio, "https://studio.example.com/x/codex")
	require.NoError(t, err)
	_, err = s.ForClaudeCode(nil, 0, studio, signIn)
	require.NoError(t, err)
	for _, agentType := range []string{models.AgentTypeClaudeCode, models.AgentTypeCodex} {
		assert.Regexp(t, `agent_type=`+agentType+` .*code=requires .*without encryption`, log.String())
	}
}

// Claude Code ignores this name, so the lock could not be kept.
const policyUnservable = `{"schema_version":1,"models":{"allow":["best"],"enforcement":"lock"}}`

// A version that Claude Code could not start with is refused before it is in
// force there, and is none of another agent type's business.
func TestUnservablePolicyIsNotPutInForce(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, project := policyFixture(t, db)
	_, err := s.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(policyHaiku), 1)
	require.NoError(t, err)
	bad := &models.PolicyPackVersion{PackID: "eng", Version: "2", Content: policyUnservable, Checksum: "c"}
	require.NoError(t, db.Create(bad).Error)
	refused := func(err error, name string) {
		t.Helper()
		var input *PolicyPackInputError
		require.ErrorAs(t, err, &input, name)
		assert.Contains(t, input.Msg, "claude_code", name)
		assert.Contains(t, input.Msg, "models.allow", name)
		assert.NotContains(t, input.Msg, "emitter", name)
	}

	// Without the edition's check of locks, for both editions.
	require.NoError(t, makeCurrent(db, bad, nil), "assigned nowhere")
	for name, a := range map[string]*models.AgentPolicyAssignment{
		"Studio-wide": {AgentType: models.AgentTypeClaudeCode}, "in a project": {AgentType: models.AgentTypeClaudeCode, ProjectID: &project.ID},
		"a project, for every agent type": {ProjectID: &project.ID},
	} {
		a.PackID, a.PackVersion = "eng", "1"
		require.NoError(t, db.Create(a).Error)
		refused(makeCurrent(db, bad, nil), name)
		require.NoError(t, db.Delete(a).Error)
	}
	other := &models.AgentPolicyAssignment{AgentType: models.AgentTypeOpenCode, PackID: "eng", PackVersion: "1"}
	require.NoError(t, db.Create(other).Error)
	require.NoError(t, makeCurrent(db, bad, []string{models.AgentTypeOpenCode}), "another agent type")
	require.NoError(t, db.Delete(other).Error)

	// The error says which assignments are in the way.
	id := func(n uint) *uint { return &n }
	claude := models.AgentTypeClaudeCode
	for _, tc := range []struct {
		assignments []models.AgentPolicyAssignment
		where       string
		whole       bool
	}{
		{[]models.AgentPolicyAssignment{{AgentType: claude}, {AgentType: claude, ProjectID: id(3)}}, "claude_code (Studio-wide, project 3): ", false},
		{[]models.AgentPolicyAssignment{{AgentType: models.AgentTypeOpenCode}, {ProjectID: id(4)}}, "claude_code (all of project 4): ", true},
		{[]models.AgentPolicyAssignment{{AgentType: claude}, {ProjectID: id(1)}, {ProjectID: id(2)}, {ProjectID: id(3)}, {ProjectID: id(4)}}, "claude_code (Studio-wide, all of project 1, all of project 2, 2 more): ", true},
	} {
		err := checkServable(bad, tc.assignments)
		refused(err, tc.where)
		assert.Contains(t, err.Error(), tc.where)
		assert.Equal(t, tc.whole, strings.Contains(err.Error(), "assign the pack per agent type"), tc.where)
	}
	// Codex needs a gateway it can speak to, also in a project's own pack.
	noCodex := &models.PolicyPackVersion{PackID: "eng", Version: "3", Checksum: "c",
		Content: `{"schema_version":1,"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://gw/x"}}}`}
	assert.ErrorContains(t, checkServable(noCodex, []models.AgentPolicyAssignment{{AgentType: models.AgentTypeCodex}}), "codex (Studio-wide): ")
	assert.ErrorContains(t, checkServable(noCodex, []models.AgentPolicyAssignment{{ProjectID: id(4)}}), "codex (all of project 4): ")
	assert.NoError(t, checkServable(noCodex, []models.AgentPolicyAssignment{{AgentType: claude}}))
	neither := *noCodex
	neither.Content = `{"schema_version":1,"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://gw/x"}},"models":{"allow":["best"],"enforcement":"lock"}}`
	err = checkServable(&neither, []models.AgentPolicyAssignment{{AgentType: claude}, {ProjectID: id(4)}})
	assert.ErrorContains(t, err, "claude_code (Studio-wide, all of project 4): ")
	assert.ErrorContains(t, err, "codex (all of project 4): ", "every agent type that fails")

	if !config.IsEnterprise() {
		return // where locks are refused first
	}
	_, err = s.Assign(models.AgentTypeClaudeCode, nil, "eng")
	refused(err, "assign")
	_, err = s.Assign("", &project.ID, "eng")
	refused(err, "assign to a project")
	require.NoError(t, models.EnsureSignInClients(db))
	_, err = NewSignInClientService(db).AssignPolicy(models.AgentTypeClaudeCode, nil, "eng", "2")
	var invalid *SignInValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Contains(t, invalid.Msg, "models.allow")
	_, _, err = s.Rollback("eng", "1", 1)
	require.NoError(t, err)
	_, err = s.Assign(models.AgentTypeClaudeCode, nil, "eng")
	require.NoError(t, err)
	_, err = s.Publish("eng", []byte(policyUnservable), 1)
	refused(err, "publish")
	_, _, err = s.Rollback("eng", "2", 1)
	refused(err, "roll back")
	versions, err := s.Versions("eng")
	require.NoError(t, err)
	assert.Len(t, versions, 2, "nothing was stored")
	pack, err := s.Get("eng")
	require.NoError(t, err)
	assert.Equal(t, "1", pack.CurrentVersion)
}

// A version in force that no longer compiles stays an error, logged once.
func TestUnservablePolicyInForce(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	const studio, signIn = "https://studio.example.com", "https://studio.example.com/x/claude-code"
	db := pgtest.OpenSQLite(t)
	packs, _ := policyFixture(t, db)
	s := NewManagedSettingsService(db)
	_, err := packs.Create("eng", "Engineering", "")
	require.NoError(t, err)
	require.NoError(t, db.Create(&models.PolicyPackVersion{PackID: "eng", Version: "1", Content: policyUnservable, Checksum: "c"}).Error)
	require.NoError(t, db.Model(&models.PolicyPack{}).Where("id = ?", "eng").Update("current_version", "1").Error)
	require.NoError(t, db.Create(&models.AgentPolicyAssignment{AgentType: models.AgentTypeClaudeCode, PackID: "eng", PackVersion: "1", Checksum: "c"}).Error)
	for range 3 {
		_, err = s.ForClaudeCode(nil, 0, studio, signIn)
		require.ErrorIs(t, err, ErrPolicyNotServable)
	}
	assert.Equal(t, 1, strings.Count(log.String(), "level=ERROR"), log.String())
	assert.Contains(t, log.String(), "models.allow")
}
