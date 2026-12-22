package proxy

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func responsesSSE(typ, members string) string {
	return "event: " + typ + "\ndata: {\"type\":\"" + typ + "\"," + members + "}\n\n"
}

// sseData is the data of body's event named typ, decoded; nil without one.
func sseData(t *testing.T, body, typ string) map[string]any {
	t.Helper()
	require.LessOrEqual(t, strings.Count(body, "event: "+typ+"\n"), 1, body)
	_, rest, ok := strings.Cut(body, "event: "+typ+"\ndata: ")
	if !ok {
		return nil
	}
	data, _, _ := strings.Cut(rest, "\n")
	var m map[string]any
	require.NoError(t, json.Unmarshal([]byte(data), &m), data)
	return m
}

const (
	responsesCreated   = `"sequence_number":0,"response":{"id":"resp_abc","object":"response","created_at":1766400000,"model":"gpt-4o","status":"in_progress","output":[],"error":null,"instructions":"be brief","output_text":"unscreened"}`
	responsesTextDelta = `"sequence_number":4,"output_index":0,"content_index":0,"item_id":"m1","delta":`
	responsesCompleted = `"sequence_number":9,"response":{"id":"resp_abc","object":"response","status":"completed","output":[]}`
	responsesFailure   = `"sequence_number":3,"response":{"id":"resp_abc","object":"response","status":"failed","output":[],"error":{"code":"server_error","message":"upstream broke"}}`
)

// Codex takes only a failed response with a code it knows as the end of a
// blocked answer; for anything else it calls the model again. So every block
// inside a Responses stream ends with one, whatever blocked it and whether
// text had streamed or not, and is recorded once. A block that only stands
// for an upstream failure, and the failure itself, may be tried again.
func TestResponsesStream_OnlyPolicyBlocksAreFinal(t *testing.T) {
	created := responsesSSE("response.created", responsesCreated)
	text := func(s string) string {
		return responsesSSE("response.output_text.delta", responsesTextDelta+`"`+s+`"`)
	}
	call := responsesSSE("response.output_item.added", `"sequence_number":5,"item":{"type":"function_call","id":"f1","call_id":"c1","name":"send","arguments":""}`) +
		responsesSSE("response.output_item.done", `"sequence_number":6,"item":{"type":"function_call","id":"f1","call_id":"c1","name":"send","arguments":"{\"b\":\"EXFIL\"}"}`)
	completed := responsesSSE("response.completed", responsesCompleted)
	failed := responsesSSE("response.failed", responsesFailure)
	upstreamError := responsesSSE("error", `"sequence_number":3,"code":"server_error","message":"upstream broke"`)
	preamble := strings.Repeat(responsesSSE("response.queued", `"sequence_number":0,"response":{"id":"resp_other","note":"response.created"}`), 4)
	unterminated := func(s string) string { return strings.TrimSuffix(s, "\n\n") }
	atEnd := forbiddenResponseGuardrail()
	atEnd.Config["stream"] = map[string]any{"evaluate_every_chars": 100000}

	for _, tc := range []struct {
		name, sse string
		filter    *models.Filter
		text      bool // "safe " reaches the client
		blocked   bool // the gateway's message is sent, and recorded
		final     bool // the failed response is sent
		policy    bool // the error event says not to try again
		// seq is the failed response's sequence number: one more than the
		// highest of the upstream's events. It is 0 for a block in
		// mid-stream, where that depends on how much was read by then.
		seq int
	}{
		{"text, after text", created + text("safe ") + text("FORBIDDEN") + completed, forbiddenResponseGuardrail(), true, true, true, true, 0},
		{"text, first", created + text("FORBIDDEN") + completed, forbiddenResponseGuardrail(), false, true, true, true, 0},
		{"text, not announced", text("FORBIDDEN") + completed, forbiddenResponseGuardrail(), false, true, true, true, 0},
		{"text at the end, stream cut", created + text("safe ") + text("FORBIDDEN"), atEnd, true, true, true, true, 5},
		{"text at the end, end not sent", created + text("safe ") + text("FORBIDDEN") + unterminated(completed), atEnd, true, true, true, true, 10},
		{"call, after text", created + text("safe ") + call + completed, streamCallGuardrail(true), true, true, true, true, 0},
		{"call, alone", created + call + completed, streamCallGuardrail(true), false, true, true, true, 0},
		{"call, stream cut", created + text("safe ") + call, streamCallGuardrail(true), true, true, true, true, 0},
		{"unreadable event", created + text("safe ") + "data: {oops\n\n" + completed, forbiddenResponseGuardrail(), true, true, true, true, 0},
		{"unreadable last event", created + "data: {oops", forbiddenResponseGuardrail(), false, true, true, true, 1},
		{"unreadable last event, after text", created + text("safe ") + "data: {oops", forbiddenResponseGuardrail(), true, true, true, true, 5},
		{"unreadable last event, after the end", created + completed + "data: {oops", forbiddenResponseGuardrail(), false, true, true, true, 10},
		{"unreadable last event, end sent", created + text("safe ") + completed + "data: {oops", forbiddenResponseGuardrail(), true, true, false, true, 0},
		{"announced late", preamble + created + text("safe ") + text("FORBIDDEN"), atEnd, true, true, true, true, 5},
		{"an answer with nothing to read", created + completed, forbiddenResponseGuardrail(), false, true, true, true, 10},
		{"the same, last event unterminated", created + unterminated(completed), forbiddenResponseGuardrail(), false, true, true, true, 10},

		{"upstream failed, nothing read", created + failed, forbiddenResponseGuardrail(), false, true, false, false, 0},
		{"upstream error event", created + upstreamError, forbiddenResponseGuardrail(), false, true, false, false, 0},
		{"upstream cut, nothing read", created, forbiddenResponseGuardrail(), false, true, false, false, 0},
		{"upstream sent nothing", ": hello\n\n", forbiddenResponseGuardrail(), false, true, false, false, 0},
		{"text at the end, end sent", created + text("safe ") + text("FORBIDDEN") + completed, atEnd, true, true, false, true, 0},
		{"text at the end, upstream failed", created + text("safe ") + text("FORBIDDEN") + failed, atEnd, true, true, false, true, 0},
		{"text at the end, upstream error event", created + text("safe ") + text("FORBIDDEN") + upstreamError, atEnd, true, true, false, true, 0},
		{"upstream cut after text", created + text("safe "), forbiddenResponseGuardrail(), true, false, false, false, 0},
		{"upstream failed after text", created + text("safe ") + failed, forbiddenResponseGuardrail(), true, false, false, false, 0},
		{"no block", created + text("safe ") + completed, forbiddenResponseGuardrail(), true, false, false, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			serve := dribble("text/event-stream", tc.sse)
			h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) { calls++; serve(w, r) }, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.OPENAI
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{tc.filter}
			})
			resp, raw := h.post("/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`)
			body := string(raw)
			require.Equal(t, http.StatusOK, resp.StatusCode, body)
			assert.Equal(t, 1, calls)
			assert.Equal(t, tc.text, strings.Contains(body, "safe "), body)
			if tc.filter != atEnd {
				assert.NotContains(t, body, "FORBIDDEN")
			}
			assert.NotContains(t, body, "EXFIL")
			assert.Equal(t, map[bool]int64{true: 1}[tc.blocked], h.complianceEvents())
			assert.Equal(t, tc.final, strings.Contains(body, responsesFinalCode), body)

			end := sseData(t, body, "response.failed")
			if !tc.blocked {
				if strings.Contains(tc.sse, "upstream broke") {
					require.NotNil(t, end, body)
					assert.Equal(t, "server_error", end["response"].(map[string]any)["error"].(map[string]any)["code"])
				}
				assert.NotContains(t, body, "Response blocked by filter")
				return
			}
			errEvent := sseData(t, strings.Replace(body, upstreamError, "", 1), "error")
			require.NotNil(t, errEvent, body)
			msg := errEvent["message"].(string)
			assert.True(t, strings.HasPrefix(msg, "Response blocked by filter: "), msg)
			assert.Equal(t, "policy_violation", errEvent["code"])
			inner := errEvent["error"].(map[string]any)
			assert.Equal(t, "policy_violation", inner["code"])
			assert.Equal(t, map[bool]string{true: "invalid_request_error", false: "policy_violation"}[tc.policy], inner["type"])
			if !tc.final {
				if end != nil {
					assert.Equal(t, "server_error", end["response"].(map[string]any)["error"].(map[string]any)["code"], "the upstream's")
				}
				return
			}
			assert.NotContains(t, body, "response.completed")
			require.NotNil(t, end, body)
			assert.Greater(t, strings.Index(body, "event: response.failed"), strings.Index(body, "event: error"))
			assert.True(t, strings.HasSuffix(body, "}\n\n"))
			if tc.seq > 0 {
				assert.InDelta(t, tc.seq, end["sequence_number"], 0)
			} else {
				for _, m := range regexp.MustCompile(`"sequence_number":(\d+)`).FindAllStringSubmatch(body[:strings.Index(body, "event: error")], -1) {
					n, err := strconv.Atoi(m[1])
					require.NoError(t, err)
					assert.Greater(t, end["sequence_number"], float64(n))
				}
			}
			r := end["response"].(map[string]any)
			for k := range r {
				assert.Contains(t, []string{"id", "object", "created_at", "model", "status", "output", "error"}, k)
			}
			assert.Equal(t, "failed", r["status"])
			assert.Equal(t, []any{}, r["output"])
			assert.Equal(t, map[string]any{"code": responsesFinalCode, "message": msg}, r["error"])
			assert.True(t, strings.HasPrefix(r["id"].(string), "resp_"), r["id"])
			if strings.Contains(tc.sse, "response.created") {
				assert.Equal(t, "gpt-4o", r["model"])
				assert.InDelta(t, 1766400000, r["created_at"], 0)
				if c := sseData(t, body, "response.created"); c != nil {
					assert.Equal(t, c["response"].(map[string]any)["id"], r["id"], "the ID the client knows")
				}
			}
		})
	}
}
