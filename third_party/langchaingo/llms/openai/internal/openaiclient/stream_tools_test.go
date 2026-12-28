package openaiclient

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Exercise the actual SSE decoder. In particular, omitted index and index 0
// have different meanings, and the client must survive a trailing usage frame.
func parseToolStream(t *testing.T, deltas []string) (*ChatCompletionResponse, error) {
	t.Helper()
	var s strings.Builder
	for _, delta := range deltas {
		fmt.Fprintf(&s, `data: {"choices":[{"index":0,"delta":{"tool_calls":%s},"finish_reason":null}]}`+"\n\n", delta)
	}
	s.WriteString(`data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"total_tokens":42}}

data: [DONE]

`)
	r := &http.Response{Body: io.NopCloser(strings.NewReader(s.String()))}
	return parseStreamingChatResponse(t.Context(), r, &ChatRequest{})
}

func TestStreamedToolFragments(t *testing.T) {
	t.Parallel()
	call := func(id, name, args string) ToolCall {
		return ToolCall{ID: id, Type: ToolTypeFunction, Function: ToolFunction{Name: name, Arguments: args}}
	}
	for _, tc := range []struct {
		name   string
		deltas []string
		want   []ToolCall
	}{
		{
			name: "Fireworks empty fragment before a closing brace",
			deltas: []string{
				`[{"index":0,"id":"a","type":"function","function":{"name":"inspect","arguments":""}}]`,
				`[{"index":0,"function":{"arguments":"{\"request\":{\"action\": \""}}]`,
				`[{"index":0,"function":{"arguments":"inspect\", \"query\":"}}]`,
				`[{"index":0,"function":{"arguments":" \"get"}}]`,
				`[{"index":0,"function":{"arguments":"Limit\"}"}}]`,
				`[{"index":0,"function":{"arguments":""}}]`,
				`[{"index":0,"function":{"arguments":"}"}}]`,
			},
			want: []ToolCall{call("a", "inspect", `{"request":{"action": "inspect", "query": "getLimit"}}`)},
		},
		{
			name: "parallel calls with interleaved fragments and repeated metadata",
			deltas: []string{
				`[{"index":0,"id":"a","type":"function","function":{"name":"weather","arguments":"{\"city\":\""}},{"index":1,"id":"b","type":"function","function":{"name":"weather","arguments":"{\"city\":\""}}]`,
				`[{"index":1,"function":{"arguments":"Zürich"}},{"index":0,"function":{"arguments":"東京"}}]`,
				`[{"index":0,"id":"a","type":"function","function":{"name":"weather","arguments":"\"}"}}]`,
				`[{"index":1,"function":{"arguments":"\"}"}}]`,
			},
			want: []ToolCall{call("a", "weather", `{"city":"東京"}`), call("b", "weather", `{"city":"Zürich"}`)},
		},
		{
			name: "late identity and sparse index",
			deltas: []string{
				`[{"index":1000000,"function":{"arguments":"{\"count\":"}}]`,
				`[{"index":1000000,"id":"a","type":"function","function":{"name":"lookup","arguments":"2}"}}]`,
			},
			want: []ToolCall{call("a", "lookup", `{"count":2}`)},
		},
		{
			name: "no arguments and empty trailing chunks",
			deltas: []string{
				`[{"index":0,"id":"a","type":"function","function":{"name":"now","arguments":""}}]`,
				`[{"index":0,"function":{}},{"index":0,"function":{"arguments":""}}]`,
			},
			want: []ToolCall{call("a", "now", "")},
		},
		{
			name: "provider without indices",
			deltas: []string{
				`[{"id":"a","type":"function","function":{"name":"ping","arguments":"{}"}}]`,
				`[{"id":"b","type":"function","function":{"name":"search","arguments":"{\"q\":"}}]`,
				`[{"function":{"arguments":""}}]`,
				`[{"function":{"arguments":"\"hello\"}"}}]`,
			},
			want: []ToolCall{call("a", "ping", "{}"), call("b", "search", `{"q":"hello"}`)},
		},
		{
			name: "legacy reused index with distinct ids",
			deltas: []string{
				`[{"index":0,"id":"a","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Rome\"}"}}]`,
				`[{"index":0,"id":"b","type":"function","function":{"name":"weather","arguments":"{\"city\":\"Lima\"}"}}]`,
			},
			want: []ToolCall{call("a", "weather", `{"city":"Rome"}`), call("b", "weather", `{"city":"Lima"}`)},
		},
		{
			name: "legacy reused index in a batch then continuation",
			deltas: []string{
				`[{"index":0,"id":"a","type":"function","function":{"name":"ping","arguments":"{}"}},{"index":0,"id":"b","type":"function","function":{"name":"search","arguments":"{\"q\":"}}]`,
				`[{"index":0,"function":{"arguments":"\"hello\"}"}}]`,
			},
			want: []ToolCall{call("a", "ping", "{}"), call("b", "search", `{"q":"hello"}`)},
		},
		{
			name: "legacy complete calls with no ids and reused index",
			deltas: []string{
				`[{"index":0,"type":"function","function":{"name":"ping","arguments":"{}"}}]`,
				`[{"index":0,"type":"function","function":{"name":"ping","arguments":"{}"}}]`,
			},
			want: []ToolCall{call("", "ping", "{}"), call("", "ping", "{}")},
		},
		{
			name: "legacy reused index without ids then streamed arguments",
			deltas: []string{
				`[{"index":0,"type":"function","function":{"name":"ping","arguments":"{}"}}]`,
				`[{"index":0,"type":"function","function":{"name":"search","arguments":""}}]`,
				`[{"index":0,"function":{"arguments":"{\"q\":1}"}}]`,
			},
			want: []ToolCall{call("", "ping", "{}"), call("", "search", `{"q":1}`)},
		},
		{
			name: "legacy unindexed continuation repeats only the name",
			deltas: []string{
				`[{"type":"function","function":{"name":"lookup","arguments":"{\"q\":"}}]`,
				`[{"function":{"name":"lookup","arguments":"1}"}}]`,
			},
			want: []ToolCall{call("", "lookup", `{"q":1}`)},
		},
		{
			name: "legacy unindexed repeated name with two complete calls",
			deltas: []string{
				`[{"type":"function","function":{"name":"lookup","arguments":"{\"q\":1}"}}]`,
				`[{"type":"function","function":{"name":"lookup","arguments":"{\"q\":2}"}}]`,
			},
			want: []ToolCall{call("", "lookup", `{"q":1}`), call("", "lookup", `{"q":2}`)},
		},
		{
			name: "unindexed arguments before identity",
			deltas: []string{
				`[{"function":{"arguments":"{\"q\":"}}]`,
				`[{"id":"a","type":"function","function":{"name":"search","arguments":"\"hello\"}"}}]`,
			},
			want: []ToolCall{call("a", "search", `{"q":"hello"}`)},
		},
		{
			name: "unindexed continuation repeats the id",
			deltas: []string{
				`[{"id":"a","type":"function","function":{"name":"search","arguments":"{\"q\":"}}]`,
				`[{"id":"a","function":{"arguments":"\"hello\"}"}}]`,
			},
			want: []ToolCall{call("a", "search", `{"q":"hello"}`)},
		},
		{
			name: "unindexed late id repeats the name",
			deltas: []string{
				`[{"type":"function","function":{"name":"search","arguments":"{\"q\":"}}]`,
				`[{"id":"a","function":{"name":"search","arguments":"\"hi\"}"}}]`,
			},
			want: []ToolCall{call("a", "search", `{"q":"hi"}`)},
		},
		{
			name: "reused index with new id before the name",
			deltas: []string{
				`[{"index":0,"id":"a","type":"function","function":{"name":"now","arguments":"{}"}}]`,
				`[{"index":0,"id":"b","type":"function","function":{"arguments":"{\"city\":"}}]`,
				`[{"index":0,"function":{"name":"weather","arguments":"\"London\"}"}}]`,
			},
			want: []ToolCall{call("a", "now", "{}"), call("b", "weather", `{"city":"London"}`)},
		},
		{
			name: "type before id and name",
			deltas: []string{
				`[{"index":2,"type":"function"}]`,
				`[{"index":2,"id":"a","function":{"name":"now","arguments":""}}]`,
				`[{"index":2,"function":{"arguments":"{}"}}]`,
			},
			want: []ToolCall{call("a", "now", "{}")},
		},
		{
			name: "reused index for no argument tools without ids",
			deltas: []string{
				`[{"index":0,"type":"function","function":{"name":"now","arguments":""}}]`,
				`[{"index":0,"type":"function","function":{"name":"ping","arguments":""}}]`,
			},
			want: []ToolCall{call("", "now", ""), call("", "ping", "")},
		},
		{
			name: "reused index where second call omits type",
			deltas: []string{
				`[{"index":0,"type":"function","function":{"name":"now","arguments":"{}"}}]`,
				`[{"index":0,"function":{"name":"search","arguments":""}}]`,
				`[{"index":0,"function":{"arguments":"{\"q\":1}"}}]`,
			},
			want: []ToolCall{call("", "now", "{}"), call("", "search", `{"q":1}`)},
		},
		{
			name: "repeated metadata on trailing whitespace",
			deltas: []string{
				`[{"index":0,"type":"function","function":{"name":"now","arguments":"{}"}}]`,
				`[{"index":0,"type":"function","function":{"name":"now","arguments":" "}}]`,
			},
			want: []ToolCall{call("", "now", "{} ")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := parseToolStream(t, tc.deltas)
			require.NoError(t, err)
			require.Len(t, resp.Choices, 1)
			require.Equal(t, tc.want, resp.Choices[0].Message.ToolCalls)
			require.Equal(t, FinishReasonToolCalls, resp.Choices[0].FinishReason)
			require.EqualValues(t, 42, resp.Usage.TotalTokens)
		})
	}
}

func TestStreamedToolIdentityErrors(t *testing.T) {
	t.Parallel()
	const first = `[{"index":0,"id":"a","type":"function","function":{"name":"search","arguments":"{"}}]`
	for _, tc := range []struct {
		name   string
		deltas []string
		want   string
	}{
		{"orphan on a different index", []string{first, `[{"index":1,"function":{"arguments":"}"}}]`}, "missing its function name"},
		{"conflicting ids", []string{first, `[{"index":0,"id":"b","function":{"arguments":"}"}}]`}, "changed id"},
		{"conflicting names", []string{first, `[{"index":0,"function":{"name":"lookup","arguments":"}"}}]`}, "changed function name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := parseToolStream(t, tc.deltas)
			require.ErrorContains(t, err, tc.want)
			require.Nil(t, resp)
		})
	}
}

func TestStreamedToolIndexIsLocalToChoice(t *testing.T) {
	t.Parallel()
	const body = `data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"lookup","arguments":"{"}}]}}]}

data: {"choices":[{"index":1,"delta":{"tool_calls":[{"index":0,"id":"b","type":"function","function":{"name":"other","arguments":"{}"}}]}}]}

data: {"choices":[{"index":1,"delta":{},"finish_reason":"tool_calls"},{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}

data: [DONE]

`
	resp, err := parseStreamingChatResponse(t.Context(), &http.Response{Body: io.NopCloser(strings.NewReader(body))}, &ChatRequest{N: 2})
	require.NoError(t, err)
	calls := resp.Choices[0].Message.ToolCalls
	require.Len(t, calls, 1)
	require.Equal(t, "a", calls[0].ID)
	require.Equal(t, "{}", calls[0].Function.Arguments)
}

// The reasoning callback historically receives ToolCall JSON without the
// upstream delta index. A single-choice provider may number from one.
func TestLegacyStreamCallbacks(t *testing.T) {
	for _, idx := range []int{0, 1} {
		t.Run(fmt.Sprint(idx), func(t *testing.T) {
			body := fmt.Sprintf(`data: {"choices":[{"index":%[1]d,"delta":{"content":"checking"}}]}

data: {"choices":[{"index":%[1]d,"delta":{"tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"now","arguments":"{}"}}]},"finish_reason":"tool_calls"}]}

`, idx)
			var text, tools strings.Builder
			req := &ChatRequest{
				StreamingFunc: func(_ context.Context, chunk []byte) error { text.Write(chunk); return nil },
				StreamingReasoningFunc: func(_ context.Context, _, chunk []byte) error {
					if len(chunk) > 0 && chunk[0] == '[' {
						tools.Write(chunk)
					}
					return nil
				},
			}
			_, err := parseStreamingChatResponse(t.Context(), &http.Response{Body: io.NopCloser(strings.NewReader(body))}, req)
			require.NoError(t, err)
			require.Equal(t, "checking", text.String())
			require.JSONEq(t, `[{"id":"a","type":"function","function":{"name":"now","arguments":"{}"}}]`, tools.String())
		})
	}
}

func TestOnlyAvailableStreamChoice(t *testing.T) {
	for _, done := range []bool{false, true} {
		t.Run(fmt.Sprint(done), func(t *testing.T) {
			body := `data: {"choices":[{"index":1,"delta":{"content":"hello"},"finish_reason":"stop"}]}

`
			if done {
				body += "data: [DONE]\n\n"
			}
			r, err := parseStreamingChatResponse(t.Context(), &http.Response{Body: io.NopCloser(strings.NewReader(body))}, &ChatRequest{N: 2})
			require.NoError(t, err)
			require.Equal(t, "hello", r.Choices[0].Message.Content)
			require.Equal(t, FinishReasonStop, r.Choices[0].FinishReason)
		})
	}
}

// Repeat the metadata on every byte, even between a backslash and its
// escaped quote. Braces in a string must never open another call.
func TestStreamedToolArgumentBoundaries(t *testing.T) {
	const args = `{"files":[{"text":"start\"} { \\ end"},{"text":"{}"}]}`
	stream := toolCallStream{byIndex: make(map[int]*pendingToolCall)}
	index := 0
	delta := toolCallDelta{Index: &index, ToolCall: ToolCall{Type: ToolTypeFunction, Function: ToolFunction{Name: "write"}}}
	for i := 0; i < len(args); i++ {
		delta.Function.Arguments = args[i : i+1]
		require.NoError(t, stream.add([]toolCallDelta{delta}))
	}
	delta.Function.Arguments = `{"files":[]}`
	require.NoError(t, stream.add([]toolCallDelta{delta}))
	calls, err := stream.finish()
	require.NoError(t, err)
	require.Len(t, calls, 2)
	require.Equal(t, args, calls[0].Function.Arguments)
	require.Equal(t, delta.Function.Arguments, calls[1].Function.Arguments)
}

func BenchmarkStreamedToolArguments(b *testing.B) {
	for _, n := range []int{1000, 2000, 4000} {
		b.Run(fmt.Sprintf("%d_fragments", n), func(b *testing.B) {
			idx := 0
			delta := []toolCallDelta{{Index: &idx, ToolCall: ToolCall{Type: ToolTypeFunction, Function: ToolFunction{Name: "write"}}}}
			b.ReportAllocs()
			for b.Loop() {
				stream := toolCallStream{byIndex: make(map[int]*pendingToolCall)}
				send := func(part string) {
					delta[0].Function.Arguments = part
					if err := stream.add(delta); err != nil {
						b.Fatal(err)
					}
				}
				send(`{"code":"`)
				for range n {
					send("0123456789")
				}
				send(`"}`)
				calls, err := stream.finish()
				if err != nil || len(calls) != 1 || len(calls[0].Function.Arguments) != 10*n+11 {
					b.Fatal("incomplete tool call", err)
				}
			}
		})
	}
}
