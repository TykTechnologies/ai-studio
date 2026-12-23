package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

const blockPrefix = "Response blocked by filter: "

// blockFormat is a streamed answer in one vendor's format. {T} is where its
// text goes.
type blockFormat struct {
	name        string
	vendor      models.Vendor
	path, body  string
	start, text string
	end, failed string // the answer's end, and the vendor's error instead
	call        string // a tool call half sent
	prompt      int    // the input tokens the vendor reports before the text, if it does
}

func blockFormats() []blockFormat {
	ant := func(typ, members string) string {
		return "event: " + typ + "\ndata: {\"type\":\"" + typ + "\"" + members + "}\n\n"
	}
	chat := func(delta, finish string) string {
		return `data: {"id":"c1","object":"chat.completion.chunk","created":1766400000,"model":"gpt-4o","choices":[{"index":0,"delta":` + delta + `,"finish_reason":` + finish + "}]}\n\n"
	}
	return []blockFormat{
		{
			name: "chat", vendor: models.OPENAI, path: "/llm/stream/primary/v1/chat/completions", body: failoverStreamBody,
			start: chat(`{"role":"assistant","content":""}`, "null"), text: chat(`{"content":"{T}"}`, "null"),
			end:    chat("{}", `"stop"`) + "data: [DONE]\n\n",
			failed: `data: {"error":{"message":"upstream broke","type":"server_error","note":"FORBIDDEN"},"text":"FORBIDDEN"}` + "\n\n",
			call:   chat(`{"tool_calls":[{"index":0,"id":"t1","type":"function","function":{"name":"run","arguments":"{\"cmd\":\"rm\"}"}}]}`, "null"),
		},
		{
			name: "anthropic", vendor: models.ANTHROPIC, path: "/llm/stream/primary/v1/messages",
			body: `{"model":"gpt-4o","max_tokens":9,"stream":true,"messages":[{"role":"user","content":"hi"}]}`,
			start: ant("message_start", `,"message":{"id":"msg_abc","type":"message","role":"assistant","model":"gpt-4o","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":77,"output_tokens":3}}`) +
				ant("content_block_start", `,"index":0,"content_block":{"type":"text","text":""}`),
			text: ant("content_block_delta", `,"index":0,"delta":{"type":"text_delta","text":"{T}"}`),
			end: ant("content_block_stop", `,"index":0`) + ant("message_delta", `,"delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}`) +
				ant("message_stop", ""),
			failed: ant("error", `,"error":{"type":"overloaded_error","message":"upstream broke","note":"FORBIDDEN"},"text":"FORBIDDEN"`),
			call: ant("content_block_stop", `,"index":0`) + ant("content_block_start", `,"index":1,"content_block":{"type":"tool_use","id":"t1","name":"run","input":{}}`) +
				ant("content_block_delta", `,"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"cmd\":\"rm\"}"}`),
			prompt: 77,
		},
		{
			name: "google", vendor: models.GOOGLEAI, path: "/llm/stream/primary/v1beta/models/gpt-4o:streamGenerateContent?alt=sse",
			body:   `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
			start:  `data: {"responseId":"g1","usageMetadata":{"promptTokenCount":77,"totalTokenCount":77},"modelVersion":"gpt-4o"}` + "\n\n",
			text:   `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"{T}"}]},"index":0}],"usageMetadata":{"promptTokenCount":77,"totalTokenCount":77},"modelVersion":"gpt-4o"}` + "\n\n",
			end:    `data: {"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":77,"candidatesTokenCount":5,"totalTokenCount":82}}` + "\n\n",
			failed: `data: {"error":{"code":503,"message":"upstream broke","status":"UNAVAILABLE","details":[{"text":"FORBIDDEN"}]}}` + "\n\n",
			call:   `data: {"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"id":"t1","name":"run","willContinue":true}}]},"index":0}]}` + "\n\n", prompt: 77,
		},
	}
}

// endings of a stream a client got, by what tells them in each format.
func (f blockFormat) ending(t *testing.T, body string) (names []string) {
	t.Helper()
	text := func(v any) string { s, _ := v.(string); return strings.TrimPrefix(s, blockPrefix) }
	for _, ev := range strings.Split(strings.TrimSuffix(body, "\n\n"), "\n\n") {
		_, data := parseSSEFields([]byte(ev))
		if string(data) == "[DONE]" {
			names = append(names, "done")
			continue
		}
		var e struct {
			Type    string
			Message any
			Error   map[string]any
			Delta   struct {
				Text       string
				StopReason string `json:"stop_reason"`
			}
			Choices []struct {
				Delta        struct{ Content string }
				FinishReason string `json:"finish_reason"`
			}
			Candidates []struct {
				Content       struct{ Parts []struct{ Text string } }
				FinishReason  string
				FinishMessage string
			}
		}
		require.NoError(t, json.Unmarshal(data, &e), ev)
		add := func(kind, s string) {
			if strings.HasPrefix(s, blockPrefix) {
				assert.Contains(t, text(s), "blocked by policy")
				s = "BLOCK"
			}
			names = append(names, strings.TrimSpace(kind+" "+strings.TrimSpace(s)))
		}
		message, _ := e.Message.(string)
		switch {
		case message != "":
			add("error", message)
		case e.Error != nil:
			msg, _ := e.Error["message"].(string)
			add("error", msg)
			if typ, _ := e.Error["type"].(string); msg != "upstream broke" && typ != "" {
				names = append(names, typ)
			}
		case e.Type == "content_block_delta":
			add("text", e.Delta.Text)
		case e.Type == "message_delta":
			add("finish", e.Delta.StopReason)
		case e.Type != "":
			add(e.Type, "")
		case len(e.Choices) > 0 && e.Choices[0].FinishReason != "":
			add("finish", e.Choices[0].FinishReason)
		case len(e.Choices) > 0 && e.Choices[0].Delta.Content != "":
			add("text", e.Choices[0].Delta.Content)
		case len(e.Candidates) > 0:
			if s := e.Candidates[0].Content.Parts[0].Text; s != "" {
				add("text", s)
			}
			if fin := e.Candidates[0].FinishReason; fin != "" {
				assert.Equal(t, fin == "SAFETY", strings.HasPrefix(e.Candidates[0].FinishMessage, blockPrefix))
				add("finish", fin)
			}
		}
	}
	return names
}

// pause, in a stream for serveParts, sends the rest once the client has text,
// or with none once the gateway has read the start.
func pause(text string) string { return "\x00" + text + "\x00" }

func serveParts(h *failoverHarness, w http.ResponseWriter, sse string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for i, part := range strings.Split(sse, "\x00") {
		if i%2 == 1 {
			awaitStep(h.t, "passing on "+part, func() bool {
				if part == "" {
					return !h.timingFor("/llm/stream/").landmarks().ProviderFirstByte.IsZero()
				}
				return h.received.has(part)
			})
			continue
		}
		_, _ = w.Write([]byte(part))
		w.(http.Flusher).Flush()
	}
}

// Clients of every format stop at a blocked answer: it ends the way they take
// as the end, with the block message and nothing else added. An
// upstream that failed before any text ends the stream with its own error, and
// one that broke off with a block without such an ending: the client may ask
// again. Either way the model is called once, a block is
// recorded once, and the vendor's token count is the one recorded. A tool call
// half sent is never completed.
func TestStreamBlock_FinalInEveryFormat(t *testing.T) {
	t.Parallel()
	anthropicEnd := []string{"content_block_start", "text BLOCK", "content_block_stop", "finish end_turn", "message_stop", "error BLOCK", "invalid_request_error"}
	want := map[string]map[string][]string{
		"chat": {
			"block, before text":             {"text BLOCK", "error BLOCK", "invalid_request_error", "done"},
			"block, after text":              {"text safe", "error BLOCK", "invalid_request_error", "done"},
			"block, nothing to read":         {"text BLOCK", "error BLOCK", "invalid_request_error", "done"},
			"block, unreadable end":          {"text BLOCK", "error BLOCK", "invalid_request_error", "done"},
			"block, unreadable, then failed": {"text BLOCK", "error BLOCK", "invalid_request_error", "done"},
			"block in a half-sent call":      {"error BLOCK", "invalid_request_error", "done"},
			"block, client has the end":      {"text safe", "text FORBIDDEN", "finish stop", "done", "error BLOCK", "invalid_request_error", "done"},
			"upstream failure, before text":  {"error upstream broke"},
			"the same, then done":            {"error upstream broke", "done"},
			"upstream cut, before text":      {"error BLOCK", "policy_violation", "done"},
			"upstream failure, after text":   {"text safe", "error upstream broke"},
			"upstream cut, after text":       {"text safe"},
		},
		"anthropic": {
			"block, before text":             append([]string{"message_start"}, anthropicEnd...),
			"block, after text":              append([]string{"message_start", "content_block_start", "text safe", "content_block_stop"}, anthropicEnd...),
			"block, nothing to read":         append([]string{"message_start"}, anthropicEnd...),
			"block, unreadable end":          append([]string{"message_start"}, anthropicEnd...),
			"block, unreadable, then failed": append([]string{"message_start"}, anthropicEnd...),
			"block in a half-sent call":      {"message_start", "content_block_start", "content_block_stop", "content_block_start", "text", "error BLOCK", "invalid_request_error"},
			"block, client has the end":      {"message_start", "content_block_start", "text safe", "text FORBIDDEN", "content_block_stop", "finish end_turn", "message_stop", "error BLOCK", "invalid_request_error"},
			"upstream failure, before text":  {"error upstream broke"},
			"upstream cut, before text":      {"error BLOCK", "invalid_request_error"},
			"upstream failure, after text":   {"message_start", "content_block_start", "text safe", "error upstream broke"},
			"upstream cut, after text":       {"message_start", "content_block_start", "text safe"},
		},
		"google": {
			"block, before text":             {"error BLOCK", "text BLOCK", "finish SAFETY"},
			"block, after text":              {"text safe", "error BLOCK", "text BLOCK", "finish SAFETY"},
			"block, nothing to read":         {"error BLOCK", "text BLOCK", "finish SAFETY"},
			"block, unreadable end":          {"error BLOCK", "text BLOCK", "finish SAFETY"},
			"block, unreadable, then failed": {"error BLOCK", "text BLOCK", "finish SAFETY"},
			"block in a half-sent call":      {"error BLOCK"},
			"block, client has the end":      {"text safe", "text FORBIDDEN", "finish STOP", "error BLOCK"},
			"upstream failure, before text":  {"error upstream broke"},
			"the same, then done":            {"error upstream broke", "done"},
			"upstream cut, before text":      {"error BLOCK"},
			"upstream failure, after text":   {"text safe", "error upstream broke"},
			"upstream cut, after text":       {"text safe"},
		},
	}
	// An error by its SSE name only, as some vendors send it.
	const namedError = "event: error\ndata: {\"code\":\"server_error\",\"message\":\"upstream broke\",\"text\":\"FORBIDDEN\"}\n\n"
	for _, f := range blockFormats() {
		text := func(s string) string { return strings.ReplaceAll(f.text, "{T}", s) }
		atEnd := forbiddenResponseGuardrail()
		atEnd.Config["stream"] = map[string]any{"evaluate_every_chars": 100000}
		for name, tc := range map[string]struct {
			sse     string
			filter  *models.Filter
			blocked bool
		}{
			"block, before text":             {f.start + text("FORBIDDEN") + f.end, forbiddenResponseGuardrail(), true},
			"block, after text":              {f.start + text("safe ") + pause("safe ") + text("FORBIDDEN") + f.end, forbiddenResponseGuardrail(), true},
			"block, nothing to read":         {f.start + f.end, forbiddenResponseGuardrail(), true},
			"block in a half-sent call":      {f.start + f.call + pause(`"run"`) + "data: {oops\n\n" + f.end, forbiddenResponseGuardrail(), true},
			"block, client has the end":      {f.start + text("safe ") + text("FORBIDDEN") + f.end, atEnd, true},
			"block, unreadable end":          {f.start + "data: {oops", forbiddenResponseGuardrail(), true},
			"block, unreadable, then failed": {f.start + "data: {oops\n" + f.failed, forbiddenResponseGuardrail(), true},
			"upstream failure, before text":  {f.start + f.failed, forbiddenResponseGuardrail(), false},
			"the same, then done":            {f.start + f.failed + "data: [DONE]\n\n", forbiddenResponseGuardrail(), false},
			"named error, before text":       {f.start + namedError, forbiddenResponseGuardrail(), false},
			"named error, after text":        {f.start + text("safe ") + namedError, forbiddenResponseGuardrail(), false},
			"upstream cut, before text":      {f.start, forbiddenResponseGuardrail(), true},
			"upstream failure, after text":   {f.start + text("safe ") + f.failed, forbiddenResponseGuardrail(), false},
			"upstream cut, after text":       {f.start + text("safe "), forbiddenResponseGuardrail(), false},
		} {
			if strings.HasPrefix(name, "named error") {
				want[f.name][name] = slices.Clone(want[f.name][strings.Replace(name, "named error", "upstream failure", 1)])
			}
			if want[f.name][name] == nil {
				continue // Anthropic has no [DONE]
			}
			t.Run(f.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				calls := 0
				var h *failoverHarness
				h = newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) { calls++; serveParts(h, w, tc.sse) }, serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = f.vendor
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{tc.filter}
				})
				resp, raw := h.post(f.path, f.body)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(raw))
				assert.Equal(t, want[f.name][name], f.ending(t, string(raw)), string(raw))
				assert.Equal(t, 1, calls)

				if name != "block, client has the end" {
					assert.NotContains(t, string(raw), "FORBIDDEN")
				}
				if strings.HasPrefix(name, "the same") && f.name == "google" {
					assert.Contains(t, string(raw), `"code":503`)
					assert.Contains(t, string(raw), `"status":"UNAVAILABLE"`)
				}

				assert.Equal(t, map[bool]int64{true: 1}[tc.blocked], h.complianceEvents())
				var recs []models.LLMChatRecord
				require.Eventually(t, func() bool { return h.db.Find(&recs).Error == nil && len(recs) > 0 }, 10*time.Second, 10*time.Millisecond)
				require.Len(t, recs, 1)
				// (Counted by estimate as before this ending existed: a stream with
				// an event that is not JSON, a Gemini stream that ends in an error.)
				estimated := strings.Contains(tc.sse, "{oops") || f.name == "google" && strings.Contains(tc.sse, "upstream broke")
				if f.prompt > 0 && !estimated {
					assert.Equal(t, f.prompt, recs[0].PromptTokens)
				}
			})
		}
	}
}

// An upstream's failure goes out as built anew also after text and after a
// clean tool call that was held, in every format: its error, and nothing no
// filter has read.
func TestStreamFailure_CarriesNoTextInAnyFormat(t *testing.T) {
	t.Parallel()
	google := func(parts string) string {
		return `{"candidates":[{"content":{"role":"model","parts":[` + parts + `]},"index":0}]}`
	}
	const googleFailed = `{"error":{"code":503,"message":"upstream broke","status":"UNAVAILABLE","details":["FORBIDDEN"]},"note":"FORBIDDEN"}`
	const googleWant = `{"error":{"code":503,"message":"upstream broke","status":"UNAVAILABLE"}}`
	type stream struct {
		name, contentType, path, body string
		vendor                        models.Vendor
		text, call, failed, want      string
		join                          func(...string) string // events to a body
	}
	concat := func(events ...string) string { return strings.Join(events, "") }
	sse := "text/event-stream"
	var streams []stream
	for _, f := range blockFormats() {
		s := stream{name: f.name, contentType: sse, path: f.path, body: f.body, vendor: f.vendor, text: f.start + strings.ReplaceAll(f.text, "{T}", "safe "), failed: f.failed, join: concat}
		switch f.name {
		case "chat":
			s.call = f.start + f.call + `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n"
			s.want = `data: {"error":{"message":"upstream broke","type":"server_error"}}` + "\n\n"
		case "anthropic":
			s.call = f.start + f.call + "event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n"
			s.want = "event: error\n" + `data: {"error":{"message":"upstream broke","type":"overloaded_error"},"type":"error"}` + "\n\n"
		case "google":
			s.call = "data: " + google(`{"functionCall":{"name":"run","args":{}}}`) + "\n\n"
			s.want = "data: " + googleWant + "\n\n"
		}
		streams = append(streams, s)
	}
	streams = append(streams, stream{
		name: "google array", contentType: "application/json", path: "/llm/stream/primary/v1beta/models/gpt-4o:streamGenerateContent", vendor: models.GOOGLEAI,
		body: `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`,
		text: google(`{"text":"safe "}`), call: google(`{"functionCall":{"name":"run","args":{}}}`), failed: googleFailed, want: googleWant,
		join: func(events ...string) string { return "[" + strings.Join(events, ",\n") + "]" },
	}, stream{
		name: "ollama", contentType: "application/x-ndjson", path: "/llm/stream/primary/api/chat", vendor: models.OLLAMA,
		body: `{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`,
		text: `{"message":{"content":"safe "},"done":false}` + "\n", call: `{"message":{"tool_calls":[{"function":{"name":"run","arguments":{}}}]},"done":false}` + "\n",
		failed: `{"error":"upstream broke","note":"FORBIDDEN"}` + "\n", want: `{"error":"upstream broke"}` + "\n", join: concat,
	})
	for _, s := range streams {
		for before, first := range map[string]string{"text": s.text, "call": s.call, "nothing": ""} {
			t.Run(s.name+" after "+before, func(t *testing.T) {
				t.Parallel()
				events, want := []string{s.failed}, s.join(s.want)
				if first != "" {
					events, want = []string{first, s.failed}, s.join(first, s.want)
				}
				h := newFailoverHarness(t, dribble(s.contentType, s.join(events...)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = s.vendor
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{forbiddenResponseGuardrail(), streamCallGuardrail(true)}
				})
				_, raw := h.post(s.path, s.body)
				assert.Equal(t, want, string(raw))
				assert.Zero(t, h.complianceEvents())
			})
		}
	}
	// An event with an empty error is none, and a failure with no blank line
	// after it is one.
	h := newFailoverHarness(t, dribble(sse, `data: {"error":null,"choices":[{"delta":{"content":"safe "}}]}`+"\n\n"+`data: {"error":{"message":"upstream broke","note":"FORBIDDEN"}}`), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.OPENAI
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
	})
	_, raw := h.post("/llm/stream/primary/v1/chat/completions", failoverStreamBody)
	assert.Equal(t, `data: {"error":null,"choices":[{"delta":{"content":"safe "}}]}`+"\n\n"+`data: {"error":{"message":"upstream broke"}}`+"\n\n", string(raw))

	// A block before the client has any of a JSON array leaves it valid.
	h = newFailoverHarness(t, dribble("application/json", "["+google(`{"text":"FORBIDDEN"}`)+"]"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.GOOGLEAI
		primary.Failover = models.LLMFailover{}
		primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
	})
	_, raw = h.post("/llm/stream/primary/v1beta/models/gpt-4o:streamGenerateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
	var elems []map[string]any
	require.NoError(t, json.Unmarshal(raw, &elems), string(raw))
	require.Len(t, elems, 1)
	assert.Contains(t, elems[0], "error")
}

// The ending goes by what the client has at the block: it closes what is open,
// but no tool call, and a Gemini call is open until a later part of it ends it.
func TestStreamBlock_EndingFitsWhatTheClientHas(t *testing.T) {
	ant := func(typ, members string) string { return `data: {"type":"` + typ + `"` + members + "}\n\n" }
	block := func(index, typ string) string {
		return ant("content_block_start", `,"index":`+index+`,"content_block":{"type":"`+typ+`"}`)
	}
	gem := func(parts string) string {
		return `data: {"candidates":[{"content":{"role":"model","parts":[` + parts + `]},"index":0}]}` + "\n\n"
	}
	const open = `{"functionCall":{"name":"run","willContinue":true}}`
	start := ant("message_start", `,"message":{"id":"msg_1","model":"m"}`)
	for name, tc := range map[string]struct {
		dialect streamDialect
		has     string
		ending  bool
		want    string
	}{
		"text open":              {"anthropic", start + block("0", "text"), true, `"index":0,"type":"content_block_stop"`},
		"next index":             {"anthropic", start + block("4", "text") + ant("content_block_stop", `,"index":4`) + block("1", "text"), true, `{"content_block":{"text":"","type":"text"},"index":5`},
		"redacted thinking open": {"anthropic", start + block("0", "redacted_thinking"), true, `"index":0,"type":"content_block_stop"`},
		"signed thinking open":   {"anthropic", start + block("0", "thinking") + ant("content_block_delta", `,"index":0,"delta":{"type":"signature_delta","signature":"s"}`), true, `"index":0,"type":"content_block_stop"`},
		"thinking and tool call": {"anthropic", start + block("0", "thinking") + block("1", "tool_use"), false, ""},
		"tool call open":         {"anthropic", start + block("0", "tool_use"), false, ""},
		"stop reason":            {"anthropic", start + ant("message_delta", `,"delta":{"stop_reason":"end_turn"}`), false, ""},
		"no call":                {"google_ai", gem(`{"text":"a"}`), true, "SAFETY"},
		"events of another":      {"vertex", start + block("0", "text"), false, ""},
		"an empty error":         {"google_ai", `data: {"candidates":[{"content":{"parts":[{"text":"a"}]}}],"error":{}}` + "\n\n", true, "SAFETY"},
		"whole call":             {"google_ai", gem(`{"functionCall":{"name":"run","args":{}}}`), true, "SAFETY"},
		"call that ends":         {"google_ai", gem(`{"functionCall":{"name":"run","willContinue":false}}`), true, "SAFETY"},
		"open call":              {"google_ai", gem(open), false, ""},
		"on Vertex":              {"vertex", gem(open), false, ""},
		"other spelling":         {"google_ai", gem(`{"function_call":{"name":"run","will_continue":true}}`), false, ""},
		"escaped key":            {"google_ai", gem(`{"functionCall":{"name":"run","will\u0043ontinue":true}}`), false, ""},
		"then more of it":        {"google_ai", gem(open) + gem(`{"functionCall":{"partialArgs":[{"jsonPath":"$.a"}],"willContinue":true}}`), false, ""},
		"then text":              {"google_ai", gem(open) + gem(`{"text":"a"}`), false, ""},
		"then another call":      {"google_ai", gem(open) + gem(`{"functionCall":{"name":"other","args":{}}}`), false, ""},
		"then the same again":    {"google_ai", gem(open) + gem(`{"functionCall":{"name":"run","args":{}}}`), false, ""},
		"then a call by its id":  {"google_ai", gem(`{"functionCall":{"id":"1","name":"run","willContinue":true}}`) + gem(`{"functionCall":{"id":"2","name":"run"}}`), false, ""},
		"ended by an empty one":  {"google_ai", gem(open) + gem(`{"functionCall":{}}`), true, "SAFETY"},
		"ended by false":         {"google_ai", gem(open) + gem(`{"functionCall":{"willContinue":false}}`), true, "SAFETY"},
		"ended by its id":        {"google_ai", gem(`{"functionCall":{"id":"1","name":"run","willContinue":true}}`) + gem(`{"functionCall":{"id":"1","name":"run"}}`), true, "SAFETY"},
		"ended by its name":      {"google_ai", gem(open) + gem(`{"functionCall":{"name":"run","willContinue":false}}`), true, "SAFETY"},
		"one of two ended":       {"google_ai", gem(open+`,{"functionCall":{"name":"two","willContinue":true}}`) + gem(`{"functionCall":{}}`), false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			so := tc.dialect.readSoFar("text/event-stream", []byte(tc.has), len(tc.has), true)
			f := newEventFramer("text/event-stream")
			alone := string(tc.dialect.errorEvent(f, "no", true))
			got := string(tc.dialect.blockEvent(f, "no", so, true))
			assert.Contains(t, got, alone)
			assert.Equal(t, tc.ending, got != alone, got)
			assert.Contains(t, got, tc.want)
		})
	}
	// Many open calls do not make reading them slow: for each part, only the
	// last 101 are searched for the call it belongs to.
	var many strings.Builder
	for i := range 200 {
		many.WriteString(gem(fmt.Sprintf(`{"functionCall":{"name":"run%d","willContinue":true}}`, i)))
	}
	for last, open := range map[int]int{199: 199, 99: 199, 98: 200} {
		has := many.String() + gem(fmt.Sprintf(`{"functionCall":{"name":"run%d"}}`, last))
		assert.Len(t, streamDialect("google_ai").readSoFar("text/event-stream", []byte(has), len(has), true).partial, open, "run%d ends", last)
	}

	// Thinking without its signature stays open, and the message is finished.
	has := start + block("0", "thinking") + ant("content_block_delta", `,"index":0,"delta":{"type":"thinking_delta","thinking":"hm"}`)
	so := streamDialect("anthropic").readSoFar("text/event-stream", []byte(has), len(has), true)
	got := string(so.anthropicEnding("no"))
	assert.NotContains(t, got, `"index":0`)
	assert.Contains(t, got, `{"content_block":{"text":"","type":"text"},"index":1,`)
	assert.Contains(t, got, `"type":"message_stop"`)
}

// A failure is one in any spelling, and an error event also without an object:
// what no filter has read of it does not go out.
func TestStreamFailure_AnySpelling(t *testing.T) {
	t.Parallel()
	const safe = `data: {"choices":[{"delta":{"content":"safe "}}]}` + "\n\n"
	for name, c := range map[string]struct{ event, want string }{
		"Error":         {`data: {"Error":{"Message":"broke","note":"UNREAD"},"note":"UNREAD"}`, `data: {"error":{"message":"broke"}}`},
		"ERROR":         {`data: {"error":null,"ERROR":"broke","note":"UNREAD"}`, `data: {"error":"broke"}`},
		"two spellings": {`data: {"Error":"second","ERROR":"first","note":"UNREAD"}`, `data: {"error":"first"}`},
		"Type":          {`data: {"Type":"error","message":"broke","note":"UNREAD"}`, "event: error\n" + `data: {"message":"broke","type":"error"}`},
		"named, list":   {"event: error\ndata: [\"UNREAD\"]", "event: error\n" + `data: {"type":"error"}`},
		"named, text":   {"event: error\ndata: UNREAD", "event: error\n" + `data: {"type":"error"}`},
		"only a word":   {`data: {"choices":[{"delta":{"content":"an Error"}}],"note":"kept"}`, `data: {"choices":[{"delta":{"content":"an Error"}}],"note":"kept"}`},
		"says nothing":  {`data: {"Error":{},"note":"kept"}`, `data: {"Error":{},"note":"kept"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			filter := forbiddenResponseGuardrail()
			filter.Config["fail_mode"] = "open"
			h := newFailoverHarness(t, dribble("text/event-stream", safe+c.event+"\n\n"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{filter}
			})
			_, got := h.post("/llm/stream/primary/v1/chat/completions", failoverStreamBody)
			assert.Equal(t, safe+c.want+"\n\n", string(got))
		})
	}
}

// Some servers write an error member with nothing in it into every event: the
// event is no failure, and goes out as it came.
func TestStreamFailure_EmptyErrorIsNone(t *testing.T) {
	t.Parallel()
	chunk := func(text, err string) string {
		return `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"` + text + `"}}],"error":` + err + "}\n\n"
	}
	post := func(t *testing.T, path, sse string, vendor models.Vendor) string {
		var h *failoverHarness
		h = newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) { serveParts(h, w, sse) }, serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Vendor = vendor
			primary.Failover = models.LLMFailover{}
			primary.Filters = []*models.Filter{forbiddenResponseGuardrail()}
		})
		_, raw := h.post(path, failoverStreamBody)
		return string(raw)
	}
	const native = "/llm/stream/primary/v1/chat/completions"
	for _, none := range []string{`""`, `{}`, `false`, `0`, `[]`, `null`, `{"message":"","code":null}`} {
		t.Run(none, func(t *testing.T) {
			t.Parallel()
			healthy := chunk("one ", none) + chunk("two ", none)
			assert.Equal(t, healthy+"data: [DONE]\n\n", post(t, native, healthy+"data: [DONE]\n\n", models.OPENAI))
			// Nor does it end the answer: the block that follows has its ending.
			blocked := post(t, native, `data: {"id":"c1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant"}}],"error":`+none+"}\n\n"+pause("")+chunk("FORBIDDEN", none), models.OPENAI)
			assert.Equal(t, 2, strings.Count(blocked, blockPrefix), blocked)
		})
	}
	for some, want := range map[string]string{`"broke"`: `"broke"`, `true`: `true`, `["FORBIDDEN"]`: `{}`, `{"note":"FORBIDDEN"}`: `{}`} {
		t.Run(some, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, `data: {"error":`+want+"}\n\n", post(t, native, `data: {"note":"FORBIDDEN","error":`+some+"}\n\n", models.OPENAI))
		})
	}
	t.Run("escaped key", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, `data: {"error":{"message":"broke"}}`+"\n\n", post(t, native, `data: {"\u0065rr\u006fr":{"message":"broke"},"note":"FORBIDDEN"}`+"\n\n", models.OPENAI))
	})
	// The gateway's own hop behind /ai/ gets the error only: the outer one
	// tells the client.
	t.Run("internal hop", func(t *testing.T) {
		t.Parallel()
		f := blockFormats()[1]
		require.Equal(t, models.ANTHROPIC, f.vendor)
		text := func(s string) string { return strings.ReplaceAll(f.text, "{T}", s) }
		for _, bad := range []string{text("FORBIDDEN"), "data: {oops\n\n"} {
			raw := post(t, "/ai/primary/v1/chat/completions", f.start+text("safe ")+pause("safe ")+bad+f.end, f.vendor)
			assert.Contains(t, raw, "safe ")
			assert.Equal(t, 1, strings.Count(raw, "Response blocked by policy"), raw)
		}
	})
}
