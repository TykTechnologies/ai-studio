package grpc

import (
	"strings"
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

// TAS-135 LP4: an edge sends a request's performance timings and attempt
// markers with its event, and the hub stores them on the chat record and
// proxy log. An older edge sends none, and every column stays NULL (never
// 0); untrusted values out of range are dropped, and so is a router id outside
// the edge's namespace or without a known router kind (id and slug). Postgres in CI
// (_Postgres).
func TestEdgePulse_Performance_Postgres(t *testing.T) {
	forEachPulseDB(t, func(t *testing.T, db *gorm.DB) {
		server := setupControlServer(t, db)
		t.Cleanup(server.Stop)
		app := models.App{Name: "edge app"}
		require.NoError(t, db.Create(&app).Error)
		ownRouter := models.ModelRouter{Name: "own", Slug: "own", Namespace: "default"}
		otherRouter := models.ModelRouter{Name: "other", Slug: "other", Namespace: "team-b"}
		require.NoError(t, db.Create(&ownRouter).Error)
		require.NoError(t, db.Create(&otherRouter).Error)

		event := func(gatewayID string) *pb.AnalyticsEvent {
			return &pb.AnalyticsEvent{RequestId: gatewayID, GatewayRequestId: gatewayID, AppId: uint32(app.ID), LlmId: 1,
				ModelName: "gpt-4o", Vendor: "openai", StatusCode: 200, TotalTokens: 30, RequestTokens: 10,
				ResponseTokens: 20, LatencyMs: 900, Timestamp: timestamppb.New(time.Now())}
		}
		// Request ids in the shape requestid mints, so the hub keeps them.
		const newID, oldID, oddID = "01J0000000000000000000NEW1", "01J0000000000000000000OLD1", "01J0000000000000000000ODD1"
		const otherNSID, noKindID = "01J0000000000000000000OTH1", "01J0000000000000000000NOK1"
		const otherSlugID, ownSlugID = "01J0000000000000000000SLG1", "01J0000000000000000000SLG2"
		stream := event(newID)
		stream.Streaming = protobuf.Bool(true)
		stream.TtftMs, stream.FirstAnswerMs, stream.ProviderTtftMs = protobuf.Int64(120), protobuf.Int64(150), protobuf.Int64(100)
		stream.ProviderMs, stream.GenerationMs = protobuf.Int64(800), protobuf.Int64(690)
		stream.OverheadAuthMs, stream.OverheadFiltersMs = protobuf.Int64(3), protobuf.Int64(0)
		stream.OverheadTranslateMs, stream.OverheadResponseMs = protobuf.Int64(2), protobuf.Int64(5)
		stream.AttemptRequestedModel = protobuf.String("gpt-4o-mini")
		stream.GatewayRefused = protobuf.Bool(false)
		stream.RouterKind, stream.RouterSlug = "model_router", "own"
		stream.RouterId = protobuf.Uint32(uint32(ownRouter.ID))

		old := event(oldID) // an older edge: no performance fields

		odd := event(oddID)
		odd.TtftMs = protobuf.Int64(-5)
		odd.ProviderMs = protobuf.Int64(40)
		odd.GenerationMs = protobuf.Int64(maxEdgeTimingMS + 1)
		odd.AttemptRequestedModel = protobuf.String(strings.Repeat("m", maxEdgeRequestedModel+1))
		odd.RouterId = protobuf.Uint32(0)

		otherNS := event(otherNSID) // another namespace's router
		otherNS.RouterKind = "model_router"
		otherNS.RouterId = protobuf.Uint32(uint32(otherRouter.ID))
		noKind := event(noKindID) // a router id without a router kind
		noKind.RouterId = protobuf.Uint32(uint32(ownRouter.ID))
		otherSlug := event(otherSlugID) // an older edge naming another namespace's router by slug
		otherSlug.RouterKind, otherSlug.RouterSlug = "model_router", "other"
		ownSlug := event(ownSlugID) // an older edge naming its own router by slug
		ownSlug.RouterKind, ownSlug.RouterSlug = "model_router", "own"
		ownSlug.AttemptRequestedModel = protobuf.String("") // empty is no model

		resp, err := server.SendAnalyticsPulse(edgeCtx("default"), &pb.AnalyticsPulse{
			EdgeId: "edge-1", EdgeNamespace: "default", SequenceNumber: 1, TotalRecords: 7,
			AnalyticsEvents: []*pb.AnalyticsEvent{stream, old, odd, otherNS, noKind, otherSlug, ownSlug},
		})
		require.NoError(t, err)
		require.True(t, resp.Success)

		recs := map[string]models.LLMChatRecord{}
		logs := map[string]models.ProxyLog{}
		require.Eventually(t, func() bool {
			var r []models.LLMChatRecord
			var l []models.ProxyLog
			if db.Where("app_id = ?", app.ID).Find(&r).Error != nil || db.Where("app_id = ?", app.ID).Find(&l).Error != nil {
				return false
			}
			for _, x := range r {
				recs[x.RequestID] = x
			}
			for _, x := range l {
				logs[x.RequestID] = x
			}
			return len(recs) == 7 && len(logs) == 7
		}, 5*time.Second, 20*time.Millisecond)

		ms := func(v int64) *int64 { return &v }
		rec := recs[newID]
		if assert.NotNil(t, rec.Streaming) {
			assert.True(t, *rec.Streaming)
		}
		assert.Equal(t, ms(120), rec.TTFTMS)
		assert.Equal(t, ms(150), rec.FirstAnswerMS)
		assert.Equal(t, ms(100), rec.ProviderTTFTMS)
		assert.Equal(t, ms(800), rec.ProviderMS)
		assert.Equal(t, ms(690), rec.GenerationMS)
		assert.Equal(t, ms(3), rec.OverheadAuthMS)
		assert.Equal(t, ms(0), rec.OverheadFiltersMS, "a measured 0 stays 0")
		assert.Equal(t, ms(2), rec.OverheadTranslateMS)
		assert.Equal(t, ms(5), rec.OverheadResponseMS)
		assert.Equal(t, 900, rec.TotalTimeMS)
		l := logs[newID]
		if assert.NotNil(t, l.RequestedModel) {
			assert.Equal(t, "gpt-4o-mini", *l.RequestedModel)
		}
		if assert.NotNil(t, l.GatewayRefused) {
			assert.False(t, *l.GatewayRefused)
		}
		if assert.NotNil(t, l.RouterID) {
			assert.Equal(t, ownRouter.ID, *l.RouterID)
		}
		assert.Equal(t, "own", l.RouterSlug)

		// An older edge: every column NULL, the end-to-end latency kept.
		rec = recs[oldID]
		for name, v := range map[string]*int64{"ttft": rec.TTFTMS, "first_answer": rec.FirstAnswerMS,
			"provider_ttft": rec.ProviderTTFTMS, "provider": rec.ProviderMS, "generation": rec.GenerationMS,
			"auth": rec.OverheadAuthMS, "filters": rec.OverheadFiltersMS, "translate": rec.OverheadTranslateMS,
			"response": rec.OverheadResponseMS} {
			assert.Nil(t, v, "older edge: %s stays NULL", name)
		}
		assert.Nil(t, rec.Streaming)
		assert.Equal(t, 900, rec.TotalTimeMS)
		l = logs[oldID]
		assert.Nil(t, l.RequestedModel)
		assert.Nil(t, l.GatewayRefused)
		assert.Nil(t, l.RouterID)

		// Untrusted values out of range are dropped, the rest kept.
		rec, l = recs[oddID], logs[oddID]
		assert.Nil(t, rec.TTFTMS, "a negative time is dropped")
		assert.Equal(t, ms(40), rec.ProviderMS)
		assert.Nil(t, rec.GenerationMS, "a time beyond the latency_ms range is dropped")
		assert.Nil(t, l.RequestedModel, "an over-long model name is dropped")
		assert.Nil(t, l.RouterID, "router id 0 is no router")

		// A router id the edge may not attribute to: the id is dropped, the
		// record kept.
		assert.Nil(t, logs[otherNSID].RouterID, "another namespace's router is dropped")
		assert.Equal(t, "model_router", logs[otherNSID].RouterKind)
		assert.Nil(t, logs[noKindID].RouterID, "a router id without a kind is dropped")
		assert.Nil(t, logs[otherSlugID].RouterID)
		assert.Empty(t, logs[otherSlugID].RouterSlug, "another namespace's router slug is dropped")
		assert.Equal(t, "own", logs[ownSlugID].RouterSlug, "its own router's slug is kept")
		assert.Nil(t, logs[ownSlugID].RequestedModel, "an empty model is NULL")
	})
}
