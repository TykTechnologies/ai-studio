package grpc

import (
	"math"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// applyEdgePerformance copies what an edge recorded about a request for
// performance analytics (TAS-135) onto its proxy log and chat record. A field
// the edge left unset (not measured, or an older edge) stays NULL, never 0.
// Edge values are untrusted: a negative or implausibly large time, an
// over-long model name or a zero router id is dropped (NULL);
// scopePulseRecords has already dropped a router outside the edge's
// namespace.
func applyEdgePerformance(e *pb.AnalyticsEvent, l *models.ProxyLog, rec *models.LLMChatRecord) {
	rec.Streaming = e.Streaming
	rec.TTFTMS = edgeMS(e.TtftMs)
	rec.FirstAnswerMS = edgeMS(e.FirstAnswerMs)
	rec.ProviderTTFTMS = edgeMS(e.ProviderTtftMs)
	rec.ProviderMS = edgeMS(e.ProviderMs)
	rec.GenerationMS = edgeMS(e.GenerationMs)
	rec.OverheadAuthMS = edgeMS(e.OverheadAuthMs)
	rec.OverheadFiltersMS = edgeMS(e.OverheadFiltersMs)
	rec.OverheadTranslateMS = edgeMS(e.OverheadTranslateMs)
	rec.OverheadResponseMS = edgeMS(e.OverheadResponseMs)

	if e.AttemptRequestedModel != nil && len(*e.AttemptRequestedModel) <= maxEdgeRequestedModel {
		l.RequestedModel = e.AttemptRequestedModel
	}
	l.GatewayRefused = e.GatewayRefused
	if e.GetRouterId() != 0 {
		id := uint(e.GetRouterId())
		l.RouterID = &id
	}
}

// maxEdgeTimingMS bounds an edge-reported time, the same range as the
// event's uint32 latency_ms (about 49 days).
const maxEdgeTimingMS = math.MaxUint32

// edgeMS is an edge-reported time in ms, nil when unset, negative or above
// maxEdgeTimingMS. The proto is not changed after ingest, so its pointer is
// shared.
func edgeMS(v *int64) *int64 {
	if v == nil || *v < 0 || *v > maxEdgeTimingMS {
		return nil
	}
	return v
}
