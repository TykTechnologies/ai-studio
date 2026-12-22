package extract

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tools a request offers the model are extracted per format, in body
// order, alongside its tool results (jyx.51).
func TestParseRequest_OfferedTools(t *testing.T) {
	for _, tc := range []struct {
		format, body string
		want         []string
	}{
		{FormatOpenAI, `{"messages":[{"role":"user","content":"hi"}],"tools":[` +
			`{"type":"function","function":{"name":"search","parameters":{"type":"object"}}},` +
			`{"type":"function","function":{"name":"mcp__crm__find_contact","parameters":{"type":"object"}}}]}`,
			[]string{"search", "mcp__crm__find_contact"}},
		{FormatAnthropic, `{"messages":[{"role":"user","content":"hi"}],"tools":[{"name":"fetch","input_schema":{"type":"object"}}]}`,
			[]string{"fetch"}},
		{FormatGoogleAI, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"lookup"},{"name":"book"}]}]}`,
			[]string{"lookup", "book"}},
		{FormatBedrock, `{"messages":[{"role":"user","content":[{"text":"hi"}]}],"toolConfig":{"tools":[{"toolSpec":{"name":"weather","inputSchema":{"json":{}}}}]}}`,
			[]string{"weather"}},
		{FormatOpenAIResponses, `{"input":"hi","tools":[{"type":"function","name":"search"},{"type":"web_search"},{"type":"mcp","server_label":"crm"}]}`,
			[]string{"search", "web_search", "mcp:crm"}},
		// Codex offers its tools in an input item, inside a namespace.
		{FormatOpenAIResponses, `{"input":[{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"functions","tools":[` +
			`{"type":"custom","name":"exec"},{"type":"function","name":"wait"}]},{"type":"web_search"}]},{"role":"user","content":"hi"}],` +
			`"tools":[{"type":"function","name":"search"}]}`,
			[]string{"search", "exec", "wait", "web_search"}},
		// Tools of a shape we do not know are left out, not an error.
		{FormatOpenAIResponses, `{"input":[{"type":"additional_tools","tools":{"exec":{}}},{"type":"other","tools":"x"},{"role":"user","content":"hi"}]}`, nil},
		// One such tool costs only its own names, in either place.
		{FormatOpenAIResponses, `{"input":"hi","tools":[{"type":"function","name":"a","tools":"x"},{"type":"function","name":5},"x",` +
			`{"type":"namespace","name":"ns","tools":{"b":{}}},{"type":"namespace","name":"ns","tools":[{"name":["c"]},{"name":"d"}]},{"type":"function","name":"e"}]}`,
			[]string{"a", "d", "e"}},
		{FormatOpenAIResponses, `{"input":[{"type":"additional_tools","tools":[{"type":"function","name":"a","tools":7},{"name":{}},` +
			`{"type":"namespace","name":"ns","tools":[1,{"name":"b"}]},{"type":"custom","name":"c"}]}],"tools":{"x":1}}`,
			[]string{"a", "b", "c"}},
		// A namespace is no tool, also when it is empty.
		{FormatOpenAIResponses, `{"input":"hi","tools":[{"type":"namespace","name":"ns"},{"type":"namespace","name":"ns","tools":[]}]}`, nil},
		{FormatOpenAI, `{"messages":[{"role":"user","content":"hi"}]}`, nil},
	} {
		t.Run(tc.format, func(t *testing.T) {
			r, err := ParseRequestExtracts(tc.format, []byte(tc.body), testFP)
			require.NoError(t, err)
			assert.Equal(t, tc.want, r.OfferedTools)
		})
	}
}

// The offered set is bounded and deduplicated.
func TestBoundNames(t *testing.T) {
	names := []string{"a", "a", "", "b"}
	for i := 0; i < 2*MaxOfferedTools; i++ {
		names = append(names, "t"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	got := boundNames(names)
	assert.Equal(t, "a", got[0])
	assert.Equal(t, "b", got[1])
	assert.Len(t, got, MaxOfferedTools)
}

// A tool of a shape we do not know leaves the request's other extracts, and
// an additional_tools item is not the last message. Codex 0.179 puts it first.
func TestParseRequest_OddToolKeepsTheRest(t *testing.T) {
	r, err := ParseRequestExtracts(FormatOpenAIResponses, []byte(`{"previous_response_id":"resp_1","tools":[{"type":"function","name":"a","tools":"x"}],`+
		`"input":[{"type":"function_call","call_id":"c1","name":"a"},{"type":"function_call_output","call_id":"c1","output":"ok"}]}`), testFP)
	require.NoError(t, err)
	assert.Equal(t, "resp_1", r.PreviousResponseID)
	assert.Equal(t, []string{"a"}, r.OfferedTools)
	require.Len(t, r.ToolResults, 1)
	assert.Equal(t, "a", r.ToolResults[0].Name)

	const item = `{"type":"additional_tools","role":"developer","tools":[]}`
	for input, want := range map[string]string{
		item + `,{"role":"user","content":"hi"}`:                              "user",
		`{"role":"user","content":"hi"},` + item + `,` + item:                 "user",
		`{"type":"function_call_output","call_id":"c","output":"ok"},` + item: "tool",
		item: "",
	} {
		r, err = ParseRequestExtracts(FormatOpenAIResponses, []byte(`{"input":[`+input+`]}`), testFP)
		require.NoError(t, err)
		assert.Equal(t, want, r.LastRole, input)
	}
}
