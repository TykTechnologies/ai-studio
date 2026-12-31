package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// extractedText lists messages as "role: text", the view a script filter gets.
func extractedText(messages []llms.MessageContent) []string {
	out := make([]string, len(messages))
	for i, m := range messages {
		text := ""
		for _, part := range m.Parts {
			if t, ok := part.(llms.TextContent); ok {
				text += t.Text
			}
		}
		out[i] = string(m.Role) + ": " + text
	}
	return out
}

const chatHi = `"messages":[{"role":"user","content":"hi"}]`

// Only what holds the messages is read: a field of an unexpected type
// anywhere else must not hide them from the filters (midsommar-clean-6no74).
func TestExtractMessages_OtherFieldsDoNotMatter(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	const hi = "human: hi"
	for _, tc := range []struct {
		name, format, body string
		want               []string
	}{
		{"numeric reasoning_effort", "openai", `{"reasoning_effort":50,` + chatHi + `}`, []string{hi}},
		{"boolean reasoning_effort", "openai", `{"reasoning_effort":true,` + chatHi + `}`, []string{hi}},
		{"string max_tokens", "openai", `{"max_tokens":"100",` + chatHi + `}`, []string{hi}},
		{"fractional max_tokens", "openai", `{"max_tokens":100.5,` + chatHi + `}`, []string{hi}},
		{"fractional logit_bias", "openai", `{"logit_bias":{"5":1.5},` + chatHi + `}`, []string{hi}},
		{"string modalities", "openai", `{"modalities":"text",` + chatHi + `}`, []string{hi}},
		{"numeric user", "openai", `{"user":42,` + chatHi + `}`, []string{hi}},
		{"boolean tool parameters", "openai", `{"tools":[{"function":{"parameters":true}}],` + chatHi + `}`, []string{hi}},
		{"number no float holds", "openai", `{"metadata":{"a":1e999},` + chatHi + `}`, []string{hi}},
		{"tool call arguments as an object", "openai",
			`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"calling","tool_calls":[{"function":{"name":"f","arguments":{"a":1}}}]}]}`,
			[]string{hi, "ai: calling"}},
		{"tool_calls, name and tool_call_id of any type", "openai",
			`{"messages":[{"role":"user","content":"hi","tool_calls":"x","name":7,"tool_call_id":{}}]}`, []string{hi}},
		{"number no float holds in a part", "openai",
			`{"messages":[{"role":"user","content":[{"type":"text","text":"hi","n":1e999}]}]}`, []string{hi}},
		{"ollama tool call arguments are objects", "ollama",
			`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":"","tool_calls":[{"function":{"name":"f","arguments":{"a":1}}}]}]}`,
			[]string{hi, "ai: "}},
		{"anthropic, odd top-level fields", "anthropic",
			`{"max_tokens":"5","metadata":1e999,"system":"sys",` + chatHi + `}`, []string{"system: sys", hi}},
		{"anthropic, number no float holds in a tool_use", "anthropic",
			`{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","input":{"n":1e999}}]}]}`,
			[]string{hi, "ai: "}},
		{"anthropic, number no float holds in system", "anthropic",
			`{"system":[{"type":"text","text":"sys","n":1e999}],` + chatHi + `}`, []string{"system: sys", hi}},
		{"google, odd other fields", "google_ai",
			`{"generationConfig":7,"systemInstruction":{"role":1},"contents":[{"role":"user","parts":[{"text":"hi","thought":"x","functionCall":3}]}]}`, []string{hi}},
		// Google reads one object where its API takes a list, and its own
		// examples are written that way.
		{"google, single content and part", "google_ai",
			`{"systemInstruction":{"parts":{"text":"sys"}},"contents":{"role":"user","parts":{"text":"hi"}}}`, []string{"system: sys", hi}},
		{"vertex, single part", "vertex", `{"contents":[{"role":"model","parts":{"text":"hi"}}]}`, []string{"ai: hi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := p.messageExtractorRegistry.Extract(tc.format, nil, []byte(tc.body))
			require.NoError(t, err)
			assert.Equal(t, tc.want, extractedText(got))
		})
	}
}

// The OpenAI extractor returns what decoding the whole request returned, for
// every request that could be decoded.
func TestExtractMessages_OpenAISameAsWholeRequest(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`null`, `{}`, `{"messages":null}`, `{"messages":[]}`, `{"messages":[null]}`, `{"messages":[{}]}`,
		`{"model":"m","input":["a","b"]}`,
		`{"model":"m","reasoning_effort":"high","max_tokens":5,` + chatHi + `}`,
		`{"messages":[{"role":"system","content":"s"},{"role":"developer","content":"d"},{"role":"function","name":"f","content":"r"},
		  {"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"f","arguments":"{}"}}]},
		  {"role":"tool","tool_call_id":"a","content":"out \u00e9\ud83d\ude00"},{"role":"assistant"},{"role":"user","content":""}]}`,
		`{"messages":[{"role":"user","content":[null,{"type":"text","text":"a"},{"type":"text"},{"type":"text","text":null},{"type":"text","text":"b","n":1.5},
		  {"type":"image_url","image_url":{"url":"u","detail":"low"}},{"type":"image_url","image_url":{"url":"u"}},{"type":"image_url","image_url":"u"},
		  {"type":"input_audio","input_audio":{"data":"x"}},{"type":"refusal","refusal":"no"},{"type":"file","file":{}}]},{"role":"user","content":[]}]}`,
	} {
		whole := &ChatCompletionRequest{}
		require.NoError(t, json.Unmarshal([]byte(body), whole), body)
		got, err := (&OpenAIMessageExtractor{}).ExtractMessages(nil, []byte(body))
		require.NoError(t, err, body)
		assert.Equal(t, whole.GetMessages(), got, body)
	}
}

// Only the spelling the vendor reads counts: a key in another letter case is
// ignored, before or after the real one, so it can't hide the messages.
func TestExtractMessages_OtherLetterCaseIsIgnored(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	const (
		msg    = `{"role":"user","content":"hi"}`
		turn   = `{"role":"user","parts":[{"text":"hi"}]}`
		google = `"contents":[` + turn + `]`
	)
	hi, sys := []string{"human: hi"}, []string{"system: sys", "human: hi"}
	// both puts the variant after and before the real member.
	both := func(real, variant string) []string { return []string{real + "," + variant, variant + "," + real} }
	type shape struct {
		format, around string // around has %s where the members go
		members        []string
		want           []string
	}
	var shapes []shape
	add := func(want []string, around, real string, variants []string, formats ...string) {
		for _, f := range formats {
			for _, v := range variants {
				shapes = append(shapes, shape{f, around, both(real, v), want})
			}
		}
	}
	add(hi, `{%s}`, `"messages":[`+msg+`]`, []string{`"Messages":[]`, `"MESSAGES":null`, `"me\u017f\u017fages":[]`, `"mESSAGES":"x"`,
		`"Messages":[{"role":"user","content":"other"}]`}, "openai", "anthropic")
	add(hi, `{"messages":[{"role":"user",%s}]}`, `"content":"hi"`, []string{`"Content":""`, `"CONTENT":null`, `"cOntent":7`}, "openai", "anthropic")
	add(hi, `{"messages":[{"content":"hi",%s}]}`, `"role":"user"`, []string{`"Role":"assistant"`, `"ROLE":7`}, "openai", "anthropic")
	add(hi, `{"messages":[{"role":"user","content":[{"type":"text",%s}]}]}`, `"text":"hi"`, []string{`"Text":""`, `"TEXT":7`}, "openai", "anthropic")
	add(hi, `{"messages":[{"role":"user","content":[{"text":"hi",%s}]}]}`, `"type":"text"`, []string{`"Type":"image_url"`, `"TYPE":7`}, "openai", "anthropic")
	add(sys, `{%s,`+chatHi+`}`, `"system":"sys"`, []string{`"System":""`, `"SYSTEM":null`}, "anthropic")
	add(hi, `{%s}`, google, []string{`"Contents":[]`, `"CONTENTS":null`, `"cOntents":"x"`}, "google_ai", "vertex")
	add(hi, `{"contents":[{"role":"user",%s}]}`, `"parts":[{"text":"hi"}]`, []string{`"Parts":[]`, `"PARTS":null`}, "google_ai", "vertex")
	add(hi, `{"contents":[{"parts":[{"text":"hi"}],%s}]}`, `"role":"user"`, []string{`"Role":"model"`, `"ROLE":7`}, "google_ai", "vertex")
	add(hi, `{"contents":[{"role":"user","parts":[{%s}]}]}`, `"text":"hi"`, []string{`"Text":""`, `"TEXT":7`}, "google_ai", "vertex")
	add(sys, `{%s,`+google+`}`, `"systemInstruction":{"parts":[{"text":"sys"}]}`, []string{`"SystemInstruction":{}`, `"systeminstruction":null`}, "google_ai", "vertex")
	add(sys, `{"systemInstruction":{%s},`+google+`}`, `"parts":[{"text":"sys"}]`, []string{`"Parts":[]`, `"PARTS":null`}, "google_ai", "vertex")
	add(sys, `{"systemInstruction":{"parts":[{%s}]},`+google+`}`, `"text":"sys"`, []string{`"Text":""`}, "google_ai", "vertex")
	// The single-object form is decoded by other types.
	add(hi, `{"contents":{"role":"user",%s}}`, `"parts":{"text":"hi"}`, []string{`"Parts":[]`}, "google_ai", "vertex")
	add(hi, `{"contents":{"parts":{%s}}}`, `"text":"hi"`, []string{`"Text":""`}, "google_ai", "vertex")
	for _, s := range shapes {
		for _, members := range s.members {
			body := strings.Replace(s.around, "%s", members, 1)
			got, err := p.messageExtractorRegistry.Extract(s.format, nil, []byte(body))
			if assert.NoError(t, err, "%s %s", s.format, body) {
				assert.Equal(t, s.want, extractedText(got), "%s %s", s.format, body)
			}
		}
	}

	// With no other spelling there are no messages, to the vendor either.
	for format, body := range map[string]string{
		"openai":    `{"Messages":[` + msg + `]}`,
		"anthropic": `{"Messages":[` + msg + `],"System":"sys"}`,
		"google_ai": `{"Contents":[` + turn + `]}`,
		"vertex":    `{"Contents":[` + turn + `]}`,
	} {
		got, err := p.messageExtractorRegistry.Extract(format, nil, []byte(body))
		require.NoError(t, err, format)
		assert.Empty(t, got, format)
	}
}

// unreadableChats are requests that carry messages, or part of one, that
// can't be read.
var unreadableChats = []struct{ name, format, body string }{
	{"messages is a string", "openai", `{"messages":"SECRET"}`},
	{"messages is an object", "openai", `{"messages":{"role":"user","content":"SECRET"}}`},
	{"messages is a number no float holds", "openai", `{"messages":1e999}`},
	{"a message is a string", "openai", `{"messages":["SECRET"]}`},
	{"role is a number", "openai", `{"messages":[{"role":1,"content":"SECRET"}]}`},
	{"content is an object", "openai", `{"messages":[{"role":"user","content":{"type":"text","text":"SECRET"}}]}`},
	{"content is a number", "openai", `{"messages":[{"role":"user","content":1234567812345678}]}`},
	{"a part is a string", "openai", `{"messages":[{"role":"user","content":["SECRET"]}]}`},
	{"a part has no type", "openai", `{"messages":[{"role":"user","content":[{"text":"SECRET"}]}]}`},
	{"a part's text is an object", "openai", `{"messages":[{"role":"user","content":[{"type":"text","text":{"value":"SECRET"}}]}]}`},
	{"ollama", "ollama", `{"messages":[{"role":"user","content":["SECRET"]}]}`},
	// Ollama reads any spelling, so which one it takes is not left to a guess.
	{"ollama, Messages after", "ollama", `{` + chatHi + `,"Messages":[]}`},
	{"ollama, Messages before", "ollama", `{"Messages":null,` + chatHi + `}`},
	{"ollama, Messages alone", "ollama", `{"Messages":[{"role":"user","content":"SECRET"}]}`},
	{"ollama, Content after", "ollama", `{"messages":[{"role":"user","content":"SECRET","Content":null}]}`},
	{"ollama, Content before", "ollama", `{"messages":[{"role":"user","Content":"","content":"SECRET"}]}`},
	{"ollama, Role", "ollama", `{"messages":[{"role":"user","Role":"system","content":"SECRET"}]}`},
	{"anthropic messages", "anthropic", `{"messages":"SECRET"}`},
	{"anthropic role", "anthropic", `{"messages":[{"role":["user"],"content":"SECRET"}]}`},
	{"anthropic content", "anthropic", `{"messages":[{"role":"user","content":{"type":"text","text":"SECRET"}}]}`},
	{"anthropic block", "anthropic", `{"messages":[{"role":"user","content":["SECRET"]}]}`},
	{"anthropic system", "anthropic", `{"system":{"type":"text","text":"SECRET"},` + chatHi + `}`},
	{"google contents", "google_ai", `{"contents":"SECRET"}`},
	{"google content", "google_ai", `{"contents":["SECRET"]}`},
	{"google part", "google_ai", `{"contents":[{"parts":["SECRET"]}]}`},
	{"google text", "google_ai", `{"contents":[{"parts":[{"text":["SECRET"]}]}]}`},
	{"google system instruction", "google_ai", `{"systemInstruction":"SECRET","contents":[{"parts":[{"text":"hi"}]}]}`},
	{"vertex", "vertex", `{"contents":[{"parts":["SECRET"]}]}`},
}

func TestRequestFilters_UnreadableMessagesAreRefused(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range unreadableChats {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/x", strings.NewReader(tc.body))
			filter := &models.Filter{Name: "script", Script: []byte(`output := {block: false}`)}
			llm := &models.LLM{Vendor: models.Vendor(tc.format), Filters: []*models.Filter{filter}}
			_, err := p.runRequestFilters(llm, r, []byte(tc.body), tc.format, "m")
			require.ErrorContains(t, err, "Policy error: the request could not be read for screening")
			assert.NotContains(t, err.Error(), "SECRET", "the refusal must not repeat the content")
			assert.NotContains(t, err.Error(), "Go struct", "the refusal must not show Go types")
		})
	}
}

// With only log-only filters the request goes through, recorded as not
// checked, as for the formats that fail closed.
func TestRequestFilters_UnreadableMessagesPassLogOnly(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAI, serveStatus(500), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
	})
	h.setFilters(logOnly(redactGuardrail(guardrails.ScopeAllUser)))
	const body = `{"model":"gpt-4o","messages":[{"role":"user","content":{"type":"text","text":"hi"}}]}`
	resp, out := h.post("/llm/rest/primary/v1/chat/completions", body)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	require.Len(t, h.primaryVendor.calls(), 1)
	h.logged(notChecked)
}

// notChats are the bodies that carry no messages. They reach the filters
// with none, and pass, as before.
var notChats = []struct{ name, format, body string }{
	{"empty body", "openai", ``},
	{"empty body, google", "google_ai", ``},
	{"empty body, vertex", "vertex", ``},
	{"empty body, anthropic", "anthropic", ``},
	{"multipart upload", "openai", "--b\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a.wav\"\r\n\r\nRIFF\x00\x01\r\n--b--\r\n"},
	{"multipart upload, vertex", "vertex", "--b\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nx\r\n--b--\r\n"},
	{"not one JSON value", "google_ai", `{"contents":[]} x`},
	{"JSON array", "openai", `["a"]`},
	{"JSON string", "anthropic", `"a"`},
	{"JSON null", "google_ai", `null`},
	{"embeddings", "openai", `{"model":"m","input":["a",1.5]}`},
	{"embeddings, google", "google_ai", `{"content":{"parts":[{"text":"a"}]}}`},
	{"embeddings, vertex", "vertex", `{"instances":[{"content":"a"}]}`},
	{"embeddings, ollama", "ollama", `{"model":"m","input":"a"}`},
	{"null messages", "openai", `{"messages":null}`},
	{"no messages", "openai", `{"messages":[]}`},
	{"vendor without an extractor", "huggingface", `{"messages":"a"}`},
}

func TestRequestFilters_NotChatPasses(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range notChats {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/x", strings.NewReader(tc.body))
			llm := &models.LLM{Vendor: models.Vendor(tc.format), Filters: []*models.Filter{redactGuardrail(guardrails.ScopeAllUser)}}
			out, err := p.runRequestFilters(llm, r, []byte(tc.body), tc.format, "m")
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(out))
			messages, _ := p.messageExtractorRegistry.Extract(tc.format, r, []byte(tc.body))
			assert.Empty(t, messages)
		})
	}
}

// How bodies that are not JSON meet the filters over HTTP. When the model is
// in the path (Google AI here) they reach the filters and pass. When it is in
// the body (OpenAI), and for a GET, the request is answered before any filter.
func TestRequestFilters_NotChatOverHTTP(t *testing.T) {
	t.Parallel()
	const (
		google    = "/llm/call/primary/v1beta/models/g:generateContent"
		openai    = "/llm/call/primary/v1/audio/transcriptions"
		multipart = "--b\r\nContent-Disposition: form-data; name=\"file\"\r\n\r\nRIFF\r\n--b--\r\n"
	)
	for _, tc := range []struct {
		name               string
		vendor             models.Vendor
		method, path, body string
		reachesVendor      bool
		status             int
	}{
		{"google, empty", models.GOOGLEAI, http.MethodPost, google, "", true, http.StatusOK},
		{"google, multipart", models.GOOGLEAI, http.MethodPost, google, multipart, true, http.StatusOK},
		{"openai, empty", models.OPENAI, http.MethodPost, openai, "", false, http.StatusBadRequest},
		{"openai, multipart", models.OPENAI, http.MethodPost, openai, multipart, false, http.StatusBadRequest},
		{"openai, list models", models.OPENAI, http.MethodGet, "/llm/call/primary/v1/models", "", false, http.StatusMethodNotAllowed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFailoverHarness(t, serveStatus(http.StatusOK), serveStatus(500), func(primary, _ *models.LLM) {
				primary.Failover = models.LLMFailover{}
				primary.Vendor = tc.vendor
				primary.Filters = []*models.Filter{redactGuardrail(guardrails.ScopeAllUser)}
			})
			req, err := http.NewRequest(tc.method, "http://127.0.0.1:"+strconv.Itoa(h.port)+tc.path, strings.NewReader(tc.body))
			require.NoError(t, err)
			req.Header.Set("Authorization", "Bearer "+h.apiKey)
			req.Header.Set("Content-Type", "multipart/form-data; boundary=b")
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			resp.Body.Close()
			assert.Equal(t, tc.status, resp.StatusCode)
			calls := h.primaryVendor.calls()
			if !tc.reachesVendor {
				assert.Empty(t, calls)
				return
			}
			require.Len(t, calls, 1)
			assert.Equal(t, tc.body, string(calls[0].Body))
		})
	}
}

// BenchmarkExtractMessages reads a 1 MB request: a long conversation, and one
// big text.
func BenchmarkExtractMessages(b *testing.B) {
	p := New(nil, nil, &Config{})
	many := strings.Repeat("lorem ipsum \\n", 40)
	one := strings.Repeat("lorem ipsum \\n", 80_000)
	repeat := func(msg string) string { return strings.Repeat(msg+",", 2000) + msg }
	for _, bc := range []struct{ name, format, body string }{
		{"openai/turns", "openai", `{"model":"m","messages":[` + repeat(`{"role":"user","content":"`+many+`"}`) + `]}`},
		{"openai/parts", "openai", `{"model":"m","messages":[` + repeat(`{"role":"user","content":[{"type":"text","text":"`+many+`"}]}`) + `]}`},
		{"openai/one", "openai", `{"model":"m","messages":[{"role":"user","content":"` + one + `"}]}`},
		{"anthropic/turns", "anthropic", `{"model":"m","messages":[` + repeat(`{"role":"user","content":[{"type":"text","text":"`+many+`"}]}`) + `]}`},
		{"google/turns", "google_ai", `{"contents":[` + repeat(`{"role":"user","parts":[{"text":"`+many+`"}]}`) + `]}`},
		{"google/one", "google_ai", `{"contents":[{"role":"user","parts":[{"text":"` + one + `"}]}]}`},
	} {
		b.Run(bc.name, func(b *testing.B) {
			body := []byte(bc.body)
			b.SetBytes(int64(len(body)))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := p.messageExtractorRegistry.Extract(bc.format, nil, body); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
