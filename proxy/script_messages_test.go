package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// viewOf is the script view of body, and the messages as scripts get them.
func viewOf(t *testing.T, p *Proxy, format, path, body string) (*scriptMessages, []string, []map[string]interface{}) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	base, _ := p.messageExtractorRegistry.Extract(format, r, []byte(body))
	v := p.readScriptMessages(r, format, []byte(body), base)
	var texts []string
	var out []map[string]interface{}
	for _, m := range v.messages {
		texts = append(texts, scriptRoleName(m.role)+": "+m.text)
		out = append(out, map[string]interface{}{"role": scriptRoleName(m.role), "content": m.text})
	}
	return v, texts, out
}

// scriptViews lists what scripts see in each shape of body. Replacing SECRET
// in the messages must replace it in the body and change nothing else.
var scriptViews = []struct {
	name, format, path, body string
	want                     []string
	complete                 bool
}{
	// Plain requests.
	{"openai", "openai", "/v1/chat/completions", `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":[{"type":"text","text":"a SECRET"},{"type":"image_url","image_url":{"url":"data:x"}}]},{"role":"assistant","content":"ok"}]}`,
		[]string{"system: s", "user: a SECRET", "assistant: ok"}, true},
	{"anthropic", "anthropic", "/v1/messages", `{"system":[{"type":"text","text":"SECRET s","cache_control":{"type":"ephemeral","ttl":"1h"}}],"messages":[{"role":"user","content":"a SECRET"},{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AA"}}]}]}`,
		[]string{"system: SECRET s", "user: a SECRET", "user: "}, true},
	{"google", "google_ai", "/x", `{"systemInstruction":{"parts":[{"text":"s"}]},"contents":[{"role":"user","parts":[{"text":"SECRET"},{"inlineData":{"mimeType":"image/png","data":"AA"}}]},{"role":"model","parts":[{"text":"ok"}]}]}`,
		[]string{"system: s", "user: SECRET", "assistant: ok"}, true},
	// Documents and search results.
	{"anthropic documents", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"document","title":"T","context":"C","source":{"type":"text","media_type":"text/plain","data":"doc SECRET"}},{"type":"search_result","source":"https://s","title":"R","content":[{"type":"text","text":"res SECRET"}]},{"type":"text","text":"read it"}]},{"role":"user","content":"last"}]}`,
		[]string{"user: read it", "user: T", "user: C", "user: doc SECRET", "user: R", "user: res SECRET", "user: last"}, false}, // the search result's source
	{"anthropic base64 text document", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"document","source":{"type":"base64","media_type":"text/plain","data":"U0VDUkVU"}}]}]}`,
		[]string{"user: "}, false},
	// Bedrock.
	{"converse", "bedrock", "/model/m/converse", `{"system":[{"text":"s SECRET"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"text":"a SECRET"},{"image":{"format":"png","source":{"bytes":"AA"}}},{"document":{"format":"txt","name":"d","source":{"text":"doc SECRET"}}}]},{"role":"assistant","content":[{"text":"ok"}]}]}`,
		[]string{"system: s SECRET", "user: a SECRET", "user: d", "user: doc SECRET", "assistant: ok"}, true},
	{"converse prompt variables", "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"a"}]}],"promptVariables":{"v":{"text":"SECRET"}}}`,
		[]string{"user: a", "user: SECRET"}, true},
	{"invoke anthropic", "bedrock", "/model/m/invoke", `{"anthropic_version":"b","system":"s","messages":[{"role":"user","content":[{"type":"text","text":"SECRET"}]}]}`,
		[]string{"system: s", "user: SECRET"}, true},
	{"invoke chat", "bedrock", "/model/m/invoke", `{"messages":[{"role":"user","content":"SECRET"}],"max_tokens":5}`, []string{"user: SECRET"}, true},
	{"invoke titan", "bedrock", "/model/m/invoke", `{"inputText":"SECRET","textGenerationConfig":{"maxTokenCount":5}}`, []string{"user: SECRET"}, true},
	{"invoke llama", "bedrock", "/model/m/invoke", `{"prompt":"SECRET"}`, []string{"user: SECRET"}, true},
	// Hugging Face.
	{"huggingface", "huggingface", "/x", `{"inputs":"SECRET","parameters":{"max_new_tokens":5}}`, []string{"user: SECRET"}, true},
	{"huggingface chat", "huggingface", "/x", `{"model":"m","messages":[{"role":"system","content":"s"},{"role":"user","content":"SECRET"}]}`, []string{"system: s", "user: SECRET"}, true},
	// Unknown parts.
	{"openai unknown part", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"input_text","text":"a SECRET"},{"type":"new","note":{"body":"b SECRET"}}]}]}`,
		[]string{"user: a SECRET", "user: b SECRET"}, true},
	{"openai file", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"file","file":{"file_data":"AA"}}]}]}`, []string{"user: a"}, false},
	// Google.
	{"google system_instruction", "google_ai", "/x", `{"system_instruction":{"parts":[{"text":"SECRET"}]},"contents":[{"parts":[{"text":"hi"}]}]}`, []string{"system: SECRET", "user: hi"}, true},
	{"google single objects", "vertex", "/x", `{"system_instruction":{"parts":{"text":"SECRET s"}},"contents":{"role":"user","parts":{"text":"SECRET"}}}`, []string{"system: SECRET s", "user: SECRET"}, true},
	{"google openai path", "google_ai", "/v1beta/openai/chat/completions", `{"messages":[{"role":"system","content":"s"},{"role":"user","content":"SECRET"}]}`, []string{"system: s", "user: SECRET"}, true},
	{"google text file", "google_ai", "/x", `{"contents":[{"parts":[{"inlineData":{"mimeType":"text/plain","data":"U0VDUkVU"}}]}]}`, []string{"user: "}, false},
	{"google embedding", "google_ai", "/x", `{"content":{"parts":[{"text":"SECRET"}]}}`, []string{"user: SECRET"}, true},
	{"vertex rawPredict", "vertex", "/x:rawPredict", `{"anthropic_version":"v","system":"SECRET s","messages":[{"role":"user","content":"SECRET"}]}`, []string{"system: SECRET s", "user: SECRET"}, true},
	// Prompts.
	{"ollama generate", "ollama", "/api/generate", `{"model":"m","system":"s","prompt":"SECRET","suffix":"x"}`, []string{"system: s", "user: SECRET", "user: x"}, true},
	{"ollama completions", "ollama", "/v1/completions", `{"model":"m","prompt":"SECRET"}`, []string{"user: SECRET"}, true},
	{"ollama responses", "ollama", "/v1/responses", `{"model":"m","input":"SECRET"}`, []string{"user: SECRET"}, true},
	{"anthropic complete", "anthropic", "/v1/complete", `{"model":"m","prompt":"SECRET"}`, []string{"user: SECRET"}, true},
	// Anthropic's API on another vendor.
	{"system on /v1/messages", "ollama", "/llm/call/x/v1/messages", `{"system":"SECRET","messages":[{"role":"user","content":"hi"}]}`, []string{"system: SECRET", "user: hi"}, true},
	{"system elsewhere", "openai", "/v1/chat/completions", `{"system":"x","messages":[{"role":"user","content":"hi"}]}`, []string{"user: hi"}, false},
	// Decisions.
	{"decision", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"model":"m","input":"a SECRET","questions":[{"type":"choice","name":"q","instructions":"SECRET?","choices":[{"value":"v","description":"SECRET d"}]},{"type":"score","name":"r","instructions":"i","levels":[{"label":"low"}]}]}`,
		[]string{"system: SECRET?", "system: v", "system: SECRET d", "system: i", "system: low", "user: a SECRET"}, true},
	{"systemone", requestFilterFormatSystemOne, "/v1/systemone", `{"model":"m","state":"a SECRET","questions":{"q/1":{"type":"choice","instructions":"i SECRET","criteria":{"a":"SECRET"}},"r":{"type":"score","instructions":"j","criteria":["low"]}}}`,
		[]string{"system: i SECRET", `system: {"a":"SECRET"}`, "system: j", `system: ["low"]`, "user: a SECRET"}, true},
	// Embeddings and Responses keep their extractors.
	{"embeddings", requestFilterFormatOpenAIInput, "/v1/embeddings", `{"model":"m","input":["SECRET","b"]}`, []string{"user: SECRET", "user: b"}, true},
	{"responses", requestFilterFormatOpenAIResponses, "/v1/responses", `{"instructions":"s","input":[{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_text","text":"b"}]}]}`, []string{"system: s", "user: a\nb"}, true},
	{"responses file", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":[{"role":"user","content":[{"type":"input_text","text":"a"},{"type":"input_file","file_data":"AA"}]}]}`, []string{"user: a"}, false},
	// Tool and thinking text is not in the view.
	{"openai tools", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{\"q\":1}"}}]},{"role":"tool","tool_call_id":"c","content":"r SECRET"}]}`,
		[]string{"user: a", "assistant: ", "tool: r SECRET"}, false},
	{"anthropic tools", "anthropic", "/v1/messages", `{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"hm","signature":"s"},{"type":"text","text":"SECRET"},{"type":"tool_use","id":"c","name":"f","input":{"q":"x"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"r"}]}]}`,
		[]string{"assistant: SECRET", "user: "}, false},
	{"anthropic tool result alone", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[{"type":"text","text":"r"}]}]}]}`, []string{"user: "}, false},
	{"google tools", "google_ai", "/x", `{"contents":[{"role":"user","parts":[{"functionResponse":{"name":"f","response":{"r":"x"}}}]}]}`, []string{"user: "}, false},
	{"converse tools", "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"toolResult":{"toolUseId":"c","content":[{"text":"r"}]}}]}]}`, []string{"user: "}, false},
	{"anthropic blocks in openai's format", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"r"},{"type":"thinking","thinking":"hm"},{"type":"text","text":"SECRET"}]}]}`, []string{"user: SECRET"}, false},
	{"huggingface tools", "huggingface", "/x", `{"messages":[{"role":"user","content":"SECRET"},{"role":"tool","tool_call_id":"c","content":"r"}]}`, []string{"user: SECRET", "tool: "}, false},
	{"google openai path, tools", "google_ai", "/x", `{"messages":[{"role":"tool","tool_call_id":"c","content":"r"},{"role":"user","content":"SECRET"}]}`, []string{"tool: ", "user: SECRET"}, false},
	{"bedrock chat, tools", "bedrock", "/model/m/invoke", `{"messages":[{"role":"tool","content":"r"},{"role":"user","content":[{"type":"text","text":"SECRET"}]}]}`, []string{"tool: ", "user: SECRET"}, false},
	{"converse reasoning", "bedrock", "/model/m/converse", `{"messages":[{"role":"assistant","content":[{"reasoningContent":{"reasoningText":{"text":"hm"}}},{"text":"SECRET"}]}]}`, []string{"assistant: SECRET"}, false},
	{"ollama responses items", "ollama", "/v1/responses", `{"model":"m","instructions":"s SECRET","input":[{"role":"user","content":[{"type":"input_text","text":"a SECRET"}]},{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"hm"}]},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"},{"type":"function_call_output","call_id":"c","output":"r"},{"type":"message","role":"assistant","content":"ok"}]}`,
		[]string{"system: s SECRET", "user: a SECRET", "assistant: ok"}, false},
	{"refusal", "openai", "/v1/chat/completions", `{"messages":[{"role":"assistant","content":null,"refusal":"no"}]}`, []string{"assistant: "}, false},
	{"a user's name", "openai", "/v1/chat/completions", `{"messages":[{"role":"user","name":"x","content":"a"}]}`, []string{"user: a"}, false},
	{"text under a tool argument's id", "anthropic", "/v1/messages", `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"c","input":{"id":"x"}}]}]}`, []string{"assistant: "}, false},
	{"text beside an image", "anthropic", "/v1/messages", `{"messages":[{"role":"user","content":[{"type":"image","note":"x","source":{"type":"base64","media_type":"image/png","data":"AA"}}]}]}`, []string{"user: "}, false},
	// Bodies that can't be read.
	{"not JSON", "google_ai", "/x", `{"contents":[]} x`, nil, false},
	{"empty", "openai", "/x", ``, nil, false},
	{"case variant", "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"a"}]}],"Messages":[{"content":[{"text":"b"}]}]}`, []string{"user: a"}, false},
	{"decision of a wrong type", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"input":7,"questions":[{"instructions":"x"}]}`, nil, false},
}

func TestScriptMessages_EveryShape(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range scriptViews {
		t.Run(tc.name, func(t *testing.T) {
			v, texts, out := viewOf(t, p, tc.format, tc.path, tc.body)
			assert.Equal(t, tc.want, texts)
			assert.Equal(t, tc.complete, v.complete, "complete")
			if len(out) == 0 {
				return
			}
			same, err := v.apply(out, []byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(same), "unchanged messages keep the body")
			if tc.format == requestFilterFormatOpenAIInput || tc.format == requestFilterFormatOpenAIResponses {
				return // their reconstructors write changes
			}

			for i := range out {
				out[i]["content"] = strings.ReplaceAll(out[i]["content"].(string), "SECRET", "[X]")
			}
			got, err := v.apply(out, []byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, strings.ReplaceAll(tc.body, "SECRET", "[X]"), string(got))
		})
	}
}

// On requests the extractors read whole, scripts get the same messages.
func TestScriptMessages_SameAsTheExtractorOnPlainRequests(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range []struct{ format, body string }{
		{"openai", `{"messages":[{"role":"developer","content":"d"},{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},{"role":"assistant","content":""},{"role":"tool","tool_call_id":"c","content":"r"},{"role":"function","name":"f","content":"r"},{"content":null},{"role":"user","content":[]}]}`},
		{"openai", `{"messages":[]}`},
		{"openai", `{"messages":null}`},
		{"ollama", `{"messages":[{"role":"system","content":"s"},{"role":"user","content":"a","images":["AA"]}]}`},
		{"anthropic", `{"system":"","messages":[{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},{"role":"assistant","content":"x"},{"role":"system","content":"y"}]}`},
		{"google_ai", `{"systemInstruction":{"parts":[{"text":"s"},{"text":"t"}]},"contents":[{"parts":[{"text":"a"},{"text":"b"}]},{"role":"model","parts":[]},{"role":"user"}]}`},
		{"vertex", `{"contents":[{"role":"user","parts":{"text":"a"}},{"parts":[{"text":"b"}]}]}`},
		{"vertex", `{"contents":{"parts":[{"text":"a"}]}}`},
	} {
		base, err := p.messageExtractorRegistry.Extract(tc.format, nil, []byte(tc.body))
		require.NoError(t, err)
		v := p.readScriptMessages(nil, tc.format, []byte(tc.body), base)
		assert.Equal(t, extractedText(base), extractedText(v.contents()), tc.body)
	}
}

func TestScriptMessages_Apply(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	const parts = `{"messages":[{"role":"user","content":[{"type":"text","text":"one"},{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"two","x":1}]}]}`
	for _, tc := range []struct{ name, text, want string }{
		{"first part", "1one!two", `{"messages":[{"role":"user","content":[{"type":"text","text":"1one!"},{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"two","x":1}]}]}`},
		{"last part", "one2", `{"messages":[{"role":"user","content":[{"type":"text","text":"one"},{"type":"image_url","image_url":{"url":"u"}},{"type":"text","text":"2","x":1}]}]}`},
		{"across parts", "[X]", `{"messages":[{"role":"user","content":[{"type":"text","text":"[X]"},{"type":"image_url","image_url":{"url":"u"}}]}]}`},
	} {
		v, _, out := viewOf(t, p, "openai", "/x", parts)
		out[0]["content"] = tc.text
		got, err := v.apply(out, []byte(parts))
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.want, string(got), tc.name)
	}

	const chat = `{"messages":[{"role":"user","content":"a"},{"role":"assistant","content":null,"tool_calls":[]}]}`
	v, _, _ := viewOf(t, p, "openai", "/x", chat)
	msg := func(role string, content any) map[string]interface{} {
		return map[string]interface{}{"role": role, "content": content}
	}
	for name, out := range map[string][]map[string]interface{}{
		"fewer":              {msg("user", "a")},
		"another role":       {msg("system", "a"), msg("assistant", "")},
		"content not text":   {msg("user", 7), msg("assistant", "")},
		"nothing to replace": {msg("user", "a"), msg("assistant", "new")},
	} {
		_, err := v.apply(out, []byte(chat))
		assert.ErrorIs(t, err, errNotInPlace, name)
	}

	const decision = `{"model":"m","state":"s","questions":{"q":{"type":"choice","instructions":"i","criteria":{"a":"b"}}}}`
	v, _, out := viewOf(t, p, requestFilterFormatSystemOne, "/v1/systemone", decision)
	out[1]["content"] = "not JSON"
	_, err := v.apply(out, []byte(decision))
	require.Error(t, err)
	assert.NotErrorIs(t, err, errNotInPlace, "today's rebuild would drop the edit")
}

// Messages a script added or removed: the body is rebuilt in its own shape, or
// kept when it has no messages.
func TestScriptMessages_Rebuild(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range []struct{ name, format, path, body, want string }{
		{"openai", "openai", "/x", `{"messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`, `{"messages":[{"role":"user","content":"a"}]}`},
		{"google openai path", "google_ai", "/x", `{"messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`, `{"messages":[{"role":"user","content":"a"}]}`},
		{"vertex rawPredict", "vertex", "/x", `{"anthropic_version":"v","system":"s","messages":[{"role":"user","content":"b"}]}`, `{"anthropic_version":"v","system":"s","messages":[]}`},
		{"ollama /v1/messages", "ollama", "/v1/messages", `{"system":"s","messages":[{"role":"user","content":"b"}]}`, `{"system":"s","messages":[]}`},
		{"google system_instruction", "google_ai", "/x", `{"system_instruction":{"parts":[{"text":"s"}]},"contents":[{"role":"user","parts":[{"text":"b"}]}]}`, `{"systemInstruction":{"parts":[{"text":"s"}]},"contents":[]}`},
		{"decision", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"input":"e","questions":[{"instructions":"i","choices":[{"value":"a"}]}]}`, `{"input":"e","questions":[{"instructions":"i","choices":[{"value":"a"}]}]}`},
		{"ollama generate", "ollama", "/x", `{"system":"s","prompt":"a"}`, `{"system":"s","prompt":"a"}`},
		{"ollama responses", "ollama", "/x", `{"input":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`, `{"input":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}`},
		{"anthropic complete", "anthropic", "/x", `{"prompt":"a","stop":"b"}`, `{"prompt":"a","stop":"b"}`},
	} {
		v, _, out := viewOf(t, p, tc.format, tc.path, tc.body)
		require.Greater(t, len(out), 1, tc.name)
		out = out[:len(out)-1]
		if tc.name == "decision" { // the choice and the evidence are left
			_, _, out = viewOf(t, p, tc.format, tc.path, tc.body)
			out = out[1:]
		}
		_, err := v.apply(out, []byte(tc.body))
		require.ErrorIs(t, err, errNotInPlace, tc.name)
		got, err := v.rebuild(p.messageReconstructorRegistry, out, []byte(tc.body))
		require.NoError(t, err, tc.name)
		assert.JSONEq(t, tc.want, string(got), tc.name)
	}
	v, _, out := viewOf(t, p, "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"a"}]},{"role":"user","content":[{"text":"b"}]}]}`)
	_, err := v.rebuild(p.messageReconstructorRegistry, out[:1], nil)
	assert.ErrorContains(t, err, "no message reconstructor", "as before")
}

func BenchmarkScriptMessages(b *testing.B) {
	p := New(nil, nil, &Config{})
	content, _ := json.Marshal(strings.Repeat("some \"text\" ", 100))
	body := []byte(`{"messages":[` + strings.Repeat(`{"role":"user","content":`+string(content)+`},`, 800) + `{"role":"user","content":"x"}]}`)
	b.SetBytes(int64(len(body)))
	for b.Loop() {
		p.readScriptMessages(nil, "openai", body, nil)
	}
}
