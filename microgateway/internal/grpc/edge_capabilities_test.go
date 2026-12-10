package grpc

import (
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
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

	for _, mode := range []string{config.CredentialSyncOnDemand, ""} {
		assert.Equal(t, []string{models.EdgeCapabilityProjects}, caps(mode), "mode %q", mode)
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
