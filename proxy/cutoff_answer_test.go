package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
)

// cutOffVendor is a vendor behind /ai/ and /v1: the piece of its stream that
// carries the text "hello", and the start of its buffered answer when the
// bridge asks it for one (Bedrock; the drivers stream either way).
type cutOffVendor struct {
	name        string
	vendor      models.Vendor
	contentType string
	text        string
	buffered    string
}

func cutOffVendors(t *testing.T) []cutOffVendor {
	return []cutOffVendor{
		{name: "openai", vendor: models.OPENAI, contentType: "text/event-stream",
			text: "data: " + openAIChunk("hello", nil) + "\n\n"},
		{name: "anthropic", vendor: models.ANTHROPIC, contentType: "text/event-stream",
			text: "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"gpt-4o\",\"content\":[],\"usage\":{\"input_tokens\":1,\"output_tokens\":0}}}\n\n" +
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"hello\"}}\n\n"},
		{name: "google", vendor: models.GOOGLEAI, contentType: "application/json",
			text: "[{\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello\"}]}}]}\n,\r\n"},
		{name: "ollama", vendor: models.OLLAMA, contentType: "application/x-ndjson",
			text: "{\"model\":\"gpt-4o\",\"message\":{\"role\":\"assistant\",\"content\":\"hello\"},\"done\":false}\n"},
		{name: "bedrock", vendor: models.BEDROCK, contentType: "application/vnd.amazon.eventstream",
			text: string(bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})) +
				string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "hello"}})),
			buffered: `{"output":{"message":{"role":"assistant","content":[{"text":"hel`},
	}
}

// cutOffVendorOf is the one of vendor.
func cutOffVendorOf(t *testing.T, vendor models.Vendor) cutOffVendor {
	t.Helper()
	for _, v := range cutOffVendors(t) {
		if v.vendor == vendor {
			return v
		}
	}
	require.FailNow(t, "no such vendor", vendor)
	return cutOffVendor{}
}

// serve sends start of an answer (its text, or nothing but the headers) and
// then ends as end does.
func (v cutOffVendor) serve(withText bool, end http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		contentType, start := v.contentType, v.text
		if v.buffered != "" && !strings.HasSuffix(r.URL.Path, "-stream") {
			contentType, start = "application/json", v.buffered
		}
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(http.StatusOK)
		if withText {
			_, _ = io.WriteString(w, start)
		}
		w.(http.Flusher).Flush()
		end(w, r)
	}
}

func (v cutOffVendor) harness(t *testing.T, serve http.HandlerFunc, failover bool) *failoverHarness {
	h := newFailoverHarness(t, serve, serveOpenAIText("from the fallback"), func(primary, _ *models.LLM) {
		primary.Vendor = v.vendor
		if !failover {
			primary.Failover = models.LLMFailover{}
		}
		if v.vendor == models.BEDROCK {
			primary.Metadata = models.JSONMap{"aws_access_key_id": "AKIDTEST", "aws_secret_access_key": "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_region": "us-east-1"}
		}
	})
	if v.vendor == models.BEDROCK {
		bedrockVendor.InvalidateClientCache(h.primary.ID)
		t.Cleanup(func() { bedrockVendor.InvalidateClientCache(h.primary.ID) })
	}
	return h
}

var (
	vendorIdles     http.HandlerFunc = func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	vendorBreaksOff http.HandlerFunc = func(w http.ResponseWriter, _ *http.Request) {
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}
	vendorClosesEarly http.HandlerFunc = func(http.ResponseWriter, *http.Request) {}
)

// vendorNeverEnds keeps sending text.
func (v cutOffVendor) neverEnds(w http.ResponseWriter, r *http.Request) {
	more := strings.TrimPrefix(v.text, "[") // Google's array goes on
	if v.buffered != "" && !strings.HasSuffix(r.URL.Path, "-stream") {
		more = "hello"
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
		_, _ = io.WriteString(w, more)
		w.(http.Flusher).Flush()
	}
}

type cutOffCase struct {
	name              string
	outer, innerLimit time.Duration
	end               http.HandlerFunc
	limit             bool // a limit cuts the answer, not the vendor
}

func (v cutOffVendor) cases() []cutOffCase {
	const limit = time.Second
	return []cutOffCase{
		{"active vendor, limit", limit, 0, v.neverEnds, true},
		{"idle vendor, limit", limit, 0, vendorIdles, true},
		{"active vendor, inner request cancelled first", 0, limit, v.neverEnds, true},
		{"idle vendor, inner request cancelled first", 0, limit, vendorIdles, true},
		{"vendor breaks off", 0, 0, vendorBreaksOff, false},
		{"vendor closes early", 0, 0, vendorClosesEarly, false},
	}
}

func assertNotComplete(t *testing.T, status int, got string) {
	t.Helper()
	assert.NotContains(t, got, `"finish_reason":"`, got)
	assert.Contains(t, got, `"error":{`, got)
	switch status {
	case http.StatusOK:
		assert.True(t, strings.HasSuffix(got, "data: [DONE]\n\n"), got)
	case http.StatusGatewayTimeout, http.StatusBadGateway:
	default:
		t.Errorf("status %d: %s", status, got)
	}
}

// An answer cut off by a limit or by its vendor is never a complete one on
// /ai/ and /v1: a stream that has started ends with an error event and no
// finish reason, and everything else is a 504 or a 502.
func TestCutOffAnswer_IsNeverComplete(t *testing.T) {
	t.Parallel()
	for _, v := range cutOffVendors(t) {
		for _, tc := range v.cases() {
			for _, withText := range []bool{true, false} {
				if !withText && strings.HasPrefix(tc.name, "active") {
					continue
				}
				name := v.name + "/" + tc.name + map[bool]string{true: " after text", false: " before any text"}[withText]
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					h := v.harness(t, v.serve(withText, tc.end), false)
					h.innerLimit = tc.innerLimit
					h.limit(tc.outer)

					resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
					assertNotComplete(t, resp.StatusCode, string(body))
					if withText {
						assert.Equal(t, http.StatusOK, resp.StatusCode, string(body))
						assert.Contains(t, string(body), "hello")
					} else {
						assert.NotEqual(t, http.StatusOK, resp.StatusCode, "nothing was sent, so the status can still say it: %s", body)
						assert.Empty(t, resp.Header.Get(hdrServedLLM), "nobody served it")
					}

					resp, body = h.post("/v1/chat/completions", strings.Replace(failoverChatBody, `"gpt-4o"`, `"primary/gpt-4o"`, 1))
					assertNotComplete(t, resp.StatusCode, string(body))
					assert.NotEqual(t, http.StatusOK, resp.StatusCode, string(body))
					// Whichever hop's limit passes first.
					want := http.StatusBadGateway
					if tc.limit {
						want = http.StatusGatewayTimeout
					}
					assert.Equal(t, want, resp.StatusCode, string(body))
				})
			}
		}
	}
}

// While nothing has reached the client, a cut-off answer goes to the fallback.
func TestCutOffAnswer_FailsOver(t *testing.T) {
	t.Parallel()
	for _, v := range cutOffVendors(t) {
		for name, end := range map[string]http.HandlerFunc{"breaks off": vendorBreaksOff, "closes early": vendorClosesEarly} {
			t.Run(v.name+" "+name, func(t *testing.T) {
				t.Parallel()
				stream := v.harness(t, v.serve(false, end), true)
				resp, body := stream.post("/ai/primary/v1/chat/completions", failoverStreamBody)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
				assert.Equal(t, "fallback", resp.Header.Get(hdrServedLLM))
				text, chunks := streamedText(t, body)
				assert.Equal(t, "from the fallback", text)
				require.True(t, len(chunks) > 0 && len(chunks[0].Choices) > 0, string(body))
				assert.Equal(t, "assistant", chunks[0].Choices[0].Delta.Role)

				// Buffered: whatever had arrived is dropped.
				buffered := v.harness(t, v.serve(true, end), true)
				resp, body = buffered.post("/ai/primary/v1/chat/completions", failoverChatBody)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
				assert.Equal(t, "fallback", resp.Header.Get(hdrServedLLM))
				assert.Contains(t, string(body), "from the fallback")
				assert.NotContains(t, string(body), "hel\"")
			})
		}
	}
}

// Bedrock sends messageStart before it has written anything. That alone does
// not commit the client's stream.
func TestCutOffAnswer_BedrockFailsOverAfterMessageStart(t *testing.T) {
	t.Parallel()
	v := cutOffVendorOf(t, models.BEDROCK)
	v.text = string(bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"}))
	h := v.harness(t, v.serve(true, vendorBreaksOff), true)
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Equal(t, "fallback", resp.Header.Get(hdrServedLLM))
	text, _ := streamedText(t, body)
	assert.Equal(t, "from the fallback", text)
}

// A Bedrock stream that breaks after messageStop has no finish reason either:
// a client must not see a normal stop and then an error.
func TestCutOffAnswer_BedrockBreaksAfterMessageStop(t *testing.T) {
	t.Parallel()
	v := cutOffVendorOf(t, models.BEDROCK)
	v.text += string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"})) + "\x00\x00\x00\x30\x00\x00\x00\x10garbage-not-a-frame-at-all-xxxxxxxxxxxxxxxxxxxx"
	h := v.harness(t, v.serve(true, vendorClosesEarly), false)
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverStreamBody)
	assertNotComplete(t, resp.StatusCode, string(body))
	assert.Contains(t, string(body), "hello")
}

// A Bedrock answer whose stop reason is missing or empty is not complete,
// streamed or buffered, on /ai/ and on /anthropic/.
func TestCutOffAnswer_BedrockWithoutAStopReason(t *testing.T) {
	t.Parallel()
	const text = `{"output":{"message":{"role":"assistant","content":[{"text":"hello"}]}}`
	for name, tc := range map[string]struct{ streamed, buffered string }{
		"empty":   {bedrockStreamEnd(t, ""), bedrockAnswer("")},
		"missing": {string(bedrockFrame(t, "messageStop", map[string]any{})), text + `}`},
	} {
		for kind, body := range map[string]string{"streamed": failoverStreamBody, "buffered": failoverChatBody} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				t.Parallel()
				v := cutOffVendorOf(t, models.BEDROCK)
				serve := v.answers(tc.streamed, tc.buffered)
				resp, got := v.harness(t, serve, false).post("/ai/primary/v1/chat/completions", body)
				assertNotComplete(t, resp.StatusCode, string(got))
				if kind == "streamed" {
					assert.Contains(t, string(got), "hello")
					return
				}
				assert.Equal(t, http.StatusBadGateway, resp.StatusCode, string(got))
				resp, got = v.harness(t, serve, true).post("/ai/primary/v1/chat/completions", body)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
				assert.Equal(t, "fallback", resp.Header.Get(hdrServedLLM))
			})
			t.Run(name+"/anthropic "+kind, func(t *testing.T) {
				t.Parallel()
				v := cutOffVendorOf(t, models.BEDROCK)
				h := v.harness(t, v.answers(tc.streamed, tc.buffered), false)
				resp, body := h.post("/anthropic/primary/v1/messages", fmt.Sprintf(
					`{"model":"gpt-4o","max_tokens":64,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, kind == "streamed"))
				got := string(body)
				assert.Contains(t, got, `"type":"error"`)
				assert.NotContains(t, got, `"stop_reason":"`)
				assert.NotContains(t, got, "message_stop")
				if kind == "streamed" {
					assert.Contains(t, got, "hello")
					return
				}
				assert.Equal(t, http.StatusBadGateway, resp.StatusCode, got)
			})
		}
	}
}

// The buffered bridges leave the failed row the native hop records: 504 for a
// limit, also when the vendor never answers, and 502 for a vendor that broke.
func TestCutOffAnswer_BufferedBridgesAreLogged(t *testing.T) {
	t.Parallel()
	bedrock := cutOffVendorOf(t, models.BEDROCK)
	silent := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	const partial = `{"model":"jev-1.13.0","answers":{`
	decision := func(end http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, partial)
			w.(http.Flusher).Flush()
			end(w, r)
		}
	}
	for _, bridge := range []struct {
		name, path, body string
		harness          func(t *testing.T, serve http.HandlerFunc) *failoverHarness
		midway           func(end http.HandlerFunc) http.HandlerFunc
	}{
		{"bedrock", "/ai/primary/v1/chat/completions", failoverChatBody,
			func(t *testing.T, serve http.HandlerFunc) *failoverHarness { return bedrock.harness(t, serve, false) },
			func(end http.HandlerFunc) http.HandlerFunc { return bedrock.serve(true, end) }},
		{"decisions", "/v1/decisions", unifiedDecisionBody(t, "primary/jev-latest"),
			func(t *testing.T, serve http.HandlerFunc) *failoverHarness {
				return newFailoverHarness(t, serve, serveStatus(500), asSystemOne)
			}, decision},
	} {
		for _, tc := range []struct {
			name  string
			limit time.Duration
			serve http.HandlerFunc
			want  int
		}{
			{"the vendor never answers", time.Second, silent, http.StatusGatewayTimeout},
			{"idle midway", time.Second, bridge.midway(vendorIdles), http.StatusGatewayTimeout},
			{"breaks off midway", 0, bridge.midway(vendorBreaksOff), http.StatusBadGateway},
		} {
			t.Run(bridge.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				h := bridge.harness(t, tc.serve)
				h.limit(tc.limit)
				resp, body := h.post(bridge.path, bridge.body)
				assert.Equal(t, tc.want, resp.StatusCode, string(body))
				logs := waitForLogs(t, h, 1)
				assert.Equal(t, tc.want, logs[0].ResponseCode, logs[0].ResponseBody)
			})
		}
	}
}

// An OpenAI-compatible stream may end with [DONE] and no finish reason, and
// Ollama's driver reports none: their answers are complete.
func TestCompleteAnswer_WithoutAFinishReason(t *testing.T) {
	t.Parallel()
	ends := map[string]string{
		"openai": "data: [DONE]\n\n",
		"ollama": "{\"model\":\"gpt-4o\",\"message\":{\"role\":\"assistant\",\"content\":\"\"},\"done\":true,\"done_reason\":\"stop\"}\n",
	}
	for _, v := range cutOffVendors(t) {
		end, ok := ends[v.name]
		if !ok {
			continue
		}
		t.Run(v.name, func(t *testing.T) {
			t.Parallel()
			h := v.harness(t, v.serve(true, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, end) }), false)
			for _, body := range []string{failoverStreamBody, failoverChatBody} {
				resp, got := h.post("/ai/primary/v1/chat/completions", body)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
				assert.Contains(t, string(got), `"finish_reason":"stop"`)
				assert.Contains(t, string(got), "hello")
				assert.NotContains(t, string(got), `"error"`)
			}
		})
	}
}

// The check behind the drivers: what one returns without an error is an error
// when its context is done, its loopback stream broke off, or its vendor's
// finish reason is missing.
func TestWholeAnswer(t *testing.T) {
	t.Parallel()
	answer := func(reasons ...string) *llms.ContentResponse {
		resp := &llms.ContentResponse{}
		for _, reason := range reasons {
			resp.Choices = append(resp.Choices, &llms.ContentChoice{Content: "hello", StopReason: reason})
		}
		return resp
	}
	background := context.Background()
	expired, cancel := context.WithDeadline(background, time.Now().Add(-time.Second))
	defer cancel()
	left, leave := context.WithCancel(background)
	leave()
	driverErr := errors.New("the driver's own")
	for name, tc := range map[string]struct {
		ctx    context.Context
		relay  *loopbackRelay
		vendor models.Vendor
		n      int
		resp   *llms.ContentResponse
		err    error
		want   error
	}{
		"whole":                          {background, &loopbackRelay{}, models.ANTHROPIC, 1, answer("end_turn"), nil, nil},
		"a driver's error":               {expired, &loopbackRelay{}, models.OPENAI, 1, answer("stop"), driverErr, driverErr},
		"the limit passed":               {expired, &loopbackRelay{}, models.OPENAI, 1, answer("stop"), nil, context.DeadlineExceeded},
		"the client left":                {left, &loopbackRelay{}, models.OPENAI, 1, answer("stop"), nil, context.Canceled},
		"the loopback stream broke":      {background, &loopbackRelay{broke: true}, models.OPENAI, 1, answer("stop"), nil, io.ErrUnexpectedEOF},
		"no reason, anthropic":           {background, &loopbackRelay{}, models.ANTHROPIC, 1, answer(""), nil, errNoFinishReason},
		"no reason, google":              {background, &loopbackRelay{}, models.GOOGLEAI, 1, answer("FinishReasonUnspecified"), nil, errNoFinishReason},
		"no reason, vertex":              {background, &loopbackRelay{}, models.VERTEX, 1, answer(""), nil, errNoFinishReason},
		"no reason, openai":              {background, &loopbackRelay{}, models.OPENAI, 1, answer(""), nil, nil},
		"no reason, ollama":              {background, &loopbackRelay{}, models.OLLAMA, 1, answer(""), nil, nil},
		"one of a turn's blocks has it":  {background, &loopbackRelay{}, models.ANTHROPIC, 1, answer("", "tool_use"), nil, nil},
		"one of two completions has not": {background, &loopbackRelay{}, models.GOOGLEAI, 2, answer("FinishReasonStop", ""), nil, errNoFinishReason},
		"no choices":                     {background, &loopbackRelay{}, models.OPENAI, 1, answer(), nil, errNoFinishReason},
		"no response":                    {background, &loopbackRelay{}, models.OPENAI, 1, nil, nil, errNoFinishReason},
	} {
		t.Run(name, func(t *testing.T) {
			resp, err := wholeAnswer(tc.ctx, tc.relay, tc.vendor, tc.n, tc.resp, tc.err)
			if tc.want == nil {
				require.NoError(t, err)
				assert.Same(t, tc.resp, resp)
				return
			}
			assert.ErrorIs(t, err, tc.want)
			assert.Nil(t, resp)
		})
	}
}

// Agent tracing records a cut-off answer as an error, without a finish reason.
func TestCutOffAnswer_IsTracedAsAnError(t *testing.T) {
	for _, v := range cutOffVendors(t) {
		for name, body := range map[string]string{"stream": failoverStreamBody, "buffered": failoverChatBody} {
			t.Run(v.name+" "+name, func(t *testing.T) {
				sink := withCapture(t)
				h := v.harness(t, v.serve(true, vendorBreaksOff), false)
				h.post("/ai/primary/v1/chat/completions", body)
				var ev *agenttrace.Event // the client's call, not the inner hop's
				require.Eventually(t, func() bool {
					for _, e := range sink.llmEvents() {
						if e.AttemptOf.IsZero() {
							ev = e
						}
					}
					return ev != nil
				}, 5*time.Second, 10*time.Millisecond)
				assert.Equal(t, agenttrace.StatusError, ev.Status)
				assert.Equal(t, http.StatusBadGateway, ev.HTTPStatus)
				assert.Empty(t, ev.Extracts.FinishReasons)
			})
		}
	}
}

// The context ledger gets no row for an answer that was cut off.
func TestCutOffAnswer_LeavesNoLedgerRow(t *testing.T) {
	for _, v := range cutOffVendors(t) {
		for name, body := range map[string]string{"stream": failoverStreamBody, "buffered": failoverChatBody} {
			t.Run(v.name+" "+name, func(t *testing.T) {
				h := v.harness(t, v.serve(true, vendorBreaksOff), false)
				rows := ledgerRows(t, h)
				h.post("/ai/primary/v1/chat/completions", body, ledgerSession...)
				assert.Empty(t, rows())
				noLedgerHopsLeft(t)
			})
		}
	}
}
