package scripting

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting/engine"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEngine runs scripts as run does.
func fakeEngine(t *testing.T, run func(in *engine.ScriptInput) (*engine.ScriptOutput, error)) {
	t.Helper()
	prev := engine.Registered()
	t.Cleanup(func() { engine.Register(prev) })
	engine.Register(func(_ []byte, in *engine.ScriptInput, _ services.ServiceInterface) (*engine.ScriptOutput, error) {
		return run(in)
	})
}

func logOnlyScript() *models.Filter {
	return &models.Filter{ID: 7, Name: "dlp", Kind: models.FilterKindScript, Script: []byte("x"), Mode: models.FilterModeLogOnly}
}

func message(role llms.ChatMessageType, text string) llms.MessageContent {
	return llms.MessageContent{Role: role, Parts: []llms.ContentPart{llms.TextPart(text)}}
}

// A log-only script changes nothing, wherever it runs and whatever it
// returns, and its event names what it would have done.
func TestLogOnlyScript_RecordsWhatItWouldHaveDone(t *testing.T) {
	tool := map[string]interface{}{"tool_id": int64(3), "tool_name": "search"}
	const raw = `{"messages":[{"role":"user","content":"hi"}]}`
	proxyRequest := ScriptInput{RawInput: raw, Format: "openai", Messages: []llms.MessageContent{message(llms.ChatMessageTypeHuman, "hi")}}
	block := &ScriptOutput{Block: true, Message: "no", ReasonCode: "x"}
	rewrite := &ScriptOutput{Payload: `{"messages":[]}`}

	for name, tc := range map[string]struct {
		in    ScriptInput
		out   *ScriptOutput
		err   error
		would any // nil: no event
		event string
	}{
		"request blocked":            {proxyRequest, block, nil, "block", LogOnlyEvent},
		"request rewritten":          {proxyRequest, rewrite, nil, "rewrite", LogOnlyEvent},
		"request messages rewritten": {proxyRequest, &ScriptOutput{Messages: []map[string]interface{}{{"role": "user", "content": "h*"}}}, nil, "rewrite", LogOnlyEvent},
		"request messages as given":  {proxyRequest, &ScriptOutput{Messages: []map[string]interface{}{{"role": "user", "content": "hi"}}}, nil, nil, ""},
		"request re-encoded":         {proxyRequest, &ScriptOutput{Payload: `{ "messages": [{"content":"hi","role":"user"}] }`}, nil, nil, ""},
		"request passed":             {proxyRequest, &ScriptOutput{Payload: raw}, nil, nil, ""},
		"request error":              {proxyRequest, nil, errors.New("runtime error"), "block", FilterErrorEvent},
		"chat rewritten":             {ScriptInput{RawInput: "hi", IsChat: true}, &ScriptOutput{Payload: "h*"}, nil, "rewrite", LogOnlyEvent},
		"response blocked":           {ScriptInput{RawInput: "hi", IsResponse: true}, block, nil, "block", LogOnlyEvent},
		"response cannot rewrite":    {ScriptInput{RawInput: "hi", IsResponse: true}, &ScriptOutput{Payload: "h*"}, nil, nil, ""},
		"response error fails open":  {ScriptInput{RawInput: "hi", IsResponse: true}, nil, errors.New("runtime error"), nil, FilterErrorEvent},
		"tool input rewritten":       {ScriptInput{RawInput: "hi", Context: tool}, &ScriptOutput{Payload: "h*"}, nil, "rewrite", LogOnlyEvent},
		"tool output rewritten":      {ScriptInput{RawInput: "hi", IsResponse: true, Context: tool}, &ScriptOutput{Payload: "h*"}, nil, "rewrite", LogOnlyEvent},
		"tool output error":          {ScriptInput{RawInput: "hi", IsResponse: true, Context: tool}, nil, errors.New("script timed out after 5s"), "block", FilterErrorEvent},
	} {
		t.Run(name, func(t *testing.T) {
			fakeEngine(t, func(*engine.ScriptInput) (*engine.ScriptOutput, error) { return tc.out, tc.err })
			in := tc.in
			out, err := NewFilterRunner(logOnlyScript()).RunScript(&in, nil)
			require.NoError(t, err)
			events := out.ComplianceEvents
			out.ComplianceEvents = nil
			assert.Equal(t, passThrough(&tc.in), out, "the call site sees a pass")
			if tc.event == "" {
				assert.Empty(t, events)
				return
			}
			require.Len(t, events, 1)
			ev := events[0]
			assert.Equal(t, tc.event, ev.EventType)
			assert.Equal(t, true, ev.Metadata[LogOnlyKey])
			assert.Equal(t, tc.would, ev.Metadata[WouldBeActionKey])
			assert.NotEqual(t, "block", ev.Metadata["action"], "what counts blocks must not count it")
			assert.NotEqual(t, true, ev.Metadata["blocked"])
			assert.Equal(t, uint(7), ev.Metadata[FilterIDKey])
			assert.Equal(t, tc.err != nil, ev.Metadata[NotCheckedKey] == true)
		})
	}
}

// A panic in a log-only script is one more failure that refuses nothing, and
// its own events are kept, marked.
func TestLogOnlyScript_PanicAndOwnEvents(t *testing.T) {
	fakeEngine(t, func(in *engine.ScriptInput) (*engine.ScriptOutput, error) {
		if in.RawInput == "panic" {
			panic("divide by zero")
		}
		return &ScriptOutput{Block: true, ComplianceEvents: []ComplianceEventOutput{{EventType: "pii", Severity: "info", Description: "seen", Metadata: map[string]interface{}{"log_only": false, "n": 1}}}}, nil
	})
	out, err := NewFilterRunner(logOnlyScript()).RunScript(&ScriptInput{RawInput: "panic"}, nil)
	require.NoError(t, err)
	assert.False(t, out.Block)
	require.Len(t, out.ComplianceEvents, 1)
	assert.NotContains(t, out.ComplianceEvents[0].Description, "divide", "an error can quote the traffic")

	out, err = NewFilterRunner(logOnlyScript()).RunScript(&ScriptInput{RawInput: "x"}, nil)
	require.NoError(t, err)
	require.Len(t, out.ComplianceEvents, 2)
	assert.Equal(t, "pii", out.ComplianceEvents[0].EventType)
	assert.Equal(t, true, out.ComplianceEvents[0].Metadata[LogOnlyKey])
	assert.Equal(t, LogOnlyEvent, out.ComplianceEvents[1].EventType)
}

// A script's error can quote the traffic, such as the URL of a failed call:
// neither the log nor the event repeats it.
func TestLogOnlyScript_ErrorTextIsNotLogged(t *testing.T) {
	var logged bytes.Buffer
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	fakeEngine(t, func(in *engine.ScriptInput) (*engine.ScriptOutput, error) {
		return nil, fmt.Errorf("Get \"https://dlp.internal/check?q=%s\": connection refused", in.RawInput)
	})
	out, err := NewFilterRunner(logOnlyScript()).RunScript(&ScriptInput{RawInput: "MARKER"}, nil)
	require.NoError(t, err)
	assert.Contains(t, logged.String(), "error_class=error")
	assert.NotContains(t, logged.String(), "MARKER")
	assert.NotContains(t, fmt.Sprint(out.ComplianceEvents), "MARKER")
}

// On a stream the filter is recorded once where it would have ended the
// answer, and not run on what an enforcing filter would never have seen.
func TestLogOnlyScript_StreamStopsAtTheWouldBeBlock(t *testing.T) {
	runs := 0
	fakeEngine(t, func(in *engine.ScriptInput) (*engine.ScriptOutput, error) {
		runs++
		if in.ChunkIndex < 2 {
			return nil, errors.New("not yet")
		}
		return &ScriptOutput{Block: true}, nil
	})
	ctx := WithLogOnlyStream(context.Background(), &LogOnlyStream{})
	var types []string
	for i := range 6 {
		out, err := NewFilterRunner(logOnlyScript()).RunScript(&ScriptInput{RawInput: "a", IsResponse: true, IsChunk: true, ChunkIndex: i, Ctx: ctx}, nil)
		require.NoError(t, err)
		for _, ev := range out.ComplianceEvents {
			types = append(types, ev.EventType)
		}
	}
	assert.Equal(t, []string{FilterErrorEvent, LogOnlyEvent}, types)
	assert.Equal(t, 3, runs)
}

// A log-only guardrail returns at once with its configured action in place
// and records it as what it would have done.
func TestLogOnlyGuardrail_RecordsTheConfiguredAction(t *testing.T) {
	freshShadowPool(t, 2, 1<<20)
	for _, action := range []string{guardrails.ActionBlock, guardrails.ActionRedact, guardrails.ActionLog} {
		t.Run(action, func(t *testing.T) {
			fake := slowFake(300 * time.Millisecond)
			fake.caps.Redacts = true
			flag := fake.verdict
			fake.verdict = func(in guardrails.Input) guardrails.Verdict {
				v := flag(in)
				v.Rewritten = map[int]string{}
				for _, s := range in.Segments {
					if strings.Contains(s.Text, "SECRET") {
						v.Rewritten[s.Index] = strings.ReplaceAll(s.Text, "SECRET", "[gone]")
					}
				}
				return v
			}
			f := guardrailFilter("g", false, installFake(t, fmt.Sprintf("fake_log_only_%d", shadowSeq.Add(1)), fake, action))
			f.Mode = models.FilterModeLogOnly
			sink := newEventSink()
			in := &ScriptInput{RawInput: shadowBody, Format: "openai", RecordEvents: sink.record}
			start := time.Now()
			out, err := NewFilterRunner(f).RunScript(in, nil)
			require.NoError(t, err)
			assert.Less(t, time.Since(start), 200*time.Millisecond, "the traffic waited for the guardrail")
			assert.Equal(t, passThrough(in), out)
			evs := sink.wait(t, 1, 5*time.Second)
			var would []any // per kind of text; tool results may have a gentler action
			for _, ev := range evs {
				would = append(would, ev.Metadata[WouldBeActionKey])
				assert.Equal(t, "log", ev.Metadata["action"])
				assert.True(t, strings.HasPrefix(ev.Description, logOnlyPrefix), ev.Description)
			}
			assert.Contains(t, would, action)
		})
	}
}

// A log-only guardrail that fails, or whose upload has no provider calls
// left, refuses nothing, and takes no calls from the enforcing filters.
func TestLogOnlyGuardrail_FailureRefusesNothing(t *testing.T) {
	freshShadowPool(t, 2, 1<<20)
	config := func(fake *fakeProvider) *models.Filter {
		f := guardrailFilter("g", false, installFake(t, fmt.Sprintf("fake_log_only_%d", shadowSeq.Add(1)), fake, guardrails.ActionBlock))
		f.Config["fail_mode"] = "closed"
		f.Mode = models.FilterModeLogOnly
		return f
	}
	run := func(ctx context.Context, f *models.Filter) ComplianceEventOutput {
		sink := newEventSink()
		in := &ScriptInput{RawInput: shadowBody, Format: "openai", RecordEvents: sink.record, Ctx: ctx}
		out, err := NewFilterRunner(f).RunScript(in, nil)
		require.NoError(t, err)
		assert.Equal(t, passThrough(in), out)
		return sink.wait(t, 1, 5*time.Second)[0]
	}
	ev := run(context.Background(), config(&fakeProvider{err: errors.New("down")}))
	assert.Equal(t, "guardrail.error", ev.EventType)
	assert.Equal(t, "block", ev.Metadata[WouldBeActionKey])
	assert.Equal(t, false, ev.Metadata["blocked"])

	ctx := guardrails.WithCallBudget(context.Background(), 1)
	require.NoError(t, guardrails.TakeCall(guardrails.WithLogOnlyCallBudget(ctx)))
	require.NoError(t, guardrails.TakeCall(ctx), "the enforcing filters keep their call")
	require.Error(t, guardrails.TakeCall(guardrails.WithLogOnlyCallBudget(ctx)))

	// Without a recorder (no call site today) it runs inline, still changing nothing.
	in := &ScriptInput{RawInput: shadowBody, Format: "openai"}
	out, err := NewFilterRunner(config(slowFake(0))).RunScript(in, nil)
	require.NoError(t, err)
	assert.False(t, out.Block)
	assert.Equal(t, in.RawInput, out.Payload)
	require.NotEmpty(t, out.ComplianceEvents)
	assert.Equal(t, "block", out.ComplianceEvents[0].Metadata[WouldBeActionKey])
}

// Tool filters fail closed; a log-only one lets the call and the result
// through as they were.
func TestLogOnlyScript_ToolFilters(t *testing.T) {
	id := ToolFilterIdentity{ToolID: 3, ToolName: "search"}
	args := ToolCallArgs{OperationID: "op", Payload: map[string]interface{}{"q": "x"}}
	for name, run := range map[string]func(*engine.ScriptInput) (*engine.ScriptOutput, error){
		"block": func(*engine.ScriptInput) (*engine.ScriptOutput, error) { return &ScriptOutput{Block: true}, nil },
		"rewrite": func(*engine.ScriptInput) (*engine.ScriptOutput, error) {
			return &ScriptOutput{Payload: "not JSON"}, nil
		},
		"error": func(*engine.ScriptInput) (*engine.ScriptOutput, error) { return nil, errors.New("boom") },
	} {
		t.Run(name, func(t *testing.T) {
			fakeEngine(t, run)
			f := *logOnlyScript()
			got, stop, err := RunToolInputFilters(context.Background(), []models.Filter{f}, nil, args, id)
			require.NoError(t, err)
			assert.Nil(t, stop)
			assert.Equal(t, args, got)
			f.ResponseFilter = true
			body, stop, err := RunToolOutputFilters(context.Background(), []models.Filter{f}, nil, `{"a": 1}`, id)
			require.NoError(t, err)
			assert.Nil(t, stop)
			assert.Equal(t, `{"a": 1}`, body)

			f.Mode = models.FilterModeEnforce
			body, stop, err = RunToolOutputFilters(context.Background(), []models.Filter{f}, nil, `{"a": 1}`, id)
			assert.True(t, err != nil || stop != nil || body == "not JSON", "enforcing acts as before")
		})
	}
}
