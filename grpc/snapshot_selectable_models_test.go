package grpc

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// TAS-35: an LLM's selectable models ride the snapshot as a JSON array.
// An LLM without them adds nothing to the snapshot (its bytes and checksum
// are as before); setting or changing them moves the checksum.
func TestSnapshot_SelectableModels(t *testing.T) {
	server, db := setupTestServer(t, nil)
	llms := createTestLLMs(db, "")
	snapshot := func() (*pb.ConfigurationSnapshot, map[uint32]*pb.LLMConfig) {
		s, err := server.getConfigurationSnapshot("default")
		require.NoError(t, err)
		by := map[uint32]*pb.LLMConfig{}
		for _, l := range s.Llms {
			by[l.Id] = l
		}
		return s, by
	}
	set := func(ids []string) {
		var l models.LLM
		require.NoError(t, db.First(&l, llms[1].ID).Error)
		l.SelectableModels = ids
		require.NoError(t, db.Save(&l).Error)
	}

	base, by := snapshot()
	for _, l := range by {
		assert.Empty(t, l.SelectableModels)
		b, err := proto.Marshal(l)
		require.NoError(t, err)
		// Field 36, wire type 2: tag varint 0xa2 0x02.
		assert.False(t, bytes.Contains(b, []byte{0xa2, 0x02}), "no field 36 on the wire when empty")
	}

	set([]string{"us.anthropic.claude-haiku-4-5-20251001-v1:0", "global.anthropic.claude-sonnet-4-5-20250929-v1:0"})
	withList, by := snapshot()
	assert.JSONEq(t, `["us.anthropic.claude-haiku-4-5-20251001-v1:0","global.anthropic.claude-sonnet-4-5-20250929-v1:0"]`, by[uint32(llms[1].ID)].SelectableModels)
	assert.Empty(t, by[uint32(llms[0].ID)].SelectableModels)
	assert.NotEqual(t, base.Checksum, withList.Checksum, "setting it marks edges pending")

	set([]string{"us.anthropic.claude-haiku-4-5-20251001-v1:0"})
	changed, _ := snapshot()
	assert.NotEqual(t, withList.Checksum, changed.Checksum, "changing it marks edges pending")

	set(nil)
	cleared, _ := snapshot()
	assert.Equal(t, base.Checksum, cleared.Checksum, "cleared, the snapshot is as it was")
}
