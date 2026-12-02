package proxy

import (
	"context"
	"net/http"
)

// reqLogCtx is r's context for a log event's .Ctx, so the trace hook
// (logger.TraceHook) adds the request's trace_id and span_id; nil, which adds
// nothing, when there is no request.
func reqLogCtx(r *http.Request) context.Context {
	if r == nil {
		return nil
	}
	return r.Context()
}
