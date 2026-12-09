package grpc

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	protobuf "google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// An edge classifies policy blocks from the body the client was sent and
// sends the flag with the event; the hub stores it on the proxy log. An
// older edge sends none, and its rows stay NULL so the compliance counts
// fall back to the stored body and block events (on6s.5).
func TestEdgePulse_BlockedFlag(t *testing.T) {
	forEachPulseDB(t, func(t *testing.T, db *gorm.DB) {
		server := setupControlServer(t, db)
		t.Cleanup(server.Stop)
		app := models.App{Name: "edge app"}
		require.NoError(t, db.Create(&app).Error)

		event := func(id string, code int32) *pb.AnalyticsEvent {
			return &pb.AnalyticsEvent{RequestId: id, AppId: uint32(app.ID), LlmId: 1, ModelName: "m", Vendor: "openai",
				StatusCode: code, NoUsage: true, Timestamp: timestamppb.New(time.Now())}
		}
		blocked := event("blocked", 400)
		blocked.Blocked, blocked.BlockType = protobuf.Bool(true), models.ViolationFilterBlock
		budget := event("budget", 403)
		budget.Blocked, budget.BlockType = protobuf.Bool(true), models.ViolationBudgetExceeded
		plain := event("plain", 400)
		plain.Blocked = protobuf.Bool(false)
		odd := event("odd", 400)
		odd.Blocked, odd.BlockType = protobuf.Bool(true), "not-a-type"
		old := event("old-edge", 400) // no flag: an older edge

		resp, err := server.SendAnalyticsPulse(context.Background(), &pb.AnalyticsPulse{
			EdgeId: "edge-1", EdgeNamespace: "default", SequenceNumber: 1, TotalRecords: 5,
			AnalyticsEvents: []*pb.AnalyticsEvent{blocked, budget, plain, odd, old},
		})
		require.NoError(t, err)
		require.True(t, resp.Success)

		var logs []models.ProxyLog
		require.Eventually(t, func() bool {
			logs = nil
			return db.Where("app_id = ?", app.ID).Find(&logs).Error == nil && len(logs) == 5
		}, 5*time.Second, 20*time.Millisecond)
		byCode := map[string]models.ProxyLog{}
		for _, l := range logs {
			byCode[l.RequestID] = l
		}
		get := func(id string) models.ProxyLog {
			t.Helper()
			for _, l := range logs {
				if l.RequestID == id || len(l.RequestID) > len(id) && l.RequestID[len(l.RequestID)-len(id):] == id {
					return l
				}
			}
			t.Fatalf("no proxy log for %q in %+v", id, byCode)
			return models.ProxyLog{}
		}
		check := func(id string, want *bool, wantType string) {
			t.Helper()
			l := get(id)
			if want == nil {
				assert.Nil(t, l.Blocked, "%s: an older edge's row stays NULL", id)
			} else if assert.NotNil(t, l.Blocked, id) {
				assert.Equal(t, *want, *l.Blocked, id)
			}
			assert.Equal(t, wantType, l.BlockType, id)
		}
		yes, no := true, false
		check("blocked", &yes, models.ViolationFilterBlock)
		check("budget", &yes, models.ViolationBudgetExceeded)
		check("plain", &no, "")
		check("odd", &yes, "") // an unknown type from an edge is not kept
		check("old-edge", nil, "")
	})
}
