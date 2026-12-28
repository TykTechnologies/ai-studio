package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/streamtools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToolCallDelta(t *testing.T) {
	t.Run("carries id, name and arguments", func(t *testing.T) {
		d := toolCallDelta(0, map[string]interface{}{
			"id":   "call_1",
			"type": "function",
			"function": map[string]interface{}{
				"name":      "get_weather",
				"arguments": `{"city":"London"}`,
			},
		})

		assert.Equal(t, 0, d.Index)
		assert.Equal(t, "call_1", d.ID)
		assert.Equal(t, "function", d.Type)
		require.NotNil(t, d.Function)
		assert.Equal(t, "get_weather", d.Function.Name)
		assert.True(t, json.Valid([]byte(d.Function.Arguments)))
	})

	t.Run("defaults an absent type to function", func(t *testing.T) {
		// Anthropic's driver leaves Type empty; OpenAI's schema pins it.
		d := toolCallDelta(1, map[string]interface{}{
			"id":       "call_2",
			"function": map[string]interface{}{"name": "f", "arguments": `{}`},
		})
		assert.Equal(t, "function", d.Type)
		assert.Equal(t, 1, d.Index, "index is how a client reassembles fragments")
	})

	t.Run("empty arguments become an empty object", func(t *testing.T) {
		// Clients concatenate argument fragments and unmarshal the result; ""
		// fails with "unexpected end of JSON input".
		d := toolCallDelta(0, map[string]interface{}{
			"id":       "call_3",
			"function": map[string]interface{}{"name": "f"},
		})
		require.NotNil(t, d.Function)
		assert.True(t, json.Valid([]byte(d.Function.Arguments)))
	})
}

// A streamed tool call has to survive the round trip through the chunk struct,
// index included: it is omitempty-free for a reason - index 0 is the common case.
func TestChatCompletionChunkCarriesToolCalls(t *testing.T) {
	chunk := ChatCompletionChunk{
		ID:      "chatcmpl-1",
		Object:  "chat.completion.chunk",
		Created: 1,
		Model:   "m",
		Choices: []ChatCompletionChunkChoice{{
			Index: 0,
			Delta: ChatCompletionDelta{
				Role: "assistant",
				ToolCalls: []ChatCompletionToolCallDelta{{
					Index:    0,
					ID:       "call_1",
					Type:     "function",
					Function: &ChatCompletionFunctionDelta{Name: "get_weather", Arguments: `{"city":"London"}`},
				}},
			},
		}},
	}

	raw, err := json.Marshal(chunk)
	require.NoError(t, err)

	var decoded struct {
		Choices []struct {
			Delta struct {
				Role      string `json:"role"`
				ToolCalls []struct {
					Index    *int   `json:"index"`
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	require.Len(t, decoded.Choices, 1)
	require.Len(t, decoded.Choices[0].Delta.ToolCalls, 1)

	tc := decoded.Choices[0].Delta.ToolCalls[0]
	require.NotNil(t, tc.Index, "index must be on the wire even when it is 0")
	assert.Equal(t, 0, *tc.Index)
	assert.Equal(t, "call_1", tc.ID)
	assert.Equal(t, "function", tc.Type)
	assert.Equal(t, "get_weather", tc.Function.Name)
	assert.Equal(t, `{"city":"London"}`, tc.Function.Arguments)
}

// A text-only delta must not sprout an empty tool_calls array: clients that test
// for the key's presence would see a tool call that never happened.
func TestTextDeltaOmitsToolCalls(t *testing.T) {
	raw, err := json.Marshal(ChatCompletionDelta{Content: "hi"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"content":"hi"}`, string(raw))
}

// Fireworks streamed an empty argument fragment immediately before the
// last brace. Replay the fragment boundaries through the /ai/ translator.
// The client must see exactly the two calls it can send results for.
func TestStreamedToolCalls_FireworksEmptyContinuation(t *testing.T) {
	t.Parallel()
	vendor := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, delta := range []string{
			`{"index":0,"id":"call_a","type":"function","function":{"name":"inspect","arguments":""}}`,
			`{"index":0,"function":{"arguments":"{\"request\":{\"action\": \""}}`,
			`{"index":0,"function":{"arguments":"inspect\", \"path\":"}}`,
			`{"index":0,"function":{"arguments":" \"gateway/mw"}}`,
			`{"index":0,"function":{"arguments":"_limit.go\""}}`,
			`{"index":0,"function":{"arguments":"}"}}`,
			`{"index":0,"function":{"arguments":"}"}}`,
			`{"index":1,"id":"call_b","type":"function","function":{"name":"inspect","arguments":""}}`,
			`{"index":1,"function":{"arguments":"{\"request\":"}}`,
			`{"index":1,"function":{"arguments":"{\"action\": \"inspect"}}`,
			`{"index":1,"function":{"arguments":"\", \"query\": \"Test"}}`,
			`{"index":1,"function":{"arguments":"Retry\"}"}}`,
			`{"index":1,"function":{"arguments":""}}`,
			`{"index":1,"function":{"arguments":"}"}}`,
		} {
			fmt.Fprintf(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[%s]},"finish_reason":null}]}`+"\n\n", delta)
		}
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	}
	h := newFailoverHarness(t, vendor, serveStatus(503), nil)
	resp, body := h.post("/ai/primary/v1/chat/completions", `{"stream":true,"model":"gpt-4o","messages":[{"role":"user","content":"Inspect the limiter and its test"}],"tools":[{"type":"function","function":{"name":"inspect","parameters":{"type":"object"}}}]}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	_, chunks := streamedText(t, body)
	var calls []ChatCompletionToolCallDelta
	var finishes []string
	for _, chunk := range chunks {
		for _, choice := range chunk.Choices {
			calls = append(calls, choice.Delta.ToolCalls...)
			if choice.FinishReason != nil {
				finishes = append(finishes, *choice.FinishReason)
			}
		}
	}
	require.Len(t, calls, 2, string(body))
	for i, want := range []struct{ id, args string }{
		{"call_a", `{"request":{"action":"inspect","path":"gateway/mw_limit.go"}}`},
		{"call_b", `{"request":{"action":"inspect","query":"TestRetry"}}`},
	} {
		assert.Equal(t, i, calls[i].Index)
		assert.Equal(t, want.id, calls[i].ID)
		assert.Equal(t, "function", calls[i].Type)
		require.NotNil(t, calls[i].Function)
		assert.Equal(t, "inspect", calls[i].Function.Name)
		assert.JSONEq(t, want.args, calls[i].Function.Arguments)
	}
	assert.Equal(t, []string{"tool_calls"}, finishes)
}

// A committed stream cannot fail over or send a second HTTP status. Never
// expose a nameless tool to a client that has already received text.
func TestStreamedToolCalls_MissingNameAfterText(t *testing.T) {
	t.Parallel()
	vendor := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"content":"checking"}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	}
	h := newFailoverHarness(t, vendor, serveOpenAIText("unexpected fallback"), nil)
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	text, chunks := streamedText(t, body)
	assert.Equal(t, "checking", text)
	for _, chunk := range chunks {
		for _, choice := range chunk.Choices {
			assert.Empty(t, choice.Delta.ToolCalls)
		}
	}
	var gotError, done bool
	for _, line := range strings.Split(string(body), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			done = true
			break
		}
		var frame struct {
			Error json.RawMessage `json:"error"`
		}
		require.NoError(t, json.Unmarshal([]byte(data), &frame))
		if len(frame.Error) != 0 {
			assert.Contains(t, string(frame.Error), "missing its function name")
			gotError = true
		}
	}
	assert.True(t, gotError)
	assert.True(t, done)
	assert.Empty(t, h.fallbackVendor.calls())
}

// The guardrail sees the same distinct calls as the translator. Raw
// pass-through bytes must be identical after the hold is released.
func TestStreamedToolCalls_HoldReusedIndex(t *testing.T) {
	t.Parallel()
	h := newToolCallHold("openai")
	var wire []byte
	observe := func(data string) bool {
		raw := []byte("data: " + data + "\n\n")
		wire = append(wire, raw...)
		release, ready := h.observe(streamEvent{raw: raw, data: []byte(data)})
		require.Empty(t, release)
		return ready
	}
	for _, delta := range []string{
		`{"id":"a","type":"function","function":{"name":"now","arguments":"{"}}`,
		`{"index":0,"function":{"arguments":"}"}}`,
		`{"index":"0","id":"b","type":"function","function":{"arguments":"{"}}`,
		`{"index":0.0,"function":{"name":"weather","arguments":"}"}}`,
		`{"index":0,"type":"function","function":{"name":"weather","arguments":""}}`,
		`{"function":{"name":"lookup","arguments":"["}}`,
		`{"function":{"arguments":"]"}}`,
	} {
		require.False(t, observe(`{"choices":[{"index":0,"delta":{"tool_calls":[`+delta+`]}}]}`))
	}
	require.True(t, observe(`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`))
	raw, calls, overflow := h.take()
	require.Empty(t, overflow)
	require.Equal(t, wire, raw)
	require.Len(t, calls, 3)
	wire = append(wire, []byte("data: [DONE]\n\n")...)
	capture := newStreamCapture("text/event-stream", "openai", 0, captureFP)
	capture.Feed(wire)
	traced := capture.Finish().Extracts
	require.False(t, traced.StreamIncomplete)
	require.Len(t, traced.ToolCalls, len(calls))
	vendor := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(wire)
	}
	harness := newFailoverHarness(t, vendor, serveStatus(503), nil)
	resp, body := harness.post("/ai/primary/v1/chat/completions", failoverStreamBody)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_, chunks := streamedText(t, body)
	var translated []ChatCompletionToolCallDelta
	for _, chunk := range chunks {
		for _, choice := range chunk.Choices {
			translated = append(translated, choice.Delta.ToolCalls...)
		}
	}
	require.Len(t, translated, len(calls), string(body))
	for i, want := range []struct{ id, name, args string }{{"a", "now", "{}"}, {"b", "weather", "{}"}, {"", "lookup", "[]"}} {
		require.Equal(t, want.id, calls[i].id)
		require.Equal(t, want.name, calls[i].name)
		require.Equal(t, want.args, calls[i].args.String())
		require.Equal(t, want.id, traced.ToolCalls[i].ID)
		require.Equal(t, want.name, traced.ToolCalls[i].Name)
		require.Equal(t, want.args, capture.calls[i].args.String())
		if want.id != "" {
			require.Equal(t, want.id, translated[i].ID)
		}
		require.NotNil(t, translated[i].Function)
		require.Equal(t, want.name, translated[i].Function.Name)
		require.JSONEq(t, want.args, translated[i].Function.Arguments)
	}
}

func TestStreamedToolCalls_HoldConflictingIdentity(t *testing.T) {
	t.Parallel()
	h := newToolCallHold("openai")
	for i, delta := range []string{
		`{"index":0,"id":"a","function":{"name":"now","arguments":"{"}}`,
		`{"index":0,"id":"b","function":{"arguments":"}"}}`,
	} {
		data := []byte(`{"choices":[{"index":0,"delta":{"tool_calls":[` + delta + `]}}]}`)
		release, ready := h.observe(streamEvent{raw: data, data: data})
		require.Empty(t, release)
		require.Equal(t, i == 1, ready)
	}
	_, _, reason := h.take()
	require.Equal(t, "identity", reason)
}

func TestStreamedToolCalls_HoldChoiceFinish(t *testing.T) {
	h := newToolCallHold("openai")
	for i, data := range []string{
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"one","arguments":"{"}}]}}]}`,
		`{"choices":[{"index":"1","delta":{"tool_calls":[{"index":0,"id":"b","function":{"name":"two","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}`,
		`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`,
	} {
		release, ready := h.observe(streamEvent{data: []byte(data), raw: []byte(data)})
		require.Empty(t, release)
		require.Equal(t, i == 2, ready)
	}
	_, calls, reason := h.take()
	require.Empty(t, reason)
	require.Len(t, calls, 2)
	for _, c := range calls {
		require.Equal(t, "{}", c.args.String())
	}
}

func TestStreamedToolCalls_HoldCallLimit(t *testing.T) {
	h := newToolCallHold("openai")
	for i := 0; i <= streamtools.MaxCalls; i++ {
		data := []byte(fmt.Sprintf(`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":%d,"function":{"name":"one","arguments":"{}"}}]}}]}`, i))
		_, ready := h.observe(streamEvent{data: data, raw: data})
		require.Equal(t, i == streamtools.MaxCalls, ready)
	}
	_, calls, reason := h.take()
	require.Equal(t, "size", reason)
	require.Len(t, calls, streamtools.MaxCalls)
}

func TestStreamedToolCalls_MissingNameBeforeText(t *testing.T) {
	t.Parallel()
	vendor := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	}
	h := newFailoverHarness(t, vendor, serveOpenAIText("unexpected fallback"), nil)
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
	require.Equal(t, http.StatusBadGateway, resp.StatusCode, string(body))
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	require.NoError(t, json.Unmarshal(body, &envelope))
	require.NotEmpty(t, envelope.Error)
	require.Empty(t, h.fallbackVendor.calls())
}

func TestStreamedToolCalls_TraceRejectedArguments(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		overflow bool
	}{{"conflicting identity", "b", false}, {"budget", "a", true}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newStreamCapture("text/event-stream", "openai", 0, captureFP)
			if tc.overflow {
				c.chat.Limit = len("a") + len("read") + len("{")
			}
			c.Feed([]byte(fmt.Sprintf(`data: {"choices":[{"index":"1","delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"read","arguments":"{"}}]}}]}

data: {"choices":[{"index":1.0,"delta":{"tool_calls":[{"index":0,"id":"%s","function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`, tc.id)))
			result := c.Finish()
			require.False(t, result.Extracts.StreamIncomplete)
			require.Equal(t, tc.overflow, result.ArgsOverflow)
			require.Len(t, result.Extracts.ToolCalls, 1)
			require.True(t, result.Extracts.ToolCalls[0].ArgsUnavailable)
			require.Nil(t, result.Extracts.ToolCalls[0].ArgsFP)
		})
	}
}
