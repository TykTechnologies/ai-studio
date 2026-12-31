//go:build enterprise

package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/TykTechnologies/midsommar/v2/scripting"
)

// These scripts redact a text, or only add a message, and return another
// number of messages than they were shown.
const (
	redactAndAdd = `text := import("text")
msgs := [{role: "system", content: "be careful"}]
for m in input.messages { msgs = append(msgs, {role: m.role, content: text.replace(m.content, "SECRET", "[R]", -1)}) }
output := {block: false, messages: msgs}`
	onlyAdd = `msgs := [{role: "system", content: "be careful"}]
for m in input.messages { msgs = append(msgs, m) }
output := {block: false, messages: msgs}`
)

// lostEdits are the routes where such an edit has no way into the body.
// addRefused: those that refuse any other number of messages, as before.
var lostEdits = []struct {
	name, format, path, body string
	role                     string
	index                    float64
	addRefused               bool
}{
	{"ollama generate", "ollama", "/api/generate", `{"system":"s","prompt":"SECRET"}`, "user", 1, false},
	{"ollama completions", "ollama", "/v1/completions", `{"prompt":"SECRET"}`, "user", 0, false},
	{"ollama responses", "ollama", "/v1/responses", `{"input":[{"role":"user","content":"a"},{"role":"assistant","content":"SECRET"}]}`, "assistant", 1, false},
	{"anthropic complete", "anthropic", "/v1/complete", `{"prompt":"SECRET"}`, "user", 0, false},
	{"google embeddings", "google_ai", "/v1beta/models/m:embedContent", `{"content":{"parts":[{"text":"SECRET"}]}}`, "user", 0, false},
	{"google interactions", "google_ai", "/v1beta/interactions", `{"system_instruction":"SECRET","input":"a"}`, "system", 0, false},
	{"openai decisions", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"model":"m","input":"a","questions":[{"type":"noul","instructions":"SECRET?"}]}`, "system", 0, false},
	{"system one", requestFilterFormatSystemOne, "/v1/systemone", `{"model":"m","state":"a","questions":{"q":{"type":"noul","instructions":"SECRET?"}}}`, "system", 0, false},
	{"converse", "bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"SECRET"}]}]}`, "user", 0, true},
	{"hugging face", "huggingface", "/x", `{"inputs":"SECRET"}`, "user", 0, true},
	{"responses", requestFilterFormatOpenAIResponses, "/v1/responses", `{"input":"SECRET"}`, "user", 0, true},
	{"embeddings", requestFilterFormatOpenAIInput, "/v1/embeddings", `{"input":["a","SECRET"]}`, "user", 1, true},
}

func runEdit(t *testing.T, script, mode, format, path, body string) (string, error) {
	t.Helper()
	filter := scriptFilter("hide secrets", script)
	filter.ID, filter.Mode = 42, mode
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/primary"+path, strings.NewReader(body))
	ctx := requestid.WithID(r.Context(), "tyai_0123456789abcdef0123456789abcdef", "")
	llm := &models.LLM{Name: "my llm", Vendor: models.OPENAI, Filters: []*models.Filter{filter}}
	llm.ID = 7
	out, err := New(nil, nil, &Config{}).runRequestFilters(llm, r.WithContext(ctx), []byte(body), format, "m")
	return string(out), err
}

// notAppliedLines are the log lines about an edit that was not applied.
func notAppliedLines(t *testing.T, logs string) (out []map[string]any) {
	t.Helper()
	for _, line := range strings.Split(logs, "\n") {
		var fields map[string]any
		if strings.Contains(line, scriptEditNotApplied) && json.Unmarshal([]byte(line), &fields) == nil {
			out = append(out, fields)
		}
	}
	return out
}

// An edit that can't be written into the request refuses it, rather than
// sending the text the script took out. One log line lets the script's owner
// find it; the line and the error hold no text of the request.
func TestScriptEdits_NotAppliedRefuses(t *testing.T) {
	for _, tc := range lostEdits {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			out, err := runEdit(t, redactAndAdd, "", tc.format, tc.path, tc.body)
			require.Error(t, err)
			assert.Empty(t, out)
			pb := policyBlockOf(err)
			require.NotNil(t, pb)
			assert.Equal(t, scriptEditNotApplied, pb.Code)
			assert.Contains(t, err.Error(), "hide secrets")
			assert.Contains(t, err.Error(), "tyai_0123456789abcdef0123456789abcdef")
			assert.NotContains(t, err.Error(), "SECRET")

			lines := notAppliedLines(t, logs.String())
			require.Len(t, lines, 1, logs.String())
			line := lines[0]
			assert.NotContains(t, logs.String(), "SECRET")
			assert.NotContains(t, logs.String(), "[R]")
			for k, want := range map[string]any{
				"level": "warn", "filter_name": "hide secrets", "filter_id": 42.0, "llm": "my llm", "llm_id": 7.0, "app_id": 0.0,
				"request_id": "tyai_0123456789abcdef0123456789abcdef", "format": tc.format, "path": "/llm/rest/primary" + tc.path,
				"reason": scriptEditNotApplied, "message_index": tc.index, "message_role": tc.role, "request_sent": false,
			} {
				assert.Equal(t, want, line[k], k)
			}
			assert.Equal(t, line["messages_shown"].(float64)+1, line["messages_returned"])
		})
	}
}

// In log-only mode the request goes on, and the same line says so.
func TestScriptEdits_NotAppliedLogOnly(t *testing.T) {
	for _, tc := range lostEdits {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			out, err := runEdit(t, redactAndAdd, models.FilterModeLogOnly, tc.format, tc.path, tc.body)
			require.NoError(t, err)
			assert.Equal(t, tc.body, out)
			lines := notAppliedLines(t, logs.String())
			require.Len(t, lines, 1, logs.String())
			assert.Equal(t, true, lines[0]["request_sent"])
			assert.Equal(t, tc.role, lines[0]["message_role"])
			assert.NotContains(t, logs.String(), "SECRET")
		})
	}
}

// A script that only adds messages is treated as before.
func TestScriptEdits_OnlyAdded(t *testing.T) {
	for _, tc := range lostEdits {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			out, err := runEdit(t, onlyAdd, "", tc.format, tc.path, tc.body)
			if tc.addRefused {
				require.Error(t, err)
				lines := notAppliedLines(t, logs.String())
				require.Len(t, lines, 1)
				assert.NotContains(t, lines[0], "message_index")
				return
			}
			require.NoError(t, err)
			assert.JSONEq(t, tc.body, out)
			assert.Empty(t, notAppliedLines(t, logs.String()))
		})
	}
}

// Edits that have a way into the body are not refused.
func TestScriptEdits_Applied(t *testing.T) {
	const redact = `text := import("text")
msgs := []
for m in input.messages { msgs = append(msgs, {role: m.role, content: text.replace(m.content, "SECRET", "[R]", -1)}) }
output := {block: false, messages: msgs}`
	const dropLast = `output := {block: false, messages: input.messages[:len(input.messages)-1]}`
	for _, tc := range lostEdits {
		out, err := runEdit(t, redact, "", tc.format, tc.path, tc.body)
		require.NoError(t, err, tc.name)
		assert.JSONEq(t, strings.ReplaceAll(tc.body, "SECRET", "[R]"), out, tc.name)
	}
	for _, body := range []string{
		`{"messages":[{"role":"user","content":"hi"},{"role":"user","content":"SECRET"}]}`,
		`{"messages":[{"role":"user","content":"SECRET"},{"role":"user","content":"SECRET"}]}`,
	} {
		out, err := runEdit(t, dropLast, "", "openai", "/v1/chat/completions", body)
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(out, `"role"`), out)
	}
}

// A payload that is used in place of the messages is no lost edit.
func TestScriptEdits_PayloadUsed(t *testing.T) {
	script := redactAndAdd[:len(redactAndAdd)-1] + `, payload: text.replace(input.raw_input, "SECRET", "[P]", -1)}`
	for _, mode := range []string{"", models.FilterModeLogOnly} {
		logs := captureLogs(t)
		out, err := runEdit(t, script, mode, "ollama", "/api/generate", `{"prompt":"SECRET"}`)
		require.NoError(t, err)
		if mode == "" {
			assert.JSONEq(t, `{"prompt":"[P]"}`, out)
		}
		assert.Empty(t, notAppliedLines(t, logs.String()))
	}
}

// Administrators find the refusal among the compliance events, under the same
// reason, and a log-only filter's as what it would have done.
func TestScriptEdits_ComplianceEvent(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveStatus(http.StatusOK), serveStatus(500), func(primary, _ *models.LLM) {
		primary.Vendor = models.OLLAMA
		primary.Failover = models.LLMFailover{}
	})
	const path, body = "/llm/call/primary/api/generate", `{"model":"m","prompt":"my SECRET","stream":false}`
	event := func() (ev models.ComplianceEvent, meta map[string]any) {
		require.Eventually(t, func() bool {
			h.complianceEvents()
			return h.db.Where("metadata LIKE ?", "%"+scriptEditNotApplied+"%").First(&ev).Error == nil
		}, 10*time.Second, 10*time.Millisecond)
		require.NoError(t, json.Unmarshal([]byte(ev.Metadata), &meta))
		assert.NotContains(t, ev.Metadata+ev.Description, "SECRET")
		assert.NotEmpty(t, meta["request_id"])
		return ev, meta
	}

	h.setFilters(scriptFilter("hide", redactAndAdd))
	resp, out := h.post(path, body)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, string(out), scriptEditNotApplied)
	assert.NotContains(t, string(out), "SECRET")
	assert.Empty(t, h.primaryVendor.calls())
	ev, meta := event()
	assert.Equal(t, scripting.FilterErrorEvent, ev.EventType)
	assert.Equal(t, "hide", ev.FilterName)
	assert.Equal(t, true, meta["blocked"])

	h.setFilters(logOnly(scriptFilter("hide", redactAndAdd)))
	resp, _ = h.post(path, body)
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	require.Len(t, h.primaryVendor.calls(), 1)
	assert.Equal(t, body, string(h.primaryVendor.calls()[0].Body))
	_, meta = event()
	assert.Equal(t, true, meta[scripting.LogOnlyKey])
	assert.Equal(t, "block", meta[scripting.WouldBeActionKey])
}

// Characters that encoding/json escapes, or can't keep, don't hide a lost
// edit: each route's text, and System One values that are shown as JSON.
func TestScriptEdits_NotAppliedWhateverTheText(t *testing.T) {
	const noUser = `output := {block: false, messages: [{role: "system", content: "i"}, {role: "system", content: "b"}]}`
	type edit struct{ name, format, path, body, script string }
	var edits []edit
	for _, tc := range lostEdits {
		edits = append(edits, edit{tc.name, tc.format, tc.path, tc.body, redactAndAdd})
	}
	one := func(name, body, script string) {
		edits = append(edits, edit{"system one " + name, requestFilterFormatSystemOne, "/v1/systemone", body, script})
	}
	one("object instructions", `{"model":"m","state":"a","questions":{"q":{"type":"noul","instructions":{"rule": "SECRET","n":1.50}}}}`, redactAndAdd)
	one("list instructions", `{"model":"m","state":"a","questions":{"q":{"type":"noul","instructions":["SECRET",1e400]}}}`, redactAndAdd)
	one("object state", `{"model":"m","state":{"note": "SECRET","n":1.50},"questions":{"q":{"type":"noul","instructions":"i"}}}`, noUser)
	one("list state", `{"model":"m","state":["SECRET"],"questions":{"q":{"type":"noul","instructions":"i"}}}`, noUser)
	for _, tc := range edits {
		for _, text := range []string{"&", "<", ">", "\u2028", "\u2029", "\xff", `\u0026`, `\u003c`, `\u2028`, `\ud800`, `\/`, `\"`, "\u00e9", "\x7f"} {
			body := strings.ReplaceAll(tc.body, "SECRET", "SECRET "+text+" co")
			_, err := runEdit(t, tc.script, "", tc.format, tc.path, body)
			if pb := policyBlockOf(err); assert.NotNil(t, pb, "%s %q", tc.name, text) {
				assert.Equal(t, scriptEditNotApplied, pb.Code, "%s %q", tc.name, text)
			}
		}
	}
}

// What a script leaves alone in a System One request reaches the vendor as
// the client wrote it.
func TestScriptEdits_SystemOneKeepsWhatIsLeftAlone(t *testing.T) {
	const body = `{"model": "m", "state":"SECRET","questions":{"a/~":{"type":"noul", "instructions":"SECRET"},"q":{"instructions":{"rule":"a & <b> ` + "\u2028" + ` \u0026","n":1.50},"type":"noul"}},"extra":"<&>"}`
	out, err := runEdit(t, `text := import("text")
msgs := []
for m in input.messages { msgs = append(msgs, {role: m.role, content: text.replace(m.content, "SECRET", "[R]", -1)}) }
output := {block: false, messages: msgs}`, "", requestFilterFormatSystemOne, "/v1/systemone", body)
	require.NoError(t, err)
	assert.Equal(t, strings.ReplaceAll(body, "SECRET", "[R]"), out)
}

// What a log-only filter says it would have done is what an enforcing one
// does: nothing when the request would go out as it came.
func TestScriptEdits_LogOnlySaysWhatEnforcingDoes(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveStatus(http.StatusOK), serveStatus(500), func(primary, _ *models.LLM) {
		primary.Vendor = models.OLLAMA
		primary.Failover = models.LLMFailover{}
	})
	const generate, chat = `{"model":"m","prompt":"my SECRET","stream":false}`, `{"model":"m","messages":[{"role":"user","content":"my SECRET"}],"stream":false}`
	for name, tc := range map[string]struct {
		path, body, script string
		rewrites           bool
	}{
		"added message is ignored":         {"/api/generate", generate, onlyAdd, false},
		"added message is sent":            {"/api/chat", chat, onlyAdd, true},
		"payload beside the same messages": {"/api/chat", chat, `output := {block: false, messages: input.messages, payload: "{\"model\":\"m\",\"messages\":[],\"stream\":false}"}`, true},
		"nothing changed":                  {"/api/chat", chat, `output := {block: false, messages: input.messages, payload: input.raw_input}`, false},
	} {
		sent := func(f *models.Filter) string {
			h.setFilters(f)
			before := len(h.primaryVendor.calls())
			resp, out := h.post("/llm/call/primary"+tc.path, tc.body)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", name, out)
			require.Len(t, h.primaryVendor.calls(), before+1)
			return string(h.primaryVendor.calls()[before].Body)
		}
		assert.Equal(t, tc.rewrites, sent(scriptFilter("hide", tc.script)) != tc.body, name)

		h.complianceEvents()
		require.NoError(t, h.db.Where("event_type = ?", scripting.LogOnlyEvent).Delete(&models.ComplianceEvent{}).Error)
		assert.Equal(t, tc.body, sent(logOnly(scriptFilter("hide", tc.script))), name)
		h.complianceEvents()
		var n int64
		require.NoError(t, h.db.Model(&models.ComplianceEvent{}).Where("event_type = ?", scripting.LogOnlyEvent).Count(&n).Error)
		assert.Equal(t, tc.rewrites, n == 1, "%s: %d events", name, n)
	}
}

// A decision request has one evidence. A user message that a script only added
// is ignored; beside an evidence that changed too, nothing tells which one is
// the evidence, and the request is refused.
func TestScriptEdits_AddedMessageIsNoEvidence(t *testing.T) {
	const (
		add = `msgs := []
for m in input.messages { msgs = append(msgs, m) }
msgs = append(msgs, {role: "user", content: "ADDED"})
output := {block: false, messages: msgs}`
		addFirst = `msgs := [{role: "user", content: "ADDED"}]
for m in input.messages { msgs = append(msgs, m) }
output := {block: false, messages: msgs}`
		redact = `text := import("text")
msgs := []
for m in input.messages { msgs = append(msgs, {role: m.role, content: text.replace(m.content, "SECRET", "[R]", -1)}) }
`
		redactAdd = redact + `msgs = append(msgs, {role: "user", content: "ADDED"})
output := {block: false, messages: msgs}`
		redactAddFirst = redact + `msgs = append([{role: "human", content: "ADDED"}], msgs...)
output := {block: false, messages: msgs}`
		replace = `output := {block: false, messages: [input.messages[0], {role: "user", content: "[R]"}]}`
	)
	for _, tc := range []struct{ name, format, path, evidence, noEvidence, instructions string }{
		{"decisions", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"model":"m","input":"my SECRET","questions":[{"type":"noul","instructions":"i"}]}`,
			`{"model":"m","questions":[{"type":"noul","instructions":"i"}]}`, `{"model":"m","input":"a","questions":[{"type":"noul","instructions":"SECRET?"}]}`},
		{"decisions, message", requestFilterFormatOpenAIDecisions, "/v1/decisions", `{"model":"m","input":[{"role":"user","content":[{"type":"input_text","text":"my SECRET"}]}],"questions":[{"type":"noul","instructions":"i"}]}`,
			`{"model":"m","input":[{"role":"user","content":[{"type":"input_image","image_url":"data:x"}]}],"questions":[{"type":"noul","instructions":"i"}]}`, `{"model":"m","input":[{"role":"user","content":"a"}],"questions":[{"type":"noul","instructions":"SECRET?"}]}`},
		{"system one", requestFilterFormatSystemOne, "/v1/systemone", `{"model":"m","state":"my SECRET","questions":{"q":{"type":"noul","instructions":"i"}}}`,
			`{"model":"m","questions":{"q":{"type":"noul","instructions":"i"}}}`, `{"model":"m","state":"a","questions":{"q":{"type":"noul","instructions":"SECRET?"}}}`},
		{"system one, object", requestFilterFormatSystemOne, "/v1/systemone", `{"model":"m","state":{"note":"my SECRET"},"questions":{"q":{"type":"noul","instructions":"i"}}}`,
			`{"model":"m","state":null,"questions":{"q":{"type":"noul","instructions":"i"}}}`, `{"model":"m","state":{"a":1},"questions":{"q":{"type":"noul","instructions":"SECRET?"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, script := range map[string]string{"after": add, "before": addFirst} {
				for _, body := range []string{tc.evidence, tc.noEvidence} {
					logs := captureLogs(t)
					out, err := runEdit(t, script, "", tc.format, tc.path, body)
					require.NoError(t, err, "%s: %s", name, body)
					assert.JSONEq(t, body, out, name)
					assert.Empty(t, notAppliedLines(t, logs.String()))
				}
			}
			for name, script := range map[string]string{"after": redactAdd, "before": redactAddFirst} {
				_, err := runEdit(t, script, "", tc.format, tc.path, tc.evidence)
				pb := policyBlockOf(err)
				require.NotNil(t, pb, name)
				assert.Equal(t, scriptEditNotApplied, pb.Code, name)

				logs := captureLogs(t)
				out, err := runEdit(t, script, models.FilterModeLogOnly, tc.format, tc.path, tc.evidence)
				require.NoError(t, err, name)
				assert.Equal(t, tc.evidence, out, name)
				lines := notAppliedLines(t, logs.String())
				require.Len(t, lines, 1, name)
				assert.Equal(t, "user", lines[0]["message_role"])
				assert.Equal(t, 1.0, lines[0]["message_index"])
				assert.NotContains(t, logs.String(), "SECRET")

				out, err = runEdit(t, script, "", tc.format, tc.path, tc.instructions)
				require.NoError(t, err, name)
				assert.JSONEq(t, strings.ReplaceAll(tc.instructions, "SECRET", "[R]"), out, "%s: the evidence is as it was", name)
			}
			out, err := runEdit(t, replace, "", tc.format, tc.path, tc.evidence)
			require.NoError(t, err)
			assert.Contains(t, out, "[R]", "one user message is the evidence")
			assert.NotContains(t, out, "SECRET")
		})
	}
}

// A request over maxPathBytes is refused for script filters, like one that
// repeats a key. A log-only filter lets it through.
func TestScriptFilters_MaxPathBytes(t *testing.T) {
	body := []byte(`{"messages":[{"role":"user","content":"a"}],"x":{"` + strings.Repeat("x", 100_000) + `":{` + members(1000) + `}}}`)
	filter := scriptFilter("f", `output := {block: false}`)
	llm := &models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{filter}}
	run := func() ([]byte, error) {
		r := httptest.NewRequest("POST", "/llm/rest/primary/v1/chat/completions", nil)
		return New(nil, nil, &Config{}).runRequestFilters(llm, r, body, "openai", "m")
	}
	_, err := run()
	require.ErrorContains(t, err, "could not be read for screening")
	assert.Less(t, len(err.Error()), 200, "the names are not in the error")

	filter.Mode = models.FilterModeLogOnly
	out, err := run()
	require.NoError(t, err)
	assert.Equal(t, body, out)
}

// A key in another letter case than the vendor documents may be read by the
// vendor and not by a script, so the request is refused, as by a guardrail.
// With log-only filters alone it is sent, and recorded as not screened.
func TestScriptFilters_KeyInAnotherLetterCase(t *testing.T) {
	const script = `output := {block: false, payload: "", message: ""}`
	for _, tc := range [][3]string{
		{"bedrock", "/model/m/converse", `{"messages":[{"role":"user","Content":"SECRET"}]}`},
		{"bedrock", "/model/m/converse", `{"messages":[{"role":"user","content":[{"text":"a"}]}],"Messages":[{"content":[{"text":"SECRET"}]}]}`},
		{"huggingface", "/x", `{"messages":[{"role":"user","Content":"SECRET"}]}`},
		{"huggingface", "/x", `{"messages":[{"role":"user","Role":"tool","content":"SECRET"}]}`},
		{"ollama", "/v1/responses", `{"input":[{"role":"user","Content":"SECRET"}]}`},
		{"ollama", "/v1/responses", `{"Instructions":"SECRET","input":[{"role":"user","content":"a"}]}`},
		{"ollama", "/v1/messages", `{"System":"SECRET","messages":[{"role":"user","content":"a"}]}`},
	} {
		_, err := runEdit(t, script, "", tc[0], tc[1], tc[2])
		if assert.Error(t, err, tc[2]) {
			assert.ErrorContains(t, err, "letter case")
			assert.NotContains(t, err.Error(), "SECRET")
		}
		out, err := runEdit(t, script, models.FilterModeLogOnly, tc[0], tc[1], tc[2])
		assert.NoError(t, err, tc[2])
		assert.Equal(t, tc[2], out)
	}
}

// A script that rewrites every system message changes prompt text only: not
// the type of a cache point or a part, nor a role.
func TestScriptFilters_RewritesOnlyPromptText(t *testing.T) {
	const script = `
modified := []
for msg in input.messages {
    text := msg.content
    if msg.role == "system" { text = "[P] " + text }
    modified = append(modified, {role: msg.role, content: text})
}
output := {block: false, messages: modified, message: ""}`
	const converse, invoke, claude, gemini = "/model/m/converse", "/model/m/invoke", "/v1/messages", "/v1beta/models/m:generateContent"
	for _, tc := range []struct{ format, path, body, want string }{
		{"bedrock", converse, `{"system":[{"text":"hi"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"text":"a"}]}]}`, `{"system":[{"text":"[P] hi"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"text":"a"}]}]}`},
		{"bedrock", converse, `{"system":[{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"text":"a"}]}]}`, ""},
		{"bedrock", converse, `{"system":[{"text":""},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"text":"a"}]}]}`, ""},
		{"bedrock", converse, `{"system":[{"text":"hi"},{"cachePoint":{"type":"default"}}],"messages":[]}`, `{"system":[{"text":"[P] hi"},{"cachePoint":{"type":"default"}}],"messages":[]}`},
		{"bedrock", converse, `{"system":[{"text":"hi"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":"a"}]}`, `{"system":[{"text":"[P] hi"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":"a"}]}`},
		{"bedrock", invoke, `{"system":[{"text":"hi"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"type":"text","text":"a"}]}]}`, `{"system":[{"text":"[P] hi"},{"cachePoint":{"type":"default"}}],"messages":[{"role":"user","content":[{"type":"text","text":"a"}]}]}`},
		{"bedrock", invoke, `{"anthropic_version":"bedrock-2023-05-31","system":[{"type":"text","text":"","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"a"}]}`, ""},
		{"anthropic", claude, `{"system":[{"type":"text","text":""}],"messages":[{"role":"user","content":"a"}]}`, ""},
		{"anthropic", claude, `{"system":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"a"}]}`, `{"system":[{"type":"text","text":"[P] hi","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"a"}]}`},
		{"openai", "/v1/chat/completions", `{"system":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"a"}]}`, `{"system":[{"type":"text","text":"[P] hi","cache_control":{"type":"ephemeral"}}],"messages":[{"role":"user","content":"a"}]}`},
		{"google_ai", gemini, `{"systemInstruction":{"role":"user","parts":[{"text":""}]},"contents":[{"role":"user","parts":[{"text":"a"}]}]}`, ""},
		{"google_ai", gemini, `{"system_instruction":{"role":"user","parts":[{"text":""}]},"contents":[{"role":"user","parts":[{"text":"a"}]}]}`, ""},
	} {
		if tc.want == "" {
			tc.want = tc.body
		}
		out, err := runEdit(t, script, "", tc.format, tc.path, tc.body)
		if assert.NoError(t, err, tc.body) {
			assert.Equal(t, tc.want, out)
		}
	}
}
