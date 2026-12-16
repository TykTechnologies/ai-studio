package grpc

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// applyEdgePerformance copies what an edge recorded about a request for
// performance analytics (TAS-135) onto its proxy log and chat record. A field
// the edge left unset (not measured, or an older edge) stays NULL, never 0.
// Edge values are untrusted: a negative time, an over-long model name or a
// zero router id is dropped (NULL).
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
		m := *e.AttemptRequestedModel
		l.RequestedModel = &m
	}
	l.GatewayRefused = e.GatewayRefused
	if e.GetRouterId() != 0 {
		id := uint(e.GetRouterId())
		l.RouterID = &id
	}
}

// edgeMS is an edge-reported time in ms, nil when unset or negative.
func edgeMS(v *int64) *int64 {
	if v == nil || *v < 0 {
		return nil
	}
	ms := *v
	return &ms
}
