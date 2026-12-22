package api

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The App and catalog projections of an MCP server carry the governance
// mode models.MCPGovernanceMode derives, with the IdP's issuers.
func TestMCPServerOutputs_Governance(t *testing.T) {
	idp := models.MCPServer{Name: "IdP", AuthMode: models.MCPAuthJWT}
	idp.SetAuthDetails(models.MCPAuthDetails{PRM: &models.MCPProtectedResourceMetadata{AuthorizationServers: []string{"https://idp.example"}}})
	studio := models.MCPServer{Name: "Key", AuthMode: models.MCPAuthToken, Brokerable: true}
	keyless := models.MCPServer{Name: "Open", AuthMode: models.MCPAuthKeyless}
	// A key Studio does not mint (a catalogue connection, say) is not studio.
	unminted := models.MCPServer{Name: "Platform key", AuthMode: models.MCPAuthToken}

	_, out := appMCPServerOutputs([]models.MCPServer{idp, studio, keyless, unminted})
	require.Len(t, out, 4)
	assert.Equal(t, models.MCPGovernance{Mode: models.MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}, out[0].Governance)
	assert.Equal(t, models.MCPGovernance{Mode: models.MCPGovernanceStudio}, out[1].Governance)
	assert.Equal(t, models.MCPGovernance{Mode: models.MCPGovernanceExternal}, out[2].Governance)
	assert.Equal(t, models.MCPGovernance{Mode: models.MCPGovernanceExternal}, out[3].Governance)

	item := mcpServerCatalogItem(&idp)
	require.NotNil(t, item.Attributes.Governance)
	assert.Equal(t, out[0].Governance, *item.Attributes.Governance)
	item = mcpServerCatalogItem(&keyless)
	require.NotNil(t, item.Attributes.Governance)
	assert.Equal(t, models.MCPGovernanceExternal, item.Attributes.Governance.Mode)
}
