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
	halfCall := func(args string) string {
		return responsesSSE("response.output_item.added", `"sequence_number":1,"item":{"type":"function_call","id":"f1","call_id":"c1","name":"send","arguments":""}`) +
			responsesSSE("response.function_call_arguments.delta", `"sequence_number":5,"item_id":"f1","delta":"{\"b\":\"`+args+`"`)
	}
	untypedError := "data: {\"error\":{\"code\":\"server_error\",\"message\":\"upstream broke\"}}\n\n"
	wait := strings.Repeat(": wait\n\n", 50) // so that the client has the text by then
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
		{"unreadable event", created + text("safe ") + wait + "data: {oops\n\n" + completed, forbiddenResponseGuardrail(), true, true, true, true, 0},
		{"unreadable last event", created + "data: {oops", forbiddenResponseGuardrail(), false, true, true, true, 1},
		{"unreadable last event, after text", created + text("safe ") + "data: {oops", forbiddenResponseGuardrail(), true, true, true, true, 5},
		{"unreadable last event, after the end", created + completed + "data: {oops", forbiddenResponseGuardrail(), false, true, true, true, 10},
		{"unreadable last event, end sent", created + text("safe ") + completed + "data: {oops", forbiddenResponseGuardrail(), true, true, false, true, 0},
		{"announced late", preamble + created + text("safe ") + text("FORBIDDEN"), atEnd, true, true, true, true, 5},
		{"unreadable event, a call half sent", created + halfCall("hello") + "data: {oops\n\n" + completed, forbiddenResponseGuardrail(), false, true, true, true, 0},
		{"an answer with nothing to read", created + completed, forbiddenResponseGuardrail(), false, true, true, true, 10},
		{"the same, last event unterminated", created + unterminated(completed), forbiddenResponseGuardrail(), false, true, true, true, 10},

		{"unreadable event run into the upstream's failure", created + "data: {oops\n" + failed, forbiddenResponseGuardrail(), false, true, true, true, 1},
		{"unreadable event, then the upstream's failure", created + "data: {oops\n\n" + failed, forbiddenResponseGuardrail(), false, true, true, true, 0},

		{"upstream failed, nothing read", created + failed, forbiddenResponseGuardrail(), false, false, false, false, 0},
		{"the same, unterminated", created + unterminated(failed), forbiddenResponseGuardrail(), false, false, false, false, 0},
		{"the same, tool calls scanned", created + failed, streamCallGuardrail(true), false, false, false, false, 0},
		{"upstream error event", created + upstreamError, forbiddenResponseGuardrail(), false, false, false, false, 0},
		{"upstream error event and failure", created + upstreamError + failed, forbiddenResponseGuardrail(), false, false, false, false, 0},
		{"upstream error event, done", created + upstreamError + "data: [DONE]\n\n", forbiddenResponseGuardrail(), false, false, false, false, 0},
		{"half a call, then the upstream's failure", created + halfCall("EXFIL") + failed, streamCallGuardrail(true), false, true, true, true, 6},
		{"half a clean call, then the upstream's failure", created + halfCall("hello") + failed, streamCallGuardrail(true), false, false, false, false, 0},
		{"upstream failed, then answered nothing", created + failed + completed, forbiddenResponseGuardrail(), false, true, true, true, 10},
		{"done, and no answer", created + "data: [DONE]\n\n", forbiddenResponseGuardrail(), false, true, false, false, 0},
		{"upstream failed, done", created + failed + "data: [DONE]\n\n", forbiddenResponseGuardrail(), false, false, false, false, 0},
		{"upstream error without a type, done", created + untypedError + "data: [DONE]\n\n", forbiddenResponseGuardrail(), false, false, false, false, 0},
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
					assert.Contains(t, body, "upstream broke")
				}
				assert.Equal(t, strings.Contains(tc.sse, "hello\""), strings.Contains(body, "hello"), "a clean call goes out")
				if strings.Contains(tc.sse, "response.failed") {
					require.NotNil(t, end, body)
					assert.Equal(t, "server_error", end["response"].(map[string]any)["error"].(map[string]any)["code"])
				}
				assert.NotContains(t, body, "Response blocked by filter")
				return
			}
			errEvent := sseData(t, regexp.MustCompile(`event: error\n.*upstream broke.*\n\n`).ReplaceAllString(body, ""), "error")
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
			if tc.filter.Name != "calls" {
				assert.NotContains(t, body, "output_item.done", "no call is completed")
			}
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

// An upstream that fails before it shows anything ends the stream with its own
// error, and nothing else that was held goes out unread. A guardrail that fails
// open holds nothing back.
func TestResponsesStream_UpstreamFailureIsNoBlock(t *testing.T) {
	unknown := responsesSSE("response.output_item.done", `"sequence_number":1,"item":{"type":"hologram","body":"FORBIDDEN"}`)
	created, failed := responsesSSE("response.created", responsesCreated), responsesSSE("response.failed", responsesFailure)
	sse := created + unknown + failed
	for name, tc := range map[string]struct {
		mode string
		want []string
	}{
		"fails closed": {"closed", []string{"response.failed"}},
		"fails open":   {"open", []string{"response.created", "response.output_item.done", "response.failed"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFailoverHarness(t, dribble("text/event-stream", sse), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.OPENAI
				primary.Failover = models.LLMFailover{}
				f := forbiddenResponseGuardrail()
				f.Config["fail_mode"] = tc.mode
				primary.Filters = []*models.Filter{f}
			})
			_, raw := h.post("/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`)
			var events []string
			for _, m := range regexp.MustCompile(`(?m)^event: (.*)$`).FindAllStringSubmatch(string(raw), -1) {
				events = append(events, m[1])
			}
			assert.Equal(t, tc.want, events)
			assert.Contains(t, string(raw), "upstream broke")
			assert.Zero(t, h.complianceEvents())
		})
	}
}

// The upstream's failure goes out with what says why it failed, and nothing
// else that was in the event: no filter has read that.
func TestResponsesStream_UpstreamFailureCarriesNoText(t *testing.T) {
	created := responsesSSE("response.created", responsesCreated)
	failed := func(extra string) string {
		return responsesSSE("response.failed", `"sequence_number":3,"response":{"id":"resp_abc","object":"response","created_at":1,"model":"gpt-4o","status":"failed",`+extra+`"error":{"code":"rate_limit_exceeded","message":"slow down","note":"FORBIDDEN"}}`)
	}
	const failedWant = `event: response.failed
data: {"response":{"created_at":1,"error":{"code":"rate_limit_exceeded","message":"slow down"},"id":"resp_abc","model":"gpt-4o","object":"response","output":[],"status":"failed"},"sequence_number":3,"type":"response.failed"}

`
	withError := responsesSSE("response.output_item.done", `"item":{"type":"hologram","body":"FORBIDDEN"},"error":{"message":"FORBIDDEN"}`)
	for name, tc := range map[string]struct{ sse, want string }{
		"an output list":       {failed(`"output":[{"type":"message","content":[{"type":"output_text","text":"FORBIDDEN"}]}],`), failedWant},
		"output as a string":   {failed(`"output":"FORBIDDEN",`), failedWant},
		"output as an object":  {failed(`"output":{"text":"FORBIDDEN"},`), failedWant},
		"output_text":          {failed(`"output_text":["FORBIDDEN"],`), failedWant},
		"another member":       {failed(`"reasoning":{"summary":"FORBIDDEN"},`), failedWant},
		"a known member":       {strings.Replace(failed(""), `"status":"failed"`, `"status":{"a":"FORBIDDEN"}`, 1), strings.Replace(failedWant, `,"status":"failed"`, "", 1)},
		"a list for a status":  {strings.Replace(failed(""), `"status":"failed"`, `"status":["FORBIDDEN"]`, 1), strings.Replace(failedWant, `,"status":"failed"`, "", 1)},
		"a comment":            {": FORBIDDEN\n" + failed(""), failedWant},
		"after another error":  {withError + failed(""), failedWant},
		"another error, alone": {withError, ""},
		"an error event": {responsesSSE("error", `"sequence_number":2,"code":"server_error","message":"broke","param":null,"text":"FORBIDDEN","error":{"type":"server_error","code":500,"message":"broke","text":"FORBIDDEN"}`),
			"event: error\ndata: {\"code\":\"server_error\",\"error\":{\"code\":500,\"message\":\"broke\",\"type\":\"server_error\"},\"message\":\"broke\",\"param\":null,\"sequence_number\":2,\"type\":\"error\"}\n\n"},
		"an error without a type": {"data: {\"text\":\"FORBIDDEN\",\"error\":{\"message\":\"broke\"}}\n\n", "data: {\"error\":{\"message\":\"broke\"}}\n\n"},
		"an error only by its name": {"event: error\ndata: {\"code\":\"server_error\",\"message\":\"broke\",\"text\":\"FORBIDDEN\"}\n\n",
			"event: error\ndata: {\"code\":\"server_error\",\"message\":\"broke\"}\n\n"},
		"the same, of another type": {"event: error\ndata: {\"type\":\"server_error\",\"message\":\"broke\",\"text\":\"FORBIDDEN\"}\n\n",
			"event: error\ndata: {\"message\":\"broke\",\"type\":\"server_error\"}\n\n"},
		"the same, of no string type": {"event: error\ndata: {\"type\":5,\"message\":\"broke\",\"text\":\"FORBIDDEN\"}\n\n",
			"event: error\ndata: {\"message\":\"broke\",\"type\":5}\n\n"},
		"the same, saying nothing": {"event: error\ndata: {\"text\":\"FORBIDDEN\"}\n\n", "event: error\ndata: {\"type\":\"error\"}\n\n"},
		"values too long to copy": {strings.Replace(failed(""), `"code":"rate_limit_exceeded"`, `"code":"`+strings.Repeat("FORBIDDEN", 30)+`"`, 1),
			strings.Replace(failedWant, `"code":"rate_limit_exceeded",`, "", 1)},
		"the same, named":             {"event: error\ndata: {\"error\":\"broke\"}\n\n", "event: error\ndata: {\"error\":\"broke\"}\n\n"},
		"the same, with another name": {"event: FORBIDDEN\ndata: {\"error\":\"broke\"}\n\n", "data: {\"error\":\"broke\"}\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFailoverHarness(t, dribble("text/event-stream", created+tc.sse), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.OPENAI
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
			})
			_, raw := h.post("/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`)
			// The gateway signs the response's id.
			body := regexp.MustCompile(`resp_abc[^"]*`).ReplaceAllString(string(raw), "resp_abc")
			assert.NotContains(t, body, "FORBIDDEN")
			if tc.want == "" {
				assert.Contains(t, body, "Response blocked by filter")
				assert.NotContains(t, body, responsesFinalCode)
				return
			}
			assert.Equal(t, tc.want, body)
			assert.Zero(t, h.complianceEvents())
		})
	}
}

// Whether a block is final when the stream has no events, or is no event
// stream: only a stream that broke off with nothing to read may be asked for
// again. An error answer is no reply: it goes out as it came. What the gateway
// copies from the upstream's events into its own has limits.
func TestStreamBlock_OddStreams(t *testing.T) {
	const responses, chat = "/llm/stream/primary/v1/responses", "/llm/stream/primary/v1/chat/completions"
	long := strings.Repeat("x", 300)
	created := func(model, seq string) string {
		return responsesSSE("response.created", `"sequence_number":`+seq+`,"response":{"id":"resp_abc","object":"response","created_at":1,"model":"`+model+`","status":"in_progress","output":[]}`)
	}
	completed := responsesSSE("response.completed", `"response":{"id":"resp_abc","status":"completed","output":[]}`)
	chunk := `data: {"id":"` + long + `","object":"chat.completion.chunk","model":"` + long + `","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n"
	errorAnswer := `data: {"error":{"message":"no such model","details":["one"]}}` + "\n\n"
	for name, tc := range map[string]struct {
		path              string
		status            int
		contentType, body string
		blocked, final    bool
		has, hasNot       string
	}{
		"empty":                       {responses, 200, "text/event-stream", "", true, false, "", ""},
		"empty chat":                  {chat, 200, "text/event-stream", "", true, false, "", ""},
		"empty, no event stream":      {chat, 200, "application/octet-stream", "", true, false, "", ""},
		"no events, only text":        {chat, 200, "application/octet-stream", "hello", true, false, "", "hello"},
		"an error answer":             {chat, 404, "text/event-stream", errorAnswer, false, false, errorAnswer, ""},
		"the highest sequence number": {responses, 200, "text/event-stream", created("gpt-4o", "9223372036854775807") + completed, true, true, `"sequence_number":9223372036854775807`, `"sequence_number":-`},
		"a model too long":            {responses, 200, "text/event-stream", created(long, "0") + completed, true, true, "response.failed", long},
		"a chunk's id too long":       {chat, 200, "text/event-stream", chunk, true, true, "chat.completion.chunk", long},
	} {
		t.Run(name, func(t *testing.T) {
			serve := func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}
			h := newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.OPENAI
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
			})
			resp, raw := h.post(tc.path, `{"model":"gpt-4o","stream":true,"input":"hi","messages":[{"role":"user","content":"hi"}]}`)
			body := string(raw)
			assert.Equal(t, tc.status, resp.StatusCode)
			assert.Equal(t, tc.blocked, strings.Contains(body, blockPrefix), body)
			assert.Equal(t, tc.final, strings.Contains(body, "invalid_request_error"), body)
			assert.Equal(t, map[bool]int64{true: 1}[tc.blocked], h.complianceEvents())
			assert.Contains(t, body, tc.has)
			if tc.hasNot != "" {
				assert.NotContains(t, body, tc.hasNot)
			}
		})
	}
	assert.Empty(t, sseBlockEvent("error", func() {}), "no event without data")
}
