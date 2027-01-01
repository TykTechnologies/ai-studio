package grpc

import (
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	aiconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
)

// An edge reports personal_keys_v1 only when it runs full credential sync:
// personal keys resolve only from the synced list, so an on-demand edge
// refuses them and the hub warns about it (midsommar-clean-uise.143).
// projects_v1 is reported either way: App keys and X-Tyk-Project work on
// demand.
func TestEdgeCapabilities_PersonalKeysNeedFullCredentialSync(t *testing.T) {
	caps := func(mode string) []string {
		c := &SimpleEdgeClient{config: &config.Config{HubSpoke: config.HubSpokeConfig{CredentialSync: mode}}}
		return strings.Split(c.registrationMetadata()[models.EdgeMetadataCapabilities], ",")
	}

	want := []string{models.EdgeCapabilityProjects, models.EdgeCapabilityIdentityRequirements, models.EdgeCapabilityIdentityRateLimits, models.EdgeCapabilityAgentIdentity, models.EdgeCapabilityExpectedAgentTypes, models.EdgeCapabilityLogOnlyFilters}
	// Only an Enterprise build enforces user and agent type budgets, and has log-only budgets and session caps.
	if services.IdentityBudgetsEnforced {
		want = append(want, models.EdgeCapabilityIdentityBudgets, models.EdgeCapabilityLogOnlyBudgets, models.EdgeCapabilitySessionCaps, models.EdgeCapabilitySessionClassCaps, models.EdgeCapabilityBudgetDowngrade)
	}
	if aiconfig.IsEnterprise() {
		want = append(want, models.EdgeCapabilityContextLedger)
	}
	for _, mode := range []string{config.CredentialSyncOnDemand, ""} {
		assert.Equal(t, want, caps(mode), "mode %q", mode)
	}

	full := caps(config.CredentialSyncFull)
	assert.Contains(t, full, models.EdgeCapabilityProjects)
	// Full credential sync is an Enterprise option: a Community edge given
	// full stays on demand and must not claim personal keys.
	if services.FullCredentialSyncConfigured(config.HubSpokeConfig{CredentialSync: config.CredentialSyncFull}) {
		assert.Contains(t, full, models.EdgeCapabilityPersonalKeys)
	} else {
		assert.NotContains(t, full, models.EdgeCapabilityPersonalKeys)
	}
}

// Every edge reports identity_requirements_enforced (TAS-123): it never
// serves a request that falls short of a resource's identity requirements
// (without the Enterprise enforcement it refuses every request to such a
// resource), so the hub lets them be set while it is connected.
func TestEdgeCapabilities_IdentityRequirements(t *testing.T) {
	for _, mode := range []string{config.CredentialSyncOnDemand, config.CredentialSyncFull, ""} {
		c := &SimpleEdgeClient{config: &config.Config{HubSpoke: config.HubSpokeConfig{CredentialSync: mode}}}
		e := models.EdgeInstance{Metadata: map[string]interface{}{models.EdgeMetadataCapabilities: c.registrationMetadata()[models.EdgeMetadataCapabilities]}}
		assert.True(t, e.HasCapability(models.EdgeCapabilityIdentityRequirements), "mode %q", mode)
	}
}
