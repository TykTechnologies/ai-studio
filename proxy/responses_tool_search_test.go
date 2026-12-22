package proxy

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
)

const toolSearchBody = `{"model":"m","tools":[{"type":"tool_search","execution":"client"}],"input":[
  {"role":"user","content":"look it up"},
  {"type":"tool_search_call","id":"tsc_1","call_id":"c1","status":"completed","execution":"client","arguments":{"query":"find <SECRET>","limit":5.0,"in":["a"]}},
  {"type":"tool_search_output","id":"tso_1","call_id":"c1","status":"completed","execution":"client","tools":[{"type":"namespace","name":"mcp__x","description":"d","tools":[{"type":"function","name":"lookup","description":"Looks up."}]}]}
]}`

const toolSearchArguments = `{"in":["a"],"limit":5.0,"query":"find <SECRET>"}`

func toolSearchCall(arguments string) string {
	return `{"model":"m","input":[{"type":"tool_search_call","call_id":"c1","arguments":` + arguments + `}]}`
}

// A tool search's arguments are screened as the model's call; the tools it
// found are no messages, like the tools of the request.
func TestResponsesExtractor_ToolSearch(t *testing.T) {
	assert.Equal(t, [][2]string{{"human", "look it up"}, {"ai", toolSearchArguments}}, responsesView(t, toolSearchBody))

	_, slots, err := responsesSlots([]byte(toolSearchBody))
	require.NoError(t, err)
	assert.Equal(t, "tool_search", slots[1].tool.Name)
	assert.Equal(t, "c1", slots[1].tool.CallID)
	assert.True(t, slots[1].tool.Call)

	assert.NoError(t, segments.CheckToolPairing(segments.FormatOpenAIResponses, []byte(toolSearchBody)))
}

// All of the arguments are screened, keys and nested ones included, and the
// segmenter reads the same text as the filters.
func TestToolSearchArgumentsAreScreenedWhole(t *testing.T) {
	for arguments, want := range map[string]string{
		`{"MARK here":""}`:                    `{"MARK here":""}`,
		`{"a":[{"b":{"MARK":1}}]}`:            `{"a":[{"b":{"MARK":1}}]}`,
		`{"\u004dARK":"\u004dARK"}`:           `{"MARK":"MARK"}`,
		`{"type":"MARK","id":"x","y_id":"z"}`: `{"id":"x","type":"MARK","y_id":"z"}`,
		`["MARK"]`:                            `["MARK"]`,
		`"find MARK"`:                         `find MARK`,
	} {
		body := toolSearchCall(arguments)
		assert.Equal(t, [][2]string{{"ai", want}}, responsesView(t, body), arguments)
		for _, opts := range []segments.Options{{}, {ToolCalls: true}} {
			units, err := segments.ReadWith(segments.FormatOpenAIResponses, []byte(body), opts)
			require.NoError(t, err)
			require.Len(t, units, 1, arguments)
			assert.Equal(t, want, units[0].Text)
			assert.Equal(t, "tool_search", units[0].ToolName)
			assert.Equal(t, "c1", units[0].ToolCallID)
		}
	}
	for _, none := range []string{`null`, `""`} {
		units, err := segments.Read(segments.FormatOpenAIResponses, []byte(toolSearchCall(none)))
		require.NoError(t, err)
		assert.Empty(t, units)
	}
}

func TestResponsesReconstructor_ToolSearch(t *testing.T) {
	rewrite := func(body string, contents ...string) ([]byte, error) {
		var messages []map[string]interface{}
		for _, c := range contents {
			messages = append(messages, map[string]interface{}{"content": c})
		}
		return (&OpenAIResponsesMessageReconstructor{}).Reconstruct(messages, []byte(body))
	}
	out, err := rewrite(toolSearchBody, "look it up", strings.ReplaceAll(toolSearchArguments, "<SECRET>", "[REDACTED]"))
	require.NoError(t, err)
	var before, after struct {
		Input []json.RawMessage `json:"input"`
	}
	require.NoError(t, json.Unmarshal([]byte(toolSearchBody), &before))
	require.NoError(t, json.Unmarshal(out, &after))
	assert.JSONEq(t, `{"type":"tool_search_call","id":"tsc_1","call_id":"c1","status":"completed","execution":"client","arguments":{"query":"find [REDACTED]","limit":5.0,"in":["a"]}}`, string(after.Input[1]))
	assert.JSONEq(t, string(before.Input[2]), string(after.Input[2]))

	out, err = rewrite(toolSearchCall(`{"SECRET":1}`), `{"[REDACTED]":1}`)
	require.NoError(t, err, "a key can be redacted")
	assert.JSONEq(t, toolSearchCall(`{"[REDACTED]":1}`), string(out))

	out, err = rewrite(toolSearchCall(`"find SECRET"`), "find [REDACTED]")
	require.NoError(t, err)
	assert.JSONEq(t, toolSearchCall(`"find [REDACTED]"`), string(out))

	// What can't be written back fails the request.
	for _, bad := range []string{`{"[REDACTED]":1,"[REDACTED]":2}`, `{"a":[REDACTED]}`, `[REDACTED]`, `{"a":1} x`, ``} {
		_, err = rewrite(toolSearchCall(`{"SECRET1":1,"SECRET2":2}`), bad)
		assert.Error(t, err, bad)
	}
}

// Nested arguments are read once, not once per level.
func TestToolSearchArgumentsReadOnce(t *testing.T) {
	const depth = 4000
	body := []byte(toolSearchCall(strings.Repeat(`{"b":"x","a":`, depth) + `1` + strings.Repeat(`}`, depth)))
	allocated := func(f func()) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		f()
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	assert.Less(t, allocated(func() {
		_, _, err := responsesSlots(body)
		require.NoError(t, err)
	}), uint64(200*len(body)))
	assert.Less(t, allocated(func() {
		_, err := segments.Read(segments.FormatOpenAIResponses, body)
		require.NoError(t, err)
	}), uint64(200*len(body)))
}
