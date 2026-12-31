package scripting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"strings"
	"sync"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// Log-only mode (models.FilterModeLogOnly): the filter runs as configured,
// the traffic goes on as if it were not attached, and its compliance events
// say what it would have done. A guardrail is evaluated on the shadow pool,
// like a shadow filter; a script runs in place under its usual time limit.

const (
	// LogOnlyKey marks, in a compliance event's metadata, an event of a filter
	// in log-only mode.
	LogOnlyKey = "log_only"
	// NotCheckedKey marks an event about traffic the filter did not check: it
	// failed, ran out of time or could not be given it.
	NotCheckedKey = "not_checked"
	// WouldBeActionKey is what the filter would have done: a guardrail action
	// (block, redact, ...) or WouldBeRewrite. The event's action is then log, so
	// that counts of blocks and redactions hold only real ones.
	WouldBeActionKey = "would_be_action"
	// WouldBeRewrite: a script would have changed the text.
	WouldBeRewrite = "rewrite"

	// LogOnlyEvent is the event of a log-only script that would have acted.
	LogOnlyEvent = "filter.log_only"
	// FilterErrorEvent is the event of a filter that could not run.
	FilterErrorEvent = "filter.error"
	// UnscreenedEvent is the event of a log-only filter that was not given the
	// traffic.
	UnscreenedEvent = "filter.unscreened"

	exceptionIgnoredEvent = "guardrail.exception_ignored"
)

// logOnlyRunner runs a filter in log-only mode: whatever inner returns, the
// output is pass-through and there is no error.
type logOnlyRunner struct {
	filter *models.Filter
	inner  FilterRunner
}

func (l *logOnlyRunner) RunScript(input *ScriptInput, svc services.ServiceInterface) (*ScriptOutput, error) {
	var stream *LogOnlyStream
	if input.IsChunk {
		stream = logOnlyStreamOf(input.Ctx)
	}
	if stream.stopped(l.filter.ID) {
		return passThrough(input), nil
	}
	in := *input
	if in.Ctx != nil {
		in.Ctx = guardrails.WithLogOnlyCallBudget(in.Ctx)
	}
	if record := input.RecordEvents; record != nil {
		in.RecordEvents = func(ctx context.Context, name string, out *ScriptOutput) {
			if out = stream.note(l.filter.ID, MarkLogOnly(out)); out != nil {
				record(ctx, name, out)
			}
		}
	}
	out, err := l.inner.RunScript(&in, svc)
	if err != nil {
		if in.Ctx != nil && errors.Is(in.Ctx.Err(), context.Canceled) {
			return passThrough(input), nil // the caller has gone; the filter did not fail
		}
		class, _ := failureClass(err) // the error can quote the traffic
		slog.Warn("log-only filter could not run; the traffic went on",
			"filter_name", l.filter.Name, "error_class", class)
		out = logOnlyFailure(l.filter, &in, err)
	} else if !l.filter.IsGuardrail() {
		out = scriptWouldBe(l.filter, &in, out)
	}
	res := passThrough(input)
	if out = stream.note(l.filter.ID, MarkLogOnly(out)); out != nil {
		res.ComplianceEvents = out.ComplianceEvents
	}
	return res, nil
}

// scriptWouldBe adds to a script's events one that names what its output
// would have done, if anything.
func scriptWouldBe(f *models.Filter, in *ScriptInput, out *ScriptOutput) *ScriptOutput {
	if out == nil {
		return nil
	}
	action, verb := "", ""
	rewritten := false
	if in.Rewritten != nil && !out.Block {
		body, refusal := in.Rewritten(out)
		if refusal != "" {
			events := append([]ComplianceEventOutput(nil), out.ComplianceEvents...)
			return &ScriptOutput{Block: true, ComplianceEvents: append(events, NotAppliedEvent(f, refusal, requestIDOf(in)))}
		}
		rewritten = otherText(in, body)
	} else {
		rewritten = rewrites(in, out)
	}
	switch {
	case out.Block:
		action, verb = guardrails.ActionBlock, "blocked"
	case rewritten:
		action, verb = WouldBeRewrite, "rewritten"
	default:
		return out
	}
	severity := "info"
	if out.Block {
		severity = "warning"
	}
	events := append([]ComplianceEventOutput(nil), out.ComplianceEvents...)
	return &ScriptOutput{Block: out.Block, ComplianceEvents: append(events, ComplianceEventOutput{
		EventType:   LogOnlyEvent,
		Severity:    severity,
		Description: fmt.Sprintf("filter %q would have %s the %s", f.Name, verb, subject(in)),
		Metadata:    eventScope(f, in, map[string]interface{}{"action": action}),
	})}
}

// NotAppliedEvent is the event of a script whose edit of the messages can't be
// written into the request, which refuses it.
func NotAppliedEvent(f *models.Filter, reason, requestID string) ComplianceEventOutput {
	meta := map[string]interface{}{FilterIDKey: f.ID, "reason": reason, "blocked": true}
	if requestID != "" {
		meta["request_id"] = requestID
	}
	return ComplianceEventOutput{
		EventType:   FilterErrorEvent,
		Severity:    "warning",
		Description: fmt.Sprintf("filter %q changed messages in a way that can't be written into the request; the gateway refuses such a request", f.Name),
		Metadata:    meta,
	}
}

// rewrites reports whether the call site would have changed the text: LLM
// response filters only block, and only a proxy request takes Messages.
func rewrites(in *ScriptInput, out *ScriptOutput) bool {
	_, tool := in.Context["tool_id"]
	if in.IsResponse && !tool {
		return false
	}
	if len(out.Messages) > 0 && !tool && !in.IsChat {
		return !sameMessages(in.Messages, out.Messages)
	}
	return otherText(in, out.Payload)
}

// otherText reports whether text, "" for none, differs from the input's.
func otherText(in *ScriptInput, text string) bool {
	return text != "" && text != in.RawInput && !sameJSON(text, in.RawInput)
}

// sameMessages reports whether out is the messages the script was given: a
// script may hand them back unchanged.
func sameMessages(in []llms.MessageContent, out []map[string]interface{}) bool {
	if len(in) != len(out) {
		return false
	}
	for i, m := range in {
		if content, ok := out[i]["content"].(string); !ok || content != messageText(m) {
			return false
		}
		if role, _ := out[i]["role"].(string); role != scriptRole(m.Role) {
			return false
		}
	}
	return true
}

// scriptRole is a message's role as scripts see it.
func scriptRole(r llms.ChatMessageType) string {
	switch r {
	case llms.ChatMessageTypeHuman:
		return "user"
	case llms.ChatMessageTypeAI:
		return "assistant"
	case llms.ChatMessageTypeSystem, llms.ChatMessageTypeTool, llms.ChatMessageTypeFunction:
		return string(r)
	}
	return "unknown"
}

func sameJSON(a, b string) bool {
	var x, y any
	return json.Unmarshal([]byte(a), &x) == nil && json.Unmarshal([]byte(b), &y) == nil && reflect.DeepEqual(x, y)
}

// failureClass is what a filter's error is recorded as, and in words.
func failureClass(err error) (class, what string) {
	switch {
	case errors.Is(err, guardrails.ErrCallBudget):
		return "call_budget", "needed more guardrail provider calls than one upload may make"
	case errors.Is(err, context.DeadlineExceeded), strings.Contains(err.Error(), "timed out"):
		return "timeout", "ran out of time"
	}
	return "error", "failed"
}

// logOnlyFailure is the event of a log-only filter that returned an error.
// The error can quote the traffic, so only its class is recorded. A script
// that fails on an LLM's response lets it through in either mode.
func logOnlyFailure(f *models.Filter, in *ScriptInput, err error) *ScriptOutput {
	class, what := failureClass(err)
	_, tool := in.Context["tool_id"]
	refuses := f.IsGuardrail() || !in.IsResponse || tool
	meta := map[string]interface{}{"error_class": class, "blocked": refuses, NotCheckedKey: true}
	would := "let it through"
	if refuses {
		would = "blocked it"
	}
	return &ScriptOutput{Block: refuses, ComplianceEvents: []ComplianceEventOutput{{
		EventType:   FilterErrorEvent,
		Severity:    "warning",
		Description: fmt.Sprintf("filter %q did not check the %s: it %s, and enforcing would have %s", f.Name, subject(in), what, would),
		Metadata:    eventScope(f, in, meta),
	}}}
}

// Unscreened is the event of a log-only filter for traffic it was not given;
// why says so without quoting the traffic. refused: an enforcing filter would
// have refused it for that.
func Unscreened(f *models.Filter, why string, refused bool, requestID string) *ScriptOutput {
	meta := map[string]interface{}{FilterIDKey: f.ID, NotCheckedKey: true}
	if refused {
		meta["blocked"] = true
		why += "; enforcing would have blocked it"
	}
	if requestID != "" {
		meta["request_id"] = requestID
	}
	return MarkLogOnly(&ScriptOutput{Block: refused, ComplianceEvents: []ComplianceEventOutput{{
		EventType:   UnscreenedEvent,
		Severity:    "warning",
		Description: fmt.Sprintf("filter %q did not check the traffic: %s", f.Name, why),
		Metadata:    meta,
	}}})
}

// eventScope adds to meta which filter, request and tool an event is about.
func eventScope(f *models.Filter, in *ScriptInput, meta map[string]interface{}) map[string]interface{} {
	if f.ID != 0 {
		meta[FilterIDKey] = f.ID
	}
	if id := requestIDOf(in); id != "" {
		meta["request_id"] = id
	}
	for _, k := range []string{"tool_id", "tool_name"} {
		if v, ok := in.Context[k]; ok {
			meta[k] = v
		}
	}
	return meta
}

// subject names what a filter was given.
func subject(in *ScriptInput) string {
	_, tool := in.Context["tool_id"]
	switch {
	case tool && in.IsResponse, in.Format == FormatToolResult:
		return "tool result"
	case tool, in.Format == FormatToolCall:
		return "tool call"
	case in.IsResponse:
		return "response"
	}
	return "request"
}

const logOnlyPrefix = "log-only, the traffic was not changed: "

// MarkLogOnly turns the output of an enforcing run into the record of a
// log-only one: nothing is blocked or changed, and each event's action moves
// to WouldBeActionKey. It returns nil for nil. An output it already marked is
// returned as it is, apart from Block.
func MarkLogOnly(out *ScriptOutput) *ScriptOutput {
	if out == nil {
		return nil
	}
	marked := &ScriptOutput{}
	for _, ev := range out.ComplianceEvents {
		meta := maps.Clone(ev.Metadata)
		if meta == nil {
			meta = map[string]interface{}{}
		}
		if done, _ := meta[LogOnlyKey].(bool); !done {
			meta[LogOnlyKey] = true
			delete(meta, OwnerVisibleKey) // it did not act on the App's request
			ev.Description = logOnlyPrefix + ev.Description
			markWouldBe(ev.EventType, meta)
		}
		ev.Metadata = meta
		marked.ComplianceEvents = append(marked.ComplianceEvents, ev)
	}
	return marked
}

func markWouldBe(eventType string, meta map[string]interface{}) {
	if isFailureEvent(eventType) {
		meta[NotCheckedKey] = true
	}
	action, _ := meta["action"].(string)
	blocked, _ := meta["blocked"].(bool)
	reason, _ := meta["reason"].(string)
	switch {
	case eventType == exceptionIgnoredEvent, eventType == JudgeEventType:
		return // about an exception or the judge's opinion, not an action
	case reason == unscannedShadowDropped:
		return // nobody knows
	case blocked:
		action = guardrails.ActionBlock
		meta["blocked"] = false
	case action == "":
		return
	}
	meta[WouldBeActionKey] = action
	meta["action"] = guardrails.ActionLog
}

// LogOnlyStream is what the log-only filters of one streamed answer have
// recorded. Enforcing, a filter that blocks ends the stream, so once one
// would have, it is not run on the rest; and one that keeps failing says so
// once. The methods of a nil *LogOnlyStream remember nothing.
type LogOnlyStream struct {
	mu      sync.Mutex
	blocked map[uint]bool
	failed  map[uint]bool
}

type logOnlyStreamKey struct{}

// WithLogOnlyStream returns ctx for the filters of one streamed answer.
func WithLogOnlyStream(ctx context.Context, s *LogOnlyStream) context.Context {
	return context.WithValue(ctx, logOnlyStreamKey{}, s)
}

func logOnlyStreamOf(ctx context.Context) *LogOnlyStream {
	if ctx == nil {
		return nil
	}
	s, _ := ctx.Value(logOnlyStreamKey{}).(*LogOnlyStream)
	return s
}

// NoteLogOnly is MarkLogOnly for what a call site records of f itself; nil
// when the LogOnlyStream of ctx has it already.
func NoteLogOnly(ctx context.Context, f *models.Filter, out *ScriptOutput) *ScriptOutput {
	return logOnlyStreamOf(ctx).note(f.ID, MarkLogOnly(out))
}

func (s *LogOnlyStream) stopped(id uint) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blocked[id]
}

// note returns out, marked by MarkLogOnly, or nil when the stream would have
// ended before it or it only repeats that the filter fails.
func (s *LogOnlyStream) note(id uint, out *ScriptOutput) *ScriptOutput {
	if s == nil || out == nil || len(out.ComplianceEvents) == 0 {
		return out
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.blocked[id] {
		return nil
	}
	if s.blocked == nil {
		s.blocked, s.failed = map[uint]bool{}, map[uint]bool{}
	}
	failure := true
	for _, ev := range out.ComplianceEvents {
		failure = failure && (ev.EventType == FilterErrorEvent || isFailureEvent(ev.EventType))
		if ev.Metadata[WouldBeActionKey] == guardrails.ActionBlock {
			s.blocked[id] = true
		}
	}
	if failure {
		if s.failed[id] {
			return nil
		}
		s.failed[id] = true
	}
	return out
}
