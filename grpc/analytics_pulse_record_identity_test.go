package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// An edge's spend record carries the request id its proxy log gets (the
// gateway id, else an older edge's own id) and the edge source, on both
// ingestion paths (an identified batch and a legacy pulse).
func TestSendAnalyticsPulse_RecordIdentity(t *testing.T) {
	for _, bootID := range []string{"", "boot-1"} {
		t.Run("boot="+bootID, func(t *testing.T) {
			db := setupPulseTestDB(t)
			server := setupControlServer(t, db)
			now := time.Now()
			pulse := &pb.AnalyticsPulse{
				EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 2, BootId: bootID,
				AnalyticsEvents: []*pb.AnalyticsEvent{
					{RequestId: "proxy_1_1", AppId: 1, LlmId: 11, Vendor: "openai", StatusCode: 200, TotalTokens: 10, Cost: 1,
						Timestamp: timestamppb.New(now), GatewayRequestId: "tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1c"},
					{RequestId: "proxy_1_2", AppId: 1, LlmId: 11, Vendor: "openai", StatusCode: 200, TotalTokens: 20, Cost: 2,
						Timestamp: timestamppb.New(now.Add(time.Second))},
				},
			}
			resp, err := server.SendAnalyticsPulse(context.Background(), pulse)
			require.NoError(t, err)
			require.True(t, resp.Success)

			var recs []models.LLMChatRecord
			require.Eventually(t, func() bool {
				recs = nil
				return db.Order("time_stamp asc").Find(&recs).Error == nil && len(recs) == 2
			}, 5*time.Second, 20*time.Millisecond)
			var logs []models.ProxyLog
			require.Eventually(t, func() bool {
				logs = nil
				return db.Order("time_stamp asc").Find(&logs).Error == nil && len(logs) == 2
			}, 5*time.Second, 20*time.Millisecond)
			assert.Equal(t, "tyai_0192d8a4f6b37c1e9a5b2d4c6e8f0a1c", recs[0].RequestID)
			assert.Equal(t, logs[1].RequestID, recs[1].RequestID, "an older edge's own id, as its proxy log")
			assert.NotEmpty(t, recs[1].RequestID)
			for _, r := range recs {
				assert.Equal(t, models.RecordSourceEdge, r.Source)
			}
		})
	}
}
