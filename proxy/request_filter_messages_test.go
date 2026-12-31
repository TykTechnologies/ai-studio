//go:build enterprise

package proxy

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

func scriptFilter(name, script string) *models.Filter {
	return &models.Filter{Name: name, Script: []byte(script)}
}

// Script filters that read input.messages, as most custom scripts do.
func blockSecretInMessages() *models.Filter {
	return scriptFilter("block", `
text := import("text")
hit := false
for m in input.messages { if text.contains(m.content, "SECRET") { hit = true } }
output := {block: hit, message: "secret found"}`)
}

func redactSecretInMessages() *models.Filter {
	return scriptFilter("redact", `
text := import("text")
msgs := []
for m in input.messages { msgs = append(msgs, {role: m.role, content: text.replace(m.content, "SECRET", "[REDACTED]", -1)}) }
output := {block: false, messages: msgs}`)
}

// A script that reads input.messages sees the content whatever the type of
// the request's other fields (midsommar-clean-6no74).
func TestScriptFilters_SeeMessagesBesideOddFields(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAI, serveStatus(500), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
	})
	const msgs = `"messages":[{"role":"user","content":"my SECRET is here"}]`
	bodies := map[string]string{
		"well formed":      `{"model":"gpt-4o",` + msgs + `}`,
		"reasoning_effort": `{"model":"gpt-4o","reasoning_effort":50,` + msgs + `}`,
		"max_tokens":       `{"model":"gpt-4o","max_tokens":"100",` + msgs + `}`,
		"user":             `{"model":"gpt-4o","user":42,` + msgs + `}`,
		"tool call arguments": `{"model":"gpt-4o","messages":[{"role":"user","content":"my SECRET is here"},` +
			`{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"x","arguments":{"a":1}}}]}]}`,
	}
	for _, path := range []string{"/llm/rest/primary/v1/chat/completions", "/llm/call/primary/v1/chat/completions"} {
		h.setFilters(blockSecretInMessages())
		for name, body := range bodies {
			before := len(h.primaryVendor.calls())
			resp, out := h.post(path, body)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s %s: %s", path, name, out)
			assert.Contains(t, string(out), "secret found", "%s %s", path, name)
			assert.Len(t, h.primaryVendor.calls(), before, "%s %s must not reach the vendor", path, name)
		}
		h.setFilters(redactSecretInMessages())
		for name, body := range bodies {
			resp, out := h.post(path, body)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s %s: %s", path, name, out)
			calls := h.primaryVendor.calls()
			sent := string(calls[len(calls)-1].Body)
			assert.Contains(t, sent, "[REDACTED]", "%s %s", path, name)
			assert.NotContains(t, sent, "SECRET", "%s %s", path, name)
		}
	}
}

// A key in another letter case can't hide the messages from a script: the
// request is refused, also when that key is the only one.
func TestScriptFilters_OtherLetterCaseIsRefused(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAI, serveStatus(500), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{blockSecretInMessages()}
	})
	const msgs = `[{"role":"user","content":"my SECRET is here"}]`
	for _, members := range []string{`"messages":` + msgs + `,"Messages":[]`, `"Messages":[],"messages":` + msgs, `"Messages":` + msgs} {
		resp, out := h.post("/llm/call/primary/v1/chat/completions", `{"model":"gpt-4o",`+members+`}`)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, members)
		assert.Contains(t, string(out), "could not be read for screening", members)
	}
	assert.Empty(t, h.primaryVendor.calls())
}

// Requests without messages pass. A script gets no messages for them, apart
// from the text of an embeddings request.
func TestScriptFilters_NotChatPasses(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range notChats {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/x", strings.NewReader(tc.body))
			llm := &models.LLM{Vendor: models.Vendor(tc.format), Filters: []*models.Filter{
				scriptFilter("count", `output := {block: len(input.messages) != 0, message: "messages"}`),
				redactSecretInMessages(),
			}}
			if strings.HasPrefix(tc.name, "embeddings") {
				llm.Filters = llm.Filters[1:]
			}
			out, err := p.runRequestFilters(llm, r, []byte(tc.body), tc.format, "m")
			require.NoError(t, err)
			assert.Equal(t, tc.body, string(out))
		})
	}
}

// After a filter changes the body, the next one reads the new messages. When
// they can no longer be read it must not get the old ones: a script that
// returns input.messages would put the earlier text back.
func TestScriptFilters_RereadAfterAChange(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	run := func(body string, filters ...*models.Filter) (string, error) {
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/v1/chat/completions", strings.NewReader(body))
		out, err := p.runRequestFilters(&models.LLM{Vendor: models.OPENAI, Filters: filters}, r, []byte(body), "openai", "m")
		return string(out), err
	}
	replaceBody := func(payload string) *models.Filter {
		return scriptFilter("replace", "output := {block: false, payload: `"+payload+"`}")
	}
	const chat = `{"messages":[{"role":"user","content":"my SECRET is here"}]}`

	t.Run("an odd field added by a filter", func(t *testing.T) {
		_, err := run(`{"messages":[{"role":"user","content":"hi"}]}`,
			replaceBody(`{"reasoning_effort":50,"messages":[{"role":"user","content":"SECRET"}]}`), blockSecretInMessages())
		require.ErrorContains(t, err, "secret found")
	})
	for name, payload := range map[string]string{
		"messages that cannot be read": `{"messages":["cleaned"]}`,
		"no longer JSON":               `{"messages":[`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := run(chat, replaceBody(payload), redactSecretInMessages())
			require.ErrorContains(t, err, "could not be read for screening")

			// Nothing after the change reads the messages.
			out, err := run(chat, replaceBody(payload))
			require.NoError(t, err)
			assert.Equal(t, payload, out)

			// Only log-only filters after it.
			out, err = run(chat, replaceBody(payload), logOnly(redactSecretInMessages()))
			require.NoError(t, err)
			assert.Equal(t, payload, out)
		})
	}
	t.Run("messages removed", func(t *testing.T) {
		out, err := run(chat, replaceBody(`{"input":"x"}`), redactSecretInMessages())
		require.NoError(t, err)
		assert.Equal(t, `{"input":"x"}`, out)
	})
	t.Run("a body that never was JSON", func(t *testing.T) {
		out, err := run("--b\r\nold\r\n", replaceBody("--b new"), redactSecretInMessages())
		require.NoError(t, err)
		assert.Equal(t, "--b new", out)
	})
}

// The same for decision requests; ordinary ones are screened as before.
func TestScriptFilters_DecisionOtherLetterCaseIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		format, path, ordinary string
		vendor                 models.Vendor
		serve                  http.HandlerFunc
	}{
		{requestFilterFormatOpenAIDecisions, "/v1/decisions", decisionRequestOpenAI, models.OPENAI, serveOpenAIDecision()},
		{requestFilterFormatSystemOne, "/v1/systemone", decisionRequestSystemOne, models.SYSTEMONE, serveSystemOneDecision()},
	} {
		t.Run(tc.format, func(t *testing.T) {
			h := newFailoverHarness(t, tc.serve, serveStatus(500), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{blockSecretInMessages()}
			})
			for _, route := range []string{"/llm/call/primary", "/llm/rest/primary"} {
				for _, c := range decisionLetterCases() {
					if c.format != tc.format {
						continue
					}
					resp, out := h.post(route+tc.path, c.body)
					assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s %s", route, c.name)
					assert.Contains(t, string(out), "could not be read for screening", "%s %s", route, c.name)
				}
				assert.Empty(t, h.primaryVendor.calls(), route)
				resp, out := h.post(route+tc.path, strings.Replace(tc.ordinary, "charged twice", "SECRET", 1))
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode, route)
				assert.Contains(t, string(out), "secret found", route)
				assert.Empty(t, h.primaryVendor.calls(), route)
			}
			for i, route := range []string{"/llm/call/primary", "/llm/rest/primary"} {
				resp, out := h.post(route+tc.path, tc.ordinary)
				require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", route, out)
				calls := h.primaryVendor.calls()
				require.Len(t, calls, i+1)
				assert.JSONEq(t, tc.ordinary, string(calls[i].Body), route)
			}
		})
	}
}

// A script reading input.messages sees the text in a content part whose type
// is not "text" (midsommar-clean-6t0rn), and can redact it.
func TestScriptFilters_OtherPartTypesAreInMessages(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	for _, tc := range []struct{ name, format, part string }{
		{"openai, unknown type", "openai", `{"type":"input_text","text":"SECRET"}`},
		{"anthropic, unknown type", "anthropic", `{"type":"note","text":"SECRET"}`},
		{"anthropic document", "anthropic", `{"type":"document","source":{"type":"text","media_type":"text/plain","data":"SECRET"}}`},
		{"anthropic search result", "anthropic", `{"type":"search_result","source":"s","title":"t","content":[{"type":"text","text":"SECRET"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"hi"},` + tc.part + `]}]}`
			run := func(f *models.Filter) (string, error) {
				r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/x", strings.NewReader(body))
				out, err := p.runRequestFilters(&models.LLM{Vendor: models.Vendor(tc.format), Filters: []*models.Filter{f}}, r, []byte(body), tc.format, "m")
				return string(out), err
			}
			_, err := run(blockSecretInMessages())
			require.ErrorContains(t, err, "secret found")
			out, err := run(redactSecretInMessages())
			require.NoError(t, err)
			assert.Equal(t, strings.ReplaceAll(body, "SECRET", "[REDACTED]"), out)
		})
	}
}

// Over HTTP, on routes where input.messages was empty: a script blocks, and
// one that returns messages redacts the body in place.
func TestScriptFilters_RoutesWithoutAnExtractor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, body string
		vendor           models.Vendor
	}{
		{"ollama generate", "/api/generate", `{"model":"m","prompt":"my SECRET","stream":false}`, models.OLLAMA},
		{"google system_instruction", "/v1beta/models/g:generateContent", `{"system_instruction":{"parts":[{"text":"SECRET"}]},"contents":[{"parts":[{"text":"hi"}]}]}`, models.GOOGLEAI},
		{"google openai path", "/v1beta/openai/chat/completions", `{"model":"g","messages":[{"role":"user","content":"SECRET"}]}`, models.GOOGLEAI},
		{"converse", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"SECRET"}]}]}`, models.BEDROCK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newFailoverHarness(t, serveStatus(http.StatusOK), serveStatus(500), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
			})
			h.setFilters(blockSecretInMessages())
			resp, out := h.post("/llm/call/primary"+tc.path, tc.body)
			assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
			assert.Contains(t, string(out), "secret found")
			assert.Empty(t, h.primaryVendor.calls())
			if tc.vendor == models.BEDROCK {
				return // the harness has no AWS credentials to sign with
			}
			h.setFilters(redactSecretInMessages())
			h.post("/llm/call/primary"+tc.path, tc.body)
			calls := h.primaryVendor.calls()
			require.Len(t, calls, 1)
			assert.Equal(t, strings.ReplaceAll(tc.body, "SECRET", "[REDACTED]"), string(calls[0].Body))
		})
	}
}

// Guardrails keep their own reading of a decision request: a rewrite still
// goes through the reconstructor, and choices are not among their messages.
func TestScriptFilters_GuardrailsKeepTheirMessages(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	body := `{"model":"m","input":"mail SECRET-123","questions":[{"type":"choice","name":"q","instructions":"i","choices":[{"value":"SECRET-123"},{"value":"b"}]}]}`
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/v1/decisions", strings.NewReader(body))
	out, err := p.runRequestFilters(&models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{
		scriptFilter("same", `output := {block: false, messages: input.messages}`),
		redactGuardrail(guardrails.ScopeAllMessages),
	}}, r, []byte(body), requestFilterFormatOpenAIDecisions, "m")
	require.NoError(t, err)
	assert.Contains(t, string(out), `"value":"SECRET-123"`)
	assert.NotContains(t, string(out), "mail SECRET-123")
}

// The shipped message-modifier example, which prefixes every system message,
// changes a decision request's instructions and evidence only.
func TestScriptFilters_MessageModifierOnDecisions(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile("../examples/filter-scripts/message-modifier.tengo")
	require.NoError(t, err)
	p := New(nil, nil, &Config{})
	for _, tc := range []struct{ format, path, body, want string }{
		{requestFilterFormatOpenAIDecisions, "/llm/rest/primary/v1/decisions",
			`{"model":"m","input":"a@b","questions":[{"type":"choice","name":"q","instructions":"i","choices":[{"value":"yes","description":"d"}]},{"type":"score","name":"r","instructions":"j","levels":[{"label":"low"}]}]}`,
			`{"model":"m","input":"a[AT]b","questions":[{"type":"choice","name":"q","instructions":"[SAFETY MODE ENABLED] i","choices":[{"value":"yes","description":"d"}]},{"type":"score","name":"r","instructions":"[SAFETY MODE ENABLED] j","levels":[{"label":"low"}]}]}`},
		{requestFilterFormatSystemOne, "/llm/rest/primary/v1/systemone",
			`{"model":"m","state":"a@b","questions":{"q":{"type":"choice","instructions":"i","criteria":{"yes":"d"}}}}`,
			`{"model":"m","state":"a[AT]b","questions":{"q":{"type":"choice","instructions":"[SAFETY MODE ENABLED] i","criteria":{"yes":"d"}}}}`},
	} {
		r := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		out, err := p.runRequestFilters(&models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{scriptFilter("modifier", string(script))}}, r, []byte(tc.body), tc.format, "m")
		require.NoError(t, err)
		assert.JSONEq(t, tc.want, string(out))
	}
}

// A script that returns messages and a payload: a payload that was used
// because input.messages were empty is still used now that they are not, and
// also when the messages change nothing.
func TestScriptFilters_MessagesAndPayload(t *testing.T) {
	t.Parallel()
	p := New(nil, nil, &Config{})
	redacted := `text.replace(input.raw_input, "SECRET", "[P]", -1)`
	same := scriptFilter("same", `text := import("text")
output := {block: false, messages: input.messages, payload: `+redacted+`}`)
	changed := scriptFilter("changed", `text := import("text")
msgs := []
for m in input.messages { msgs = append(msgs, {role: m.role, content: text.replace(m.content, "SECRET", "[M]", -1)}) }
output := {block: false, messages: msgs, payload: `+redacted+`}`)
	noChange := scriptFilter("no change", `output := {block: false, messages: input.messages, payload: input.raw_input}`)
	for _, tc := range []struct {
		name, format, body string
		changed            string // what a script that changes both gets
	}{
		{"converse", "bedrock", `{"messages":[{"role":"user","content":[{"text":"SECRET"}]},{"role":"assistant","content":[{"toolUse":{"toolUseId":"c","name":"f","input":{"a":"SECRET"}}}]}]}`, "[P]"},
		{"huggingface", "huggingface", `{"inputs":"SECRET"}`, "[P]"},
		{"ollama generate", "ollama", `{"prompt":"SECRET"}`, "[P]"},
		{"openai", "openai", `{"messages":[{"role":"user","content":"SECRET"}]}`, "[M]"},
		{"anthropic", "anthropic", `{"messages":[{"role":"user","content":"SECRET"}]}`, "[M]"},
		{"google", "google_ai", `{"contents":[{"role":"user","parts":[{"text":"SECRET"}]}]}`, "[M]"},
		{"responses", requestFilterFormatOpenAIResponses, `{"input":"SECRET"}`, "[M]"},
	} {
		run := func(f *models.Filter) string {
			r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/x", strings.NewReader(tc.body))
			out, err := p.runRequestFilters(&models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{f}}, r, []byte(tc.body), tc.format, "m")
			require.NoError(t, err, tc.name)
			return string(out)
		}
		assert.JSONEq(t, strings.ReplaceAll(tc.body, "SECRET", "[P]"), run(same), tc.name)
		assert.JSONEq(t, strings.ReplaceAll(tc.body, "SECRET", tc.changed), run(changed), tc.name)
		assert.Equal(t, tc.body, run(noChange), tc.name)
	}
}
