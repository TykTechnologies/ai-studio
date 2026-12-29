package grpc

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// Only types an admin gave a pattern travel, and without one the snapshot is
// as it was, so an upgrade marks no edge pending.
func TestSnapshot_CustomAgentTypes(t *testing.T) {
	server, db := setupTestServer(t, nil)
	require.NoError(t, models.EnsureAgentTypes(db))
	before, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Empty(t, before.CustomAgentTypes)

	add := func(id, pattern string, status models.AgentTypeStatus) {
		require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Kind: models.AgentTypeKindCodingAgent, Name: id, Status: status,
			Detection: models.AgentTypeDetection{UserAgentPattern: pattern}}).Error)
	}
	add("no_pattern", "", models.AgentTypeStatusCustom)
	add("found", "found", models.AgentTypeStatusDiscovered)
	same, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Equal(t, before.Checksum, same.Checksum)

	add("zeta", "zeta-*", models.AgentTypeStatusCustom)
	add("acme", "acme", models.AgentTypeStatusCustom)
	after, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.NotEqual(t, before.Checksum, after.Checksum)
	require.Len(t, after.CustomAgentTypes, 2)
	assert.Equal(t, []string{"acme", "acme", "zeta", "zeta-*"}, []string{after.CustomAgentTypes[0].AgentType, after.CustomAgentTypes[0].UserAgentPattern,
		after.CustomAgentTypes[1].AgentType, after.CustomAgentTypes[1].UserAgentPattern})

	// A custom type that became built-in is still recognised.
	require.NoError(t, db.Model(&models.CatalogAgentType{}).Where("id = ?", "acme").Update("status", models.AgentTypeStatusBuiltin).Error)
	converted, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.Equal(t, after.Checksum, converted.Checksum)
}

// The client's name is for the catalog only, and only when no agent type is
// known. An edge's value is checked again.
func TestEdgeAgentCall_Client(t *testing.T) {
	for client, want := range map[string]string{"acme/1.2.0": "acme/1.2.0", "acme": "acme", "Acme/1.0": "", "acme/1.0 (secret host)": "", "": "",
		strings.Repeat("a", 65): "", "acme/1.0-" + strings.Repeat("x", 5000): "", strings.Repeat("a", 64): strings.Repeat("a", 64)} {
		assert.Equal(t, want, edgeAgentCall(&pb.AnalyticsEvent{AgentClient: client}, &authidentity.IdentityContext{}).Client, client)
		assert.Equal(t, want, edgeAgentCall(&pb.AnalyticsEvent{AgentClient: client}, nil).Client, client)
	}
	id := &authidentity.IdentityContext{AgentType: &authidentity.AgentType{ID: "codex", Source: authidentity.AgentTypeDetected}}
	assert.Empty(t, edgeAgentCall(&pb.AnalyticsEvent{AgentClient: "acme/1.0"}, id).Client)
}
