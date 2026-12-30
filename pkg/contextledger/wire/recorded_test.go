package wire

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
)

// The hub takes what the recorder makes of real requests, and reads the same
// rows from it. Each case is a thread of two calls with a tool call and its
// result.
func TestRecordedCalls(t *testing.T) {
	const (
		anthropicStart = `{"system":[{"type":"text","text":"x-anthropic-billing-header: a"},{"type":"text","text":"sys","cache_control":{"type":"ephemeral","ttl":"1h"}}],
			"tools":[{"name":"Read","input_schema":{}},{"name":"mcp__db__query"}],"messages":[{"role":"user","content":"read it"}`
		anthropicMore = `,{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"c2ln"},{"type":"tool_use","id":"toolu_1","name":"Read","input":{"path":"a"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"data","is_error":true,"cache_control":{"type":"ephemeral"}},
				{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}`
		responsesStart = `{"instructions":"sys","prompt_cache_key":"thread-1","reasoning":{"effort":"low"},"tools":[{"type":"function","name":"shell","parameters":{}}],
			"input":[{"type":"message","role":"developer","content":[{"type":"input_text","text":"rules"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"list"}]}`
		responsesMore = `,{"type":"reasoning","summary":[],"encrypted_content":"c2VhbGVk"},{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{\"cmd\":\"ls\"}"},
			{"type":"function_call_output","call_id":"call_1","output":"a b"}`
		chatStart = `{"tools":[{"type":"function","function":{"name":"shell","parameters":{}}}],"messages":[{"role":"system","content":"sys"},{"role":"user","content":"list"}`
		chatMore  = `,{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"shell","arguments":"{}"}}]},{"role":"tool","tool_call_id":"call_1","content":"a b"}`

		googleStart = `{"systemInstruction":{"parts":[{"text":"sys"}]},"tools":[{"functionDeclarations":[{"name":"shell"}]}],"contents":[{"role":"user","parts":[{"text":"list"}]}`
		googleMore  = `,{"role":"model","parts":[{"functionCall":{"id":"f1","name":"shell","args":{}}}]},{"role":"user","parts":[{"functionResponse":{"id":"f1","name":"shell","response":{"output":"a b"}}}]}`

		anthropicAnswer = `{"content":[{"type":"thinking","thinking":"hm","signature":"c2ln"},{"type":"tool_use","id":"toolu_1","name":"Read","input":{"path":"a"}}]}`
		responsesAnswer = `{"output":[{"type":"reasoning","summary":[],"encrypted_content":"c2VhbGVk"},{"type":"function_call","call_id":"call_1","name":"shell","arguments":"{\"cmd\":\"ls\"}"}]}`
		chatAnswer      = `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"shell","arguments":"{}"}}]}}]}`
		googleAnswer    = `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"f1","name":"shell","args":{}}}]}}]}`
	)
	for name, tc := range map[string]struct {
		format, start, more, answer string
		received                    string // what the caller sent in place of start
	}{
		"anthropic":        {contextledger.FormatAnthropic, anthropicStart, anthropicMore, anthropicAnswer, ""},
		"openai responses": {contextledger.FormatOpenAIResponses, responsesStart, responsesMore, responsesAnswer, ""},
		"openai chat":      {contextledger.FormatOpenAI, chatStart, chatMore, chatAnswer, ""},
		"google":           {contextledger.FormatGoogleAI, googleStart, googleMore, googleAnswer, ""},
		"changed by the gateway": {contextledger.FormatOpenAIResponses, responsesStart, responsesMore, responsesAnswer,
			`{"instructions":"secret","prompt_cache_key":"thread-2","reasoning":{"effort":"high"},"input":[{"type":"message","role":"user","content":"my list"}`},
	} {
		t.Run(name, func(t *testing.T) {
			entries := make(chan *capture.Entry, 2)
			rec := capture.New(func(e *capture.Entry) bool { entries <- e; return true }, capture.Options{})
			t.Cleanup(func() { _ = rec.Close(context.Background()) })
			key, err := contextledger.NewKey(3, make([]byte, contextledger.KeySize))
			require.NoError(t, err)
			rec.SetKey(key, 5)
			rec.SetToolPins(true)

			var calls []*Call
			for i, more := range []string{"", tc.more} {
				c := &capture.Call{
					Row: models.LedgerCall{
						AppID: 1, UserID: 2, SessionID: "s", ThreadID: "agent", TurnID: "turn", RequestID: "req", LLMID: 3, Vendor: "v", Model: "m",
						WireFormat: tc.format, CalledAt: time.Date(2026, 12, 23, 9, i, 0, 1234, time.UTC),
						UncachedTokens: 40, CacheReadTokens: int64(100 * i), CacheWriteTokens: 20, CacheWrite1hTokens: 10, OutputTokens: 9, ReasoningTokens: ptr(int64(4)),
					},
					Request:  []byte(tc.start + more + "]}"),
					Response: func() ([]contextledger.Block, error) { return contextledger.ReadResponse(tc.format, []byte(tc.answer)) },
				}
				if tc.received != "" {
					c.Received = []byte(tc.received + more + "]}")
				}
				rec.Record(c)
				var e *capture.Entry
				select {
				case e = <-entries:
				case <-time.After(10 * time.Second):
					t.Fatal("not recorded")
				}
				want := &Call{Call: &e.Call, Tools: e.Tools}
				assert.Equal(t, i == 0, len(e.Tools) > 0, "the definitions come once")
				for i := range e.Blocks {
					want.Blocks = append(want.Blocks, &e.Blocks[i].LedgerBlock)
				}
				got, err := FromProto(send(t, want), "edge-1")
				require.NoError(t, err)
				want.Call.EdgeID = "edge-1"
				assert.Equal(t, want, got)
				calls = append(calls, got)
			}

			assert.Equal(t, contextledger.DeltaAppend, calls[1].Call.Delta)
			refs := map[contextledger.Kind][]byte{}
			for _, b := range calls[1].Blocks {
				if b.Part == contextledger.PartInput && b.ToolRef != nil {
					refs[b.Kind] = b.ToolRef
				}
			}
			assert.Len(t, refs, 2, "a tool call and its result")
			assert.Equal(t, refs[contextledger.KindToolCall], refs[contextledger.KindToolResult])
			if tc.received != "" {
				c := calls[0].Call
				for _, digest := range [][]byte{c.StaticDigestReceived, c.ChainHashReceived, c.SettingsDigestReceived, c.PromptCacheKeyReceived} {
					assert.NotNil(t, digest)
				}
				assert.NotEqual(t, c.PromptCacheKey, c.PromptCacheKeyReceived)
			}
		})
	}
}
