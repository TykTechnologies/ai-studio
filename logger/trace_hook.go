package logger

import (
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel/trace"
)

// Log field names for trace correlation. They follow the OpenTelemetry log
// data model's TraceId/SpanId as the snake_case keys most log pipelines
// (Loki, Elastic, Datadog) recognise.
const (
	FieldTraceID = "trace_id"
	FieldSpanID  = "span_id"
)

// TraceHook adds trace_id and span_id to an event logged with a context that
// carries a valid span context (.Ctx(ctx)): the request's span when tracing is
// on, or the caller's traceparent when it is off. Without one it adds
// nothing. Init installs it on Studio's logger (and zerolog's global one); the
// microgateway installs it on zerolog's global logger. A logger an embedding
// host passes to Use is left as it is: add the hook to it to get the fields.
var TraceHook zerolog.Hook = traceHook{}

type traceHook struct{}

func (traceHook) Run(e *zerolog.Event, _ zerolog.Level, _ string) {
	sc := trace.SpanContextFromContext(e.GetCtx())
	if !sc.IsValid() {
		return
	}
	e.Str(FieldTraceID, sc.TraceID().String()).Str(FieldSpanID, sc.SpanID().String())
}
