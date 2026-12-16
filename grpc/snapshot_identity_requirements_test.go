package grpc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// TAS-123: an LLM's identity requirements travel to edges and a change
// marks them pending; an LLM without them sends none, so its hash is as
// before.
func TestSnapshot_IdentityRequirements(t *testing.T) {
	server, db := setupTestServer(t, nil)
	llms := createTestLLMs(db, "")

	before, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.LLM{}).Where("id = ?", llms[1].ID).
		Updates(map[string]any{"min_assurance": "delegated", "max_delegation_depth": 2}).Error)
	snap, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.NotEqual(t, before.Checksum, snap.Checksum, "a change must mark edges pending")

	for _, l := range snap.Llms {
		if l.Id == uint32(llms[1].ID) {
			require.NotNil(t, l.IdentityRequirements)
			assert.Equal(t, "delegated", l.IdentityRequirements.MinAssurance)
			assert.EqualValues(t, 2, l.IdentityRequirements.MaxDelegationDepth)
			continue
		}
		assert.Nil(t, l.IdentityRequirements, "llm %d", l.Id)
	}
}
