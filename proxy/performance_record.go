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
	// The provider's time: upstream sent to done, less the response filter
	// evaluation the read loop waited for meanwhile (gateway time). The
	// provider TTFT and the generation time leave out the part of it before
	// their reads, so provider = provider TTFT + generation (+ the events
	// after the last token). The read loop cannot tell a hold that kept an
	// arrived event back from one during which the provider was still
	// working, so it leaves out both: the values can undercount the
	// provider, never overcount it with guardrail time. Stamping the
	// arrival of each read ahead of the filters would make them exact
	// (midsommar-clean-yve1.77).
	rec.ProviderMS = netSpanMS(lm.UpstreamSentAt, lm.UpstreamDoneAt, lm.HeldInProvider)
	if streaming {
		rec.TTFTMS = spanMS(lm.Start, lm.CallerFirstToken)
		rec.FirstAnswerMS = spanMS(lm.Start, lm.CallerFirstAnswerToken)
		rec.ProviderTTFTMS = netSpanMS(lm.UpstreamSentAt, lm.ProviderFirstToken, lm.HeldBeforeFirstToken)
		rec.GenerationMS = netSpanMS(lm.ProviderFirstToken, lm.LastTokenAt, lm.HeldBeforeLastToken-lm.HeldBeforeFirstToken)
	}
	// Response filters: the time the gateway spent evaluating them, on a
	// stream every pass (the ones that held the first token, those later
	// on, and the end-of-stream pass). TTFT − provider TTFT still shows
	// how much later the caller got the first token.
	rec.OverheadResponseMS = phaseMS(t, phaseResponseFilters, false)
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
	return netSpanMS(a, b, 0)
}

// netSpanMS is the time from a to b less held (gateway time within it) in
// ms, nil unless both were measured.
func netSpanMS(a, b time.Time, held time.Duration) *int64 {
	if a.IsZero() || b.IsZero() {
		return nil
	}
	ms := max((b.Sub(a) - held).Milliseconds(), 0)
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

// refusedByGateway is a fresh GatewayRefused value of true, for the rows the
// gateway writes for a request it refused itself (auth).
func refusedByGateway() *bool {
	v := true
	return &v
}
