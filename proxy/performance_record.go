package proxy

import (
	"context"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Performance analytics recording (TAS-135 LP3): the request's landmarks
// and gateway phases (stream_timing.go) become the timing columns of its
// chat record, and its proxy log says which model the attempt asked for,
// which router sent it and whether the gateway itself refused it.

// stampChatTimings fills rec's timing columns from the request's timing.
// A value is set only when both its endpoints were measured; a request
// without a timing (native batch usage, async results) gets none. On the
// inner hop of the gateway's own loopback, the caller side, the outer hop's
// phases and the end-to-end latency come from the outer hop, which it waits
// for (waitOuter): run it in the analysis goroutine.
func stampChatTimings(rec *models.LLMChatRecord, r *http.Request) {
	if rec == nil || r == nil {
		return
	}
	t := streamTimingFrom(r.Context())
	if t == nil {
		return
	}
	t.waitOuter()
	lm := t.landmarks()
	caller := t
	if t.outer != nil {
		caller = t.outer
	}

	streaming := caller.streaming.Load()
	rec.Streaming = &streaming
	rec.ProviderMS = spanMS(lm.UpstreamSentAt, lm.UpstreamDoneAt)
	if streaming {
		rec.TTFTMS = spanMS(lm.Start, lm.CallerFirstToken)
		rec.FirstAnswerMS = spanMS(lm.Start, lm.CallerFirstAnswerToken)
		rec.ProviderTTFTMS = spanMS(lm.UpstreamSentAt, lm.ProviderFirstToken)
		rec.GenerationMS = spanMS(lm.ProviderFirstToken, lm.LastTokenAt)
		// The response filter hold: how much later the caller got the first
		// token than the provider sent it (filters, a tool-call hold,
		// translation of the stream).
		rec.OverheadResponseMS = spanMS(lm.ProviderFirstToken, lm.CallerFirstToken)
	} else {
		rec.OverheadResponseMS = phaseMS(t, phaseResponseFilters, false)
	}
	rec.OverheadAuthMS = phaseMS(t, phaseAuth, false)
	rec.OverheadFiltersMS = phaseMS(t, phaseFilters, false)
	// Translation is NULL on a path that does not translate.
	rec.OverheadTranslateMS = phaseMS(t, phaseTranslate, true)

	// The end-to-end latency, from the request's start (the caller's, on
	// the loopback) to the end of its response: when the hop that wrote to
	// the caller finished, or now, as the analysis runs once the response
	// is out. Every phase above lies within it. Some paths stamp their
	// record with the request's start time (native Bedrock streams), which
	// gives analytics.RecordExchange no end to measure to.
	if rec.TotalTimeMS == 0 {
		end := time.Now()
		if done := caller.doneAt.Load(); done != 0 {
			end = time.Unix(0, done)
		}
		rec.TotalTimeMS = int(end.Sub(caller.start).Milliseconds())
	}
}

// phaseMS is a phase's time in ms, summed over the hop and the outer hop it
// links (both are gateway time the caller waited for). A phase that never
// ran counts 0, or NULL when onlyIfRan.
func phaseMS(t *streamTiming, phase func(*streamTiming) *phaseClock, onlyIfRan bool) *int64 {
	var ns int64
	ran := false
	for h := t; h != nil; h = h.outer {
		c := phase(h)
		ns += c.ns.Load()
		ran = ran || c.ran.Load()
	}
	if onlyIfRan && !ran {
		return nil
	}
	ms := time.Duration(ns).Milliseconds()
	return &ms
}

// spanMS is the time from a to b in ms, nil unless both were measured.
func spanMS(a, b time.Time) *int64 {
	if a.IsZero() || b.IsZero() {
		return nil
	}
	ms := max(b.Sub(a).Milliseconds(), 0)
	return &ms
}

// applyAttemptMarkers stamps a proxy log with what the performance rollup
// needs exactly (TAS-135): the model the attempt asked its LLM for (after
// any router mapping), and whether the gateway itself refused the request.
// Call it after MarkBlock. The gateway refused when it answered with an
// error without calling the provider (auth, budget, rate limit, a request
// filter or guardrail), or blocked the provider's response; a provider
// error, or an upstream failure or timeout, is the provider's answer. A
// request without a timing records neither.
func applyAttemptMarkers(l *models.ProxyLog, ctx context.Context) {
	if m, _ := ctx.Value("model_name").(string); m != "" {
		l.RequestedModel = &m
	}
	t := streamTimingFrom(ctx)
	if t == nil {
		return
	}
	refused := (t.upstreamSentAt.Load() == 0 && l.ResponseCode >= http.StatusBadRequest) ||
		(l.Blocked != nil && *l.Blocked)
	l.GatewayRefused = &refused
}

// gatewayRefused is the GatewayRefused of the proxy log rows the gateway
// writes for a request it refused itself (auth). Never written to.
var gatewayRefused = true
