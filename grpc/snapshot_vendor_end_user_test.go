package grpc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// The vendor end-user switch travels to edges, and a change marks them
// pending.
func TestSnapshot_VendorEndUserID(t *testing.T) {
	server, db := setupTestServer(t, nil)
	llms := createTestLLMs(db, "")

	before, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.LLM{}).Where("id = ?", llms[1].ID).Update("vendor_end_user_id", true).Error)
	snap, err := server.getConfigurationSnapshot("default")
	require.NoError(t, err)
	assert.NotEqual(t, before.Checksum, snap.Checksum, "a change must mark edges pending")

	for _, l := range snap.Llms {
		assert.Equal(t, l.Id == uint32(llms[1].ID), l.VendorEndUserId, "llm %d", l.Id)
	}
}
