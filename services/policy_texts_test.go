package services

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

const madeUpSecret = "made-up-secret-1"

// Each policy has entries with the secret that agents leave out.
var policiesWithSecret = map[string]string{
	"mcp": `{"schema_version":1,"mcp":{%[1]s
		"allow":[{"name":"docs"},{"url":"https://a.example.com/made-up-secret-1/${X}"},{"command":["npx","--token=made-up-secret-1"]}],
		"deny":[{"url":"https://b.example.com/made-up-secret-1/${X}"},{"command":["npx","b","--token","made-up-secret-1"]}]}}`,
	"denied servers": `{"schema_version":1,"mcp":{%[1]s
		"deny":[{"url":"https://b.example.com/made-up-secret-1/${X}"},{"command":["npx","b","--token","made-up-secret-1"]}]}}`,
	"logged servers": `{"schema_version":1,"mcp":{%[1]s "mode":"log_only",
		"allow":[{"url":"https://a.example.com/made-up-secret-1/x"},{"command":["npx","--token=made-up-secret-1"]}]}}`,
	"rules": `{"schema_version":1,"permissions":{%[1]s
		"allow":["shell:a (made-up-secret-1) *b"],"ask":["shell:a *made-up-secret-1 b"],"deny":["shell:a:made-up-secret-1 *b","shell:*made-up-secret-1(x)","read:made-up-secret-1/**"]}}`,
}

// Users get the settings of a policy, and cannot read the policy itself. Each
// agent's messages can quote it, in the preview for administrators only.
func TestPolicyTextForUsers(t *testing.T) {
	quoted := 0
	for name, doc := range policiesWithSecret {
		for _, enforcement := range []string{"default", "lock"} {
			policy, err := agentpolicy.Parse(fmt.Appendf(nil, doc, `"enforcement":"`+enforcement+`",`))
			require.NoError(t, err, name)
			for _, agentType := range policyEmitters.AgentTypes() {
				for _, delivery := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
					report, _ := reportPolicy(emit.Input{
						Policy: policy, AgentType: agentType, Delivery: delivery, AgentSlug: models.AgentTypeSlug(agentType),
						StudioURL: exampleStudio, SignInURL: exampleSignIn(agentType),
					})
					quoted += strings.Count(fmt.Sprint(report.Refused, report.Warnings), madeUpSecret)
					users := emit.ForUsers(policy, report.Warnings)
					assert.NotContains(t, fmt.Sprint(emit.RefusalForUsers(policy, report.Refused), users), madeUpSecret, "%s, %s, %s, %s", name, enforcement, agentType, delivery)
					assert.Equal(t, len(report.Warnings) > 0, len(users) > 0)
				}
			}
		}
	}
	assert.Greater(t, quoted, 20, "administrators see the entries")
}

// A short command is in other words by chance.
func TestPolicyTextShortCommand(t *testing.T) {
	policy, err := agentpolicy.Parse([]byte(`{"schema_version":1,"mcp":{"deny":[{"command":["go"]}]}}`))
	require.NoError(t, err)
	for message, replaced := range map[string]bool{
		"They do not govern clients of other versions.": false, "The category": false, "Algol and go2": false,
		"The command go is left out.": true, "go: left out": true, "govern, go": true,
	} {
		got := emit.ForUsers(policy, []emit.Warning{{Message: message}})
		require.Len(t, got, 1)
		assert.Equal(t, replaced, got[0].Message != message, message)
	}
}

// The work does not grow with the square of the policy.
func TestPolicyTextManyRules(t *testing.T) {
	policy := &agentpolicy.Policy{SchemaVersion: 1, Permissions: &agentpolicy.Permissions{}}
	warnings := []emit.Warning{{Code: emit.WarnRequires, Message: "first"}}
	for i := range 9000 {
		rule := fmt.Sprintf("shell:a%d:x *b", i)
		policy.Permissions.Deny = append(policy.Permissions.Deny, rule)
		warnings = append(warnings, emit.Warning{Code: emit.WarnPartial, Field: "permissions.deny", Message: rule + " is left out"})
	}
	warnings = append(warnings, emit.Warning{Code: emit.WarnPartial, Field: "permissions.deny", Message: "the last one quotes nothing"})
	got := emit.ForUsers(policy, warnings)
	require.Len(t, got, 2, "one for all rules")
	assert.Equal(t, "first", got[0].Message)
}

// The log names the kind of message, the field and the policy, not its text.
func TestPolicyTextNotLogged(t *testing.T) {
	var log bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	db := pgtest.OpenSQLite(t)
	policyFixture(t, db)
	packs, s := NewPolicyPackService(db), NewManagedSettingsService(db)
	_, err := packs.Create("secret", "Secret", "")
	require.NoError(t, err)
	for _, agentType := range managedAgentTypes {
		require.NoError(t, db.Create(&models.AgentPolicyAssignment{AgentType: agentType, PackID: "secret"}).Error)
	}

	version, refused := 0, 0
	for name, doc := range policiesWithSecret {
		for _, enforcement := range []string{"default", "lock", "invalid-" + madeUpSecret} {
			version++
			v := fmt.Sprint(version)
			require.NoError(t, db.Create(&models.PolicyPackVersion{PackID: "secret", Version: v, Content: fmt.Sprintf(doc, `"enforcement":"`+enforcement+`",`), Checksum: v}).Error)
			require.NoError(t, db.Model(&models.PolicyPack{}).Where("id = ?", "secret").Update("current_version", v).Error)
			for _, agentType := range managedAgentTypes {
				log.Reset()
				for range 2 {
					var got *ManagedSettings
					if agentType == models.AgentTypeCodex {
						got, err = s.ForCodex(nil, 0, exampleStudio, exampleSignIn(agentType))
					} else {
						got, err = s.ForClaudeCodeHelper(nil, 0, exampleStudio, exampleSignIn(agentType))
					}
					if err != nil {
						require.ErrorIs(t, err, ErrPolicyNotServable)
						assert.NotContains(t, err.Error(), madeUpSecret)
						assert.Equal(t, 1, strings.Count(log.String(), "level=ERROR"), log.String())
						refused++
						continue
					}
					assert.NotContains(t, fmt.Sprint(got.Warnings), madeUpSecret)
				}
				assert.NotContains(t, log.String(), madeUpSecret, "%s, %s, %s", name, enforcement, agentType)
				assert.Contains(t, log.String(), "pack_id=secret pack_version="+v)
			}
		}
	}
	assert.Greater(t, refused, 2*len(managedAgentTypes)*len(policiesWithSecret), "also a locked one")

	_, _, err = setupPolicy(db, models.AgentTypeCodex, 0, 0)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), madeUpSecret, "the handler logs it")
}
