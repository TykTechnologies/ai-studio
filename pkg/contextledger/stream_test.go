package contextledger

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func streamEvents(lines string) (events [][]byte) {
	for _, line := range strings.Split(strings.TrimSpace(lines), "\n") {
		events = append(events, []byte(strings.TrimSpace(line)))
	}
	return events
}

// A streamed response has the blocks of the same response not streamed.
func TestReadStream(t *testing.T) {
	cases := []struct{ name, format, stream, body string }{
		{"anthropic", FormatAnthropic, `
			{"type":"message_start","message":{"id":"msg_1","role":"assistant","content":[],"usage":{"input_tokens":5}}}
			{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}
			{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"hm"}}
			{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2ln"}}
			{"type":"content_block_stop","index":0}
			{"type":"ping"}
			{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"","citations":[]}}
			{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Read"}}
			{"type":"content_block_delta","index":1,"delta":{"type":"citations_delta","citation":{"type":"page_location"}}}
			{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"ing é"}}
			{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"Read","input":{}}}
			{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":""}}
			{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"path\": "}}
			{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"\"a.go\"}"}}
			{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_2","name":"List","input":{}}}
			{"type":"content_block_start","index":4,"content_block":{"type":"compaction","content":""}}
			{"type":"content_block_delta","index":4,"delta":{"type":"compaction_delta","content":"so far"}}
			{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}
			{"type":"message_stop"}`,
			`{"content":[{"type":"thinking","thinking":"hm","signature":"c2ln"},{"type":"text","text":"Reading é"},
			{"type":"tool_use","id":"toolu_1","name":"Read","input":{"path":"a.go"}},{"type":"tool_use","id":"toolu_2","name":"List","input":{}},
			{"type":"compaction","content":"so far"}]}`},
		{"chat", FormatOpenAI, `
			{"choices":[{"index":0,"delta":{"role":"assistant","content":null,"reasoning_content":"h"}}]}
			{"choices":[{"index":0,"delta":{"reasoning_content":"m"}}]}
			{"choices":[{"index":0,"delta":{"content":"Hel"}}]}
			{"choices":[{"index":0,"delta":{"content":"lo"}}]}
			{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"read","arguments":""}}]}}]}
			{"choices":[{"index":0,"delta":{"tool_calls":[{"index":1,"id":"c2","type":"custom","custom":{"name":"patch","input":"a"}}]}}]}
			{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"p\":"}},{"index":1,"custom":{"input":"b"}}]}}]}
			{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}}]}}]}
			{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}
			{"choices":[],"usage":{"prompt_tokens":5}}
			[DONE]`,
			`{"choices":[{"message":{"content":"Hello","reasoning_content":"hm","tool_calls":[
			{"id":"c1","type":"function","function":{"name":"read","arguments":"{\"p\":1}"}},{"id":"c2","type":"custom","custom":{"name":"patch","input":"ab"}}]}}]}`},
		{"chat, tool calls without an index", FormatOpenAI, `
			{"choices":[{"delta":{"tool_calls":[{"id":"c1","function":{"name":"a","arguments":"{"}}]}}]}
			{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"}"}}]}}]}
			{"choices":[{"delta":{"tool_calls":[{"id":"c2","function":{"name":"b","arguments":"{}"}}]},"finish_reason":"stop"}]}`,
			`{"choices":[{"message":{"tool_calls":[{"id":"c1","type":"function","function":{"name":"a","arguments":"{}"}},
			{"id":"c2","type":"function","function":{"name":"b","arguments":"{}"}}]}}]}`},
		{"responses", FormatOpenAIResponses, `
			{"type":"response.created","response":{"output":[]}}
			{"type":"response.output_text.delta","delta":"Hi"}
			{"type":"response.output_item.done","output_index":1,"item":{"type":"function_call","id":"fc_1","call_id":"c1","name":"sh","arguments":"{}"}}
			{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"Hi"}]}}
			{"type":"response.completed","response":{"output":[]}}`,
			`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi"}]},
			{"type":"function_call","call_id":"c1","name":"sh","arguments":"{}"}]}`},
		{"responses, only the last event", FormatOpenAIResponses, `
			{"type":"response.incomplete","response":{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi"}]}]}}`,
			`{"output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Hi"}]}]}`},
		{"google", FormatGoogleAI, `
			{"candidates":[{"content":{"role":"model","parts":[{"text":"h","thought":true}]}}]}
			{"candidates":[{"content":{"role":"model","parts":[{"text":"m","thought":true},{"text":"He"}]}}]}
			{"candidates":[{"content":{"role":"model","parts":[{"text":"llo","thoughtSignature":"c2ln"}]}}]}
			{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"x","name":"ls","args":{"p":1}}}]}}]}
			{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5}}`,
			`{"candidates":[{"content":{"parts":[{"text":"hm","thought":true},{"text":"Hello"},{"functionCall":{"id":"x","name":"ls","args":{"p":1}}}]}}]}`},
		{"google, finish reason as a number", FormatGoogleAI, `
			{"candidates":[{"content":{"parts":[{"text":"Hello"}]},"finishReason":1}]}`,
			`{"candidates":[{"content":{"parts":[{"text":"Hello"}]}}]}`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want, err := ReadResponse(c.format, []byte(c.body))
			require.NoError(t, err)
			require.NotEmpty(t, want)
			got, err := ReadStream(c.format, slices.Values(streamEvents(c.stream)))
			require.NoError(t, err)
			assert.Equal(t, want, got)
		})
	}
}

func TestReadStream_NotCovered(t *testing.T) {
	cases := []struct{ name, format, stream string }{
		{"ended early", FormatAnthropic, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"a"}}`},
		{"no events", FormatOpenAI, ``},
		{"chat ended early", FormatOpenAI, `{"choices":[{"delta":{"content":"a"}}]}`},
		{"google ended early", FormatGoogleAI, `{"candidates":[{"content":{"parts":[{"text":"a"}]}}]}`},
		{"chat ended early, with empty reasons", FormatOpenAI, `{"choices":[{"delta":{"content":"a"},"finish_reason":""}]}
			{"choices":[{"delta":{"content":"b"},"finish_reason":""}]}`},
		{"google ended early, with empty reasons", FormatGoogleAI, `{"candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":""}]}
			{"candidates":[{"content":{"parts":[{"text":"b"}]},"finishReason":""}]}`},
		{"google ended early, with unspecified reasons", FormatGoogleAI, `{"candidates":[{"content":{"parts":[{"text":"a"}]},"finishReason":0}]}
			{"candidates":[{"content":{"parts":[{"text":"b"}]},"finishReason":"FINISH_REASON_UNSPECIFIED"}]}`},
		{"an error event", FormatAnthropic, `{"type":"error","error":{"type":"overloaded_error"}}
			{"type":"message_stop"}`},
		{"a failed response", FormatOpenAIResponses, `{"type":"response.failed","response":{"output":[]}}`},
		{"a delta of an unknown type", FormatAnthropic, `{"type":"content_block_delta","index":0,"delta":{"type":"new_delta"}}
			{"type":"message_stop"}`},
		{"a tool call of an unknown type", FormatOpenAI, `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a"}]},"finish_reason":"stop"}]}`},
		{"tool input that is cut off", FormatAnthropic, `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","name":"a","input":{}}}
			{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{"}}
			{"type":"message_stop"}`},
		{"not JSON", FormatOpenAI, `<html>
			[DONE]`},
		{"another API", "bedrock", `[DONE]`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := ReadStream(c.format, slices.Values(streamEvents(c.stream)))
			assert.ErrorIs(t, err, ErrNotCovered)
		})
	}
}
