package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// An edge from before agent_identity_v1 sends none of the agent call
// fields: its records are stored as before, with nothing known about the
// call's session.
func TestSendAnalyticsPulse_OlderEdgeWithoutAgentCall(t *testing.T) {
	db := setupPulseTestDB(t)
	server := setupControlServer(t, db)

	resp, err := server.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 1,
		AnalyticsEvents: []*pb.AnalyticsEvent{
			{RequestId: "r1", AppId: 1, LlmId: 1, ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200,
				RequestTokens: 10, ResponseTokens: 5, TotalTokens: 15, Cost: 100, Timestamp: timestamppb.New(time.Now())},
		},
	})
	require.NoError(t, err)
	require.True(t, resp.Success)

	var rec models.LLMChatRecord
	require.Eventually(t, func() bool { return db.First(&rec).Error == nil }, 5*time.Second, 50*time.Millisecond)
	assert.Equal(t, 15, rec.TotalTokens)
	assert.Equal(t, 100.0, rec.Cost)
	assert.Equal(t, models.AgentCall{}, rec.AgentCall)
	assert.Empty(t, rec.AgentTypeID)
	assert.Empty(t, rec.SessionID)
}
