package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// E-H4 (midsommar-clean-lbm5): an edge with a team-a token reports usage,
// spend, compliance events and tool calls only for team-a's and global
// Apps, LLMs and tools. Records naming another namespace's object, or an
// unknown one, are dropped; the rest of the pulse is stored.
func TestSendAnalyticsPulse_RecordsScopedToEdgeNamespace_Postgres(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, analytics.Migrate(db))
		analytics.ResetHandler()
		analytics.InitDefault(context.Background(), db)
		t.Cleanup(analytics.ResetHandler)
		server := enterpriseHub(t, db)
		client := isolationHub(t, server)

		app := func(name, ns string) uint32 {
			// Without a credential (Create would set credential_id 0).
			require.NoError(t, db.Exec("INSERT INTO apps (name, namespace, created_at, updated_at) VALUES (?, ?, ?, ?)", name, ns, time.Now(), time.Now()).Error)
			var id uint32
			require.NoError(t, db.Raw("SELECT id FROM apps WHERE name = ?", name).Scan(&id).Error)
			return id
		}
		llm := func(name, ns string) uint32 {
			l := &models.LLM{Name: name, Vendor: models.OPENAI, Namespace: ns}
			require.NoError(t, db.Create(l).Error)
			return uint32(l.ID)
		}
		tool := func(name, ns string) uint32 {
			tl := &models.Tool{Name: name, Namespace: ns}
			require.NoError(t, db.Create(tl).Error)
			return uint32(tl.ID)
		}
		appGlobal, appA, appB := app("global", ""), app("a", "team-a"), app("b", "team-b")
		appADeleted := app("a-deleted", "team-a")
		require.NoError(t, db.Delete(&models.App{}, appADeleted).Error)
		llmGlobal, llmB := llm("llm-global", ""), llm("llm-b", "team-b")
		toolA, toolB := tool("tool-a", "team-a"), tool("tool-b", "team-b")

		tokA, _, err := models.NewEdgeToken(db, "team-a", "a", 1)
		require.NoError(t, err)
		_, err = client.RegisterEdge(as(tokA), &pb.EdgeRegistrationRequest{EdgeId: "edge-a", Version: "1"})
		require.NoError(t, err)

		now := timestamppb.Now()
		event := func(id string, app, llm, failoverFrom uint32) *pb.AnalyticsEvent {
			return &pb.AnalyticsEvent{RequestId: id, AppId: app, LlmId: llm, FailoverFromLlmId: failoverFrom,
				ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200, TotalTokens: 10, Cost: 5, Timestamp: now}
		}
		resp, err := client.SendAnalyticsPulse(as(tokA), &pb.AnalyticsPulse{
			EdgeId: "edge-a", SequenceNumber: 1,
			AnalyticsEvents: []*pb.AnalyticsEvent{
				event("own", appA, llmGlobal, 0),
				event("global", appGlobal, 0, 0),
				event("own-deleted", appADeleted, llmGlobal, 0),
				event("other-app", appB, llmGlobal, 0),
				event("other-llm", appA, llmB, 0),
				event("other-failover", appA, llmGlobal, llmB),
				event("unknown-app", 999999, llmGlobal, 0),
			},
			ComplianceEvents: []*pb.ComplianceEventProto{
				{AppId: appA, LlmId: llmGlobal, EventType: "own", Timestamp: now},
				{AppId: appB, EventType: "other-app", Timestamp: now},
				{AppId: appA, LlmId: llmB, EventType: "other-llm", Timestamp: now},
			},
			ToolCalls: []*pb.ToolCallProto{
				{ToolId: toolA, OperationId: "own", Timestamp: now},
				{ToolId: toolB, OperationId: "other", Timestamp: now},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, uint64(5), resp.ProcessedRecords, "3 analytics events, 1 compliance event, 1 tool call")

		var logs []string
		require.Eventually(t, func() bool {
			logs = nil
			db.Model(&models.ProxyLog{}).Order("request_id").Pluck("request_id", &logs)
			return len(logs) >= 3
		}, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, []string{"global", "own", "own-deleted"}, logs)
		var spend []uint
		require.Eventually(t, func() bool {
			spend = nil
			db.Model(&models.LLMChatRecord{}).Order("app_id").Pluck("app_id", &spend)
			return len(spend) >= 3
		}, 5*time.Second, 20*time.Millisecond)
		assert.ElementsMatch(t, []uint{uint(appGlobal), uint(appA), uint(appADeleted)}, spend)
		var compliance, calls []string
		require.Eventually(t, func() bool {
			compliance, calls = nil, nil
			db.Model(&models.ComplianceEvent{}).Pluck("event_type", &compliance)
			db.Model(&models.ToolCallRecord{}).Pluck("name", &calls)
			return len(compliance) >= 1 && len(calls) >= 1
		}, 5*time.Second, 20*time.Millisecond)
		assert.Equal(t, []string{"own"}, compliance)
		assert.Equal(t, []string{"own"}, calls)
	})
}
