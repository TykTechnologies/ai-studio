package grpc

import (
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The edge's request id and the agent tracing span id reach the hub's proxy
// log; the hub used to drop the request id at ingest.
func TestSendAnalyticsPulse_RequestIDAndTraceSpanPersisted(t *testing.T) {
	db := setupPulseTestDB(t)
	server := setupControlServer(t, db)

	pulse := &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 2,
		AnalyticsEvents: []*pb.AnalyticsEvent{
			{RequestId: "req_edge_1", TraceSpanId: "00f067aa0ba902b7", AppId: 1, LlmId: 1, UserId: 3,
				ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200, Timestamp: timestamppb.New(time.Now())},
			{RequestId: "req_edge_2", AppId: 1, LlmId: 1, UserId: 3,
				ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200, Timestamp: timestamppb.New(time.Now())},
		},
	}
	resp, err := server.SendAnalyticsPulse(requestCtx("test"), pulse)
	require.NoError(t, err)
	require.True(t, resp.Success)

	var logs []models.ProxyLog
	require.Eventually(t, func() bool {
		logs = nil
		db.Order("request_id").Find(&logs)
		return len(logs) == 2
	}, 5*time.Second, 50*time.Millisecond)

	assert.Equal(t, "req_edge_1", logs[0].RequestID)
	assert.Equal(t, "00f067aa0ba902b7", logs[0].TraceSpanID)
	assert.Equal(t, "req_edge_2", logs[1].RequestID)
	assert.Empty(t, logs[1].TraceSpanID, "an edge with tracing off sends no span id")
}

// Edge values are untrusted: a malformed span id or request id is cleared at
// ingest instead of being stored (or, over the column size on Postgres,
// failing the row's whole batch) (jyx.88).
func TestSendAnalyticsPulse_MalformedTraceIdentityCleared(t *testing.T) {
	db := setupPulseTestDB(t)
	server := setupControlServer(t, db)

	event := func(requestID, spanID, traceID, model string) *pb.AnalyticsEvent {
		return &pb.AnalyticsEvent{RequestId: requestID, TraceSpanId: spanID, TraceId: traceID, AppId: 1, LlmId: 1, UserId: 3,
			ModelName: model, Vendor: "openai", StatusCode: 200, Timestamp: timestamppb.New(time.Now())}
	}
	pulse := &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 3,
		AnalyticsEvents: []*pb.AnalyticsEvent{
			event(strings.Repeat("r", 65), strings.Repeat("a", 40), strings.Repeat("b", 40), "m1"),
			event("req\nforged", "zz67aa0ba902b7zz", strings.Repeat("z", 32), "m2"),
			event("req_ok", "00F067AA0BA902B7", "4BF92F3577B34DA6A3CE929D0E0E4736", "m3"),
		},
	}
	resp, err := server.SendAnalyticsPulse(requestCtx("test"), pulse)
	require.NoError(t, err)
	require.True(t, resp.Success)

	var logs []models.ProxyLog
	require.Eventually(t, func() bool {
		logs = nil
		db.Order("model_name").Find(&logs)
		return len(logs) == 3
	}, 5*time.Second, 50*time.Millisecond)

	assert.Empty(t, logs[0].RequestID, "over the column size")
	assert.Empty(t, logs[0].TraceSpanID, "not a span id")
	assert.Empty(t, logs[1].RequestID, "control characters")
	assert.Empty(t, logs[1].TraceSpanID, "not hex")
	assert.Equal(t, "req_ok", logs[2].RequestID)
	assert.Equal(t, "00f067aa0ba902b7", logs[2].TraceSpanID, "a valid span id is stored lower-case")

	assert.Empty(t, logs[0].TraceID)
	assert.Empty(t, logs[1].TraceID)
	assert.Equal(t, "4bf92f3577b34da6a3ce929d0e0e4736", logs[2].TraceID)
	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		recs = nil
		db.Order("name").Find(&recs)
		return len(recs) == 3
	}, 5*time.Second, 50*time.Millisecond)
	for i, r := range recs {
		assert.Equal(t, logs[i].TraceSpanID, r.TraceSpanID, r.Name)
	}
}

func TestEdgeTraceIdentityValidation(t *testing.T) {
	assert.Equal(t, "", edgeTraceSpanID(""))
	assert.Equal(t, "", edgeTraceSpanID("0000000000000000"), "the zero span id is no span")
	assert.Equal(t, "00f067aa0ba902b7", edgeTraceSpanID("00f067aa0ba902b7"))
	assert.Equal(t, "", edgeTraceID(""))
	assert.Equal(t, "", edgeTraceID(strings.Repeat("0", 32)), "the zero trace id is no trace")
	assert.Equal(t, strings.Repeat("r", 64), edgeRequestID(strings.Repeat("r", 64)))
	assert.Equal(t, "", edgeRequestID(strings.Repeat("r", 65)))
	assert.Equal(t, "", edgeRequestID("req\x00"))
}

// A call an edge reported is linked to its trace as one of Studio's own is,
// also when its proxy log is gone.
func TestSendAnalyticsPulse_CallLinkedToItsTrace(t *testing.T) {
	db := setupPulseTestDB(t)
	require.NoError(t, db.AutoMigrate(models.AgentTraceModels()...))
	server := setupControlServer(t, db)
	require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: 1, SpanID: []byte{0, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7}, TraceID: make([]byte, 16),
		SessionID: "trace", Kind: "llm", Name: "chat", StartTime: time.Now().UTC(), Status: "ok", ContentState: "off"}).Error)

	resp, err := server.SendAnalyticsPulse(requestCtx("test"), &pb.AnalyticsPulse{
		EdgeId: "edge-1", EdgeNamespace: "test", SequenceNumber: 1, TotalRecords: 1,
		AnalyticsEvents: []*pb.AnalyticsEvent{{RequestId: "req_edge_1", TraceSpanId: "00F067AA0BA902B7", AppId: 1, LlmId: 1, UserId: 3,
			RequestTokens: 3, ResponseTokens: 4, TotalTokens: 7,
			ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200, Timestamp: timestamppb.New(time.Now())}},
	})
	require.NoError(t, err)
	require.True(t, resp.Success)

	var rec models.LLMChatRecord
	require.Eventually(t, func() bool {
		var logs int64
		db.Model(&models.ProxyLog{}).Count(&logs)
		return logs == 1 && db.Limit(1).Find(&rec).RowsAffected == 1
	}, 5*time.Second, 50*time.Millisecond)
	assert.Equal(t, models.RecordSourceEdge, rec.Source)
	require.NoError(t, db.Exec("DELETE FROM proxy_logs").Error)
	traces, err := models.CallTraces(db, models.AgentTraceAppScope{AllApps: true}, []uint{rec.ID})
	require.NoError(t, err)
	assert.Equal(t, models.CallTrace{SessionID: "trace", SpanID: "00f067aa0ba902b7"}, traces[rec.ID])
}
