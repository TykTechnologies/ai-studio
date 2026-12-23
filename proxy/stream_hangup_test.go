package proxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// networkFlagger is a provider reached over the network: it takes a while, and
// fails when its context ends first. It flags FORBIDDEN, fails on BROKEN and
// does not answer to SILENT.
type networkFlagger struct{ forbiddenFlagger }

// networkChecked are the texts it was given, by all tests.
var networkChecked struct {
	sync.Mutex
	texts []string
}

// networkMark is a text no other test, or run of this one, has.
func networkMark(text string) string {
	return fmt.Sprintf("%s run %d.", strings.ReplaceAll(text, "/", " "), networkMarks.Add(1))
}

var networkMarks atomic.Int64

// networkChecksOf are the texts it was given that have mark in them.
func networkChecksOf(mark string) (texts []string) {
	networkChecked.Lock()
	defer networkChecked.Unlock()
	for _, text := range networkChecked.texts {
		if strings.Contains(text, mark) {
			texts = append(texts, text)
		}
	}
	return texts
}

func (f networkFlagger) Classify(ctx context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	networkChecked.Lock()
	for _, s := range in.Segments {
		networkChecked.texts = append(networkChecked.texts, s.Text)
	}
	networkChecked.Unlock()
	answer := time.After(400 * time.Millisecond)
	for _, s := range in.Segments {
		if strings.Contains(s.Text, "SILENT") {
			answer = nil
		}
	}
	select {
	case <-ctx.Done():
		return guardrails.Verdict{}, ctx.Err()
	case <-answer:
	}
	for _, s := range in.Segments {
		if strings.Contains(s.Text, "BROKEN") {
			return guardrails.Verdict{}, errors.New("provider is down")
		}
	}
	return f.forbiddenFlagger.Classify(ctx, in)
}

var registerNetwork sync.Once

// networkResponseGuardrail checks an answer once, when it has ended.
func networkResponseGuardrail() *models.Filter {
	registerNetwork.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "test_network", DisplayName: "network", OpenDetectors: true})
		guardrails.RegisterFactory("test_network", func(guardrails.Config) (guardrails.Provider, error) { return networkFlagger{}, nil })
	})
	f := forbiddenResponseGuardrail()
	f.Name, f.Config["provider"] = "network", "test_network"
	f.Config["stream"] = map[string]any{"evaluate_every_chars": 100000}
	return f
}

// hangUp sends a request and closes the connection once until has arrived.
func (h *failoverHarness) hangUp(path, body, until string, headers ...string) string {
	h.t.Helper()
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(h.port)+path, strings.NewReader(body))
	require.NoError(h.t, err)
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	require.NoError(h.t, err)
	defer resp.Body.Close()
	var got bytes.Buffer
	buf := make([]byte, 1024)
	for !strings.Contains(got.String(), until) {
		n, err := resp.Body.Read(buf)
		got.Write(buf[:n])
		if !strings.Contains(got.String(), until) { // the end may come with it
			require.NoError(h.t, err, got.String())
		}
	}
	return got.String()
}

// recorded waits until every request so far is handled and logged, and checks
// that there is one log, with status.
func (h *failoverHarness) recorded(status int) {
	h.t.Helper()
	waitForProxyLogs(h.t, h.proxy, h.db, h.recorder)
	// A native Bedrock stream is logged in a goroutine nothing waits for.
	awaitStep(h.t, "logging the call", func() bool { return len(h.proxyLogs()) > 0 })
	if logs := h.proxyLogs(); assert.Len(h.t, logs, 1) {
		assert.Equal(h.t, status, logs[0].ResponseCode)
	}
}

// eventTypes are the compliance events recorded for the requests so far.
func (h *failoverHarness) eventTypes() (types []string) {
	h.t.Helper()
	h.complianceEvents() // waits until they are written
	require.NoError(h.t, h.db.Model(&models.ComplianceEvent{}).Where("event_type <> ?", "test.marker").Pluck("event_type", &types).Error)
	return types
}

// hangUpFormats are answers with the text {T}, and the last event of each.
func hangUpFormats() []struct {
	name, path, body, contentType, answer, last string
	vendor                                      models.Vendor
} {
	const sse = "text/event-stream"
	return []struct {
		name, path, body, contentType, answer, last string
		vendor                                      models.Vendor
	}{
		{"chat", "/llm/stream/primary/v1/chat/completions", failoverStreamBody, sse,
			"data: " + openAIChunk("{T}", nil) + "\n\n" + `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":5,"total_tokens":12}}` + "\n\ndata: [DONE]\n\n", "[DONE]", models.OPENAI},
		{"responses", "/llm/stream/primary/v1/responses", `{"model":"gpt-4o","stream":true,"input":"hi"}`, sse,
			responsesSSE("response.output_text.delta", `"delta":"{T}"`) + responsesSSE("response.completed", `"response":{"id":"resp_abc","status":"completed","output":[],"usage":{"input_tokens":7,"output_tokens":5,"total_tokens":12}}`), "response.completed", models.OPENAI},
		{"anthropic", "/llm/stream/primary/v1/messages", `{"model":"gpt-4o","max_tokens":9,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, sse,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"gpt-4o\",\"content\":[],\"usage\":{\"input_tokens\":7,\"output_tokens\":1}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"{T}\"}}\n\n" +
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n", "message_stop\"", models.ANTHROPIC},
		{"google", "/llm/stream/primary/v1beta/models/gpt-4o:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, sse,
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"{T}"}]},"index":0}]}` + "\n\n" + `data: {"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":5,"totalTokenCount":12}}` + "\n\n", "STOP", models.GOOGLEAI},
	}
}

// A client that hangs up as soon as it has the last event, as coding agents
// and SDKs do, does not cancel the last check of the answer: what the check
// finds is recorded, and a clean answer is no failure.
func TestStreamHangUp_LastCheckIsFinished(t *testing.T) {
	t.Parallel()
	texts := map[string]struct {
		status int
		events []string
	}{
		"safe":      {http.StatusOK, nil},
		"FORBIDDEN": {http.StatusBadRequest, []string{"guardrail.forbidden"}},
		"BROKEN":    {http.StatusBadRequest, []string{"guardrail.error"}},
	}
	check := func(t *testing.T, h *failoverHarness, status int, events []string) {
		h.recorded(status)
		assert.ElementsMatch(t, events, h.eventTypes())
	}
	for _, f := range hangUpFormats() {
		for text, want := range texts {
			t.Run(f.name+" "+text, func(t *testing.T) {
				t.Parallel()
				h := newFailoverHarness(t, dribble(f.contentType, strings.ReplaceAll(f.answer, "{T}", text)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
					primary.Vendor = f.vendor
					primary.Failover = models.LLMFailover{}
					primary.Filters = []*models.Filter{networkResponseGuardrail()}
				})
				h.hangUp(f.path, f.body, f.last)
				check(t, h, want.status, want.events)
			})
		}
	}
	for text, want := range texts {
		t.Run("bedrock "+text, func(t *testing.T) {
			t.Parallel()
			h := bedrockHarness(t, &bedrockRecorder{reply: bedrockStream(t, text, "{}")}, networkResponseGuardrail())
			h.hangUp("/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, "totalTokens",
				"Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
			<-h.timingFor("/llm/stream/").done // the handler may still start a check until it returns
			assert.ElementsMatch(t, want.events, h.eventTypes())
		})
	}
}

// When the client leaves in the middle of an answer, the vendor's connection
// breaks or the request is out of time, what the client was sent since the
// guardrail's last check is checked once: a finding is recorded as at the end
// of an answer, and a check that could not be done says so.
func TestStreamCutShort_RestIsChecked(t *testing.T) {
	t.Parallel()
	set := func(key string, value any) *models.Filter {
		f := networkResponseGuardrail()
		f.Config[key] = value
		return f
	}
	for name, c := range map[string]struct {
		text   string
		filter *models.Filter
		status int
		events []string
	}{
		"clean":          {"safe", networkResponseGuardrail(), http.StatusOK, nil},
		"finding":        {"FORBIDDEN", networkResponseGuardrail(), http.StatusBadRequest, []string{"guardrail.forbidden"}},
		"finding logged": {"FORBIDDEN", set("on_detect", "log"), http.StatusOK, []string{"guardrail.forbidden"}},
		"fails":          {"BROKEN", networkResponseGuardrail(), http.StatusBadRequest, []string{"guardrail.error"}},
		"fails open":     {"BROKEN", set("fail_mode", "open"), http.StatusOK, []string{"guardrail.error"}},
		"times out":      {"SILENT", set("timeout_ms", 100), http.StatusBadRequest, []string{"guardrail.error"}},
		// Checked as it went out, and nothing since.
		"nothing new": {"safe", set("stream", map[string]any{"evaluate_every_chars": 1}), http.StatusOK, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("client leaves", func(t *testing.T) {
				t.Parallel()
				cutShort(t, clientLeaves, c.text, c.status, c.events, 1, c.filter)
			})
			t.Run("vendor breaks", func(t *testing.T) {
				t.Parallel()
				cutShort(t, vendorBreaks, c.text, http.StatusBadGateway, c.events, 1, c.filter)
			})
		})
	}
}

// A client that has the whole answer gets a normal end when the vendor breaks
// off after it, also a JSON array, whose closing bracket is not an event. Text
// the guardrail has not read is still checked.
func TestStreamBrokenAfterItsEnd_RestIsChecked(t *testing.T) {
	t.Parallel()
	const stop = `"finishReason":"STOP"}]}`
	for name, c := range map[string]struct{ path, contentType, start, end string }{
		"json array": {"streamGenerateContent", "application/json", "[", "\n]"},
		"sse":        {"streamGenerateContent?alt=sse", "text/event-stream", "data: ", "\n\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			mark := networkMark("FORBIDDEN " + t.Name())
			whole := c.start + `{"candidates":[{"content":{"role":"model","parts":[{"text":"` + mark + `"}]},` + stop + c.end
			h := newFailoverHarness(t, brokenStream(c.contentType, []byte(whole)), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.GOOGLEAI
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{networkResponseGuardrail()}
			})
			_, got, err := h.postCut(http.DefaultClient, "", "/llm/stream/primary/v1beta/models/gpt-4o:"+c.path, `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)
			require.NoError(t, err)
			assert.Equal(t, whole, got)
			h.recorded(http.StatusBadGateway)
			assert.Equal(t, []string{"guardrail.forbidden"}, h.eventTypes())
			assert.Len(t, networkChecksOf(mark), 1)
		})
	}
}

const (
	clientLeaves = "client leaves"
	vendorBreaks = "vendor breaks"
)

// cutShort cuts an answer of each format short once the client has the text,
// and checks the status recorded, the filters' events, and how often the
// guardrail was given the text.
func cutShort(t *testing.T, how, text string, status int, events []string, checks int, filters ...*models.Filter) {
	copies := func() (fs []*models.Filter) {
		for _, f := range filters {
			c := *f
			fs = append(fs, &c)
		}
		return fs
	}
	// sendFirst sends an answer's start, and no more.
	sendFirst := func(contentType, first string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body) // or the hang-up is not seen
			w.Header().Set("Content-Type", contentType)
			_, _ = w.Write([]byte(first))
			w.(http.Flusher).Flush()
			if how == vendorBreaks {
				time.Sleep(50 * time.Millisecond)
				panic(http.ErrAbortHandler)
			}
			<-r.Context().Done()
		}
	}
	check := func(t *testing.T, h *failoverHarness, mark string) {
		h.recorded(status)
		assert.ElementsMatch(t, events, h.eventTypes())
		charged := func() (n int64) { // what was used, whatever the check says
			require.NoError(t, h.db.Model(&models.LLMChatRecord{}).Where("response_tokens > 0").Count(&n).Error)
			return n
		}
		awaitStep(t, "charging the call", func() bool { return charged() > 0 })
		assert.EqualValues(t, 1, charged())
		assert.Len(t, networkChecksOf(mark), checks)
		var failed []models.ComplianceEvent
		require.NoError(t, h.db.Where("event_type = ?", "guardrail.error").Find(&failed).Error)
		for _, ev := range failed {
			assert.Contains(t, ev.Description, "the rest of the answer was not checked")
		}
	}
	for _, f := range hangUpFormats() {
		t.Run(f.name, func(t *testing.T) {
			t.Parallel()
			mark := networkMark(text + " " + t.Name())
			first, rest, ok := strings.Cut(f.answer, "\n\n")
			require.True(t, ok)
			if f.name == "anthropic" {
				second, _, _ := strings.Cut(rest, "\n\n")
				first += "\n\n" + second
			}
			first = strings.ReplaceAll(first, "{T}", mark) + "\n\n"
			h := newFailoverHarness(t, sendFirst(f.contentType, first), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = f.vendor
				primary.Failover = models.LLMFailover{}
				primary.Filters = copies()
			})
			if how == vendorBreaks {
				_, got, err := h.postCut(http.DefaultClient, "", f.path, f.body)
				assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
				assert.Contains(t, got, mark)
			} else {
				h.hangUp(f.path, f.body, mark)
			}
			check(t, h, mark)
		})
	}
	t.Run("bedrock", func(t *testing.T) {
		t.Parallel()
		mark := networkMark(text + " " + t.Name())
		first := string(bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})) +
			string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": mark}}))
		h := bedrockHarness(t, &bedrockRecorder{handler: sendFirst("application/vnd.amazon.eventstream", first)}, copies()...)
		const path, body = "/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
		auth := "AWS4-HMAC-SHA256 Credential=" + h.apiKey + "/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x"
		if how == vendorBreaks {
			_, got, err := h.postCut(http.DefaultClient, "", path, body, "Authorization", auth)
			assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
			assert.Contains(t, got, mark)
		} else {
			h.hangUp(path, body, mark, "Authorization", auth)
		}
		check(t, h, mark)
	})
}

// A tool call that is held until it is classified was not sent to a client
// that left meanwhile, so it is not classified; the text sent is checked.
func TestStreamHangUp_HeldCallIsNotChecked(t *testing.T) {
	t.Parallel()
	filter := func() *models.Filter {
		f := networkResponseGuardrail()
		f.Config["tool_calls"] = map[string]any{"scan": true}
		return f
	}
	serve := func(contentType string, parts ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", contentType)
			for _, part := range parts {
				_, _ = w.Write([]byte(part))
				w.(http.Flusher).Flush()
			}
			<-r.Context().Done()
		}
	}
	check := func(t *testing.T, h *failoverHarness, mark string) {
		h.recorded(http.StatusOK)
		assert.Empty(t, h.eventTypes())
		assert.Len(t, networkChecksOf(mark), 1)
		assert.Empty(t, networkChecksOf("FORBIDDEN call "+mark))
		assert.Empty(t, networkChecksOf("FORBIDDEN behind the "+mark))
	}
	t.Run("chat", func(t *testing.T) {
		t.Parallel()
		mark := networkMark("held call chat")
		text := "data: " + openAIChunk(mark, nil) + "\n\n"
		call := `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"send","arguments":"{\"to\":\"FORBIDDEN call ` + mark + `\"}"}}]}}]}` + "\n\n"
		behind := "data: " + openAIChunk("FORBIDDEN behind the "+mark, nil) + "\n\n" // held with it
		// One write: the call is held by the time the client has the text.
		h := newFailoverHarness(t, serve("text/event-stream", text+call+behind), serveOpenAIText("never"), func(primary, _ *models.LLM) {
			primary.Failover = models.LLMFailover{}
			primary.Filters = []*models.Filter{filter()}
		})
		got := h.hangUp("/llm/stream/primary/v1/chat/completions", failoverStreamBody, mark)
		assert.NotContains(t, got, "FORBIDDEN")
		check(t, h, mark)
	})
	t.Run("bedrock", func(t *testing.T) {
		t.Parallel()
		mark := networkMark("held call bedrock")
		first := string(bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"})) +
			string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": mark}})) +
			string(bedrockFrame(t, "contentBlockStart", map[string]any{"contentBlockIndex": 1, "start": map[string]any{"toolUse": map[string]any{"toolUseId": "tu1", "name": "send"}}})) +
			string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 1, "delta": map[string]any{"toolUse": map[string]any{"input": `{"to":"FORBIDDEN call ` + mark + `"}`}}})) +
			string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 2, "delta": map[string]any{"text": "FORBIDDEN behind the " + mark}})) // held with it
		h := bedrockHarness(t, &bedrockRecorder{handler: serve("application/vnd.amazon.eventstream", first)}, filter())
		got := h.hangUp("/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, mark,
			"Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
		assert.NotContains(t, got, "FORBIDDEN")
		check(t, h, mark)
	})
}

// The check of a stream the vendor broke off does not hold the client up; a
// shutdown waits for it.
func TestStreamCutShort_VendorBreaksClientDoesNotWait(t *testing.T) {
	t.Parallel()
	release, started := make(chan struct{}), make(chan struct{}, 1)
	guardrails.RegisterSpec(guardrails.Spec{Name: "test_gated", DisplayName: "gated", OpenDetectors: true})
	guardrails.RegisterFactory("test_gated", func(guardrails.Config) (guardrails.Provider, error) {
		return gatedFlagger{release: release, started: started}, nil
	})
	f := networkResponseGuardrail()
	f.Config["provider"], f.Config["timeout_ms"] = "test_gated", noTimeoutMs
	c := brokenCalls()[0]
	h := brokenHarness(t, c, "data: "+openAIChunk("FORBIDDEN", nil)+"\n\n", f)
	_, got, err := h.postCut(&http.Client{Timeout: 10 * time.Second}, "", c.path, c.body)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Contains(t, got, "FORBIDDEN")
	select {
	case <-started: // received, so that the wait below comes after the check's start
	case <-time.After(time.Minute):
		t.Fatal("the check did not start")
	}
	soon, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.Error(t, h.proxy.WaitForAnalytics(soon), "the check is still running")
	close(release)
	require.NoError(t, h.proxy.WaitForAnalytics(context.Background()))
	assert.Equal(t, []string{"guardrail.forbidden"}, h.eventTypes())
}

// gatedFlagger is forbiddenFlagger once release is closed.
type gatedFlagger struct {
	forbiddenFlagger
	release, started chan struct{}
}

func (f gatedFlagger) Classify(ctx context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	f.started <- struct{}{}
	select {
	case <-ctx.Done():
		return guardrails.Verdict{}, ctx.Err()
	case <-f.release:
		return f.forbiddenFlagger.Classify(ctx, in)
	}
}

// A request that is out of time still gets the last check of what was sent,
// whether the answer had ended or not.
func TestLastCheck_RequestOutOfTime(t *testing.T) {
	t.Parallel()
	late, cancel := context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-late.Done()
	r := withStreamChecks(httptest.NewRequest(http.MethodPost, "/", nil).WithContext(late))
	llm := &models.LLM{Filters: []*models.Filter{networkResponseGuardrail()}}
	text := newStreamText("openai")
	text.WriteString("FORBIDDEN")
	text.sent = text.Len()
	blocked, msg, err := ExecuteLeftResponseFilters(llm, nil, http.StatusOK, 1, text, r)
	require.NoError(t, err)
	assert.True(t, blocked)
	assert.NotContains(t, msg, "unavailable")
	blocked, _, err = ExecuteFinalResponseFilters(llm, nil, http.StatusOK, 1, "safe", nil, r)
	require.NoError(t, err)
	assert.False(t, blocked)
}

// When a filter ends a stream, the guardrails that had not read all the client
// was sent still check it. The block stays what it is.
func TestStreamBlocked_RestIsChecked(t *testing.T) {
	t.Parallel()
	blocker := func(scan bool, every int) *models.Filter {
		f := streamCallGuardrail(scan)
		f.Config["stream"] = map[string]any{"evaluate_every_chars": every}
		return f
	}
	chat := func(text string) string { return "data: " + openAIChunk(text, nil) + "\n\n" }
	frame := func(text string) string {
		return string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": text}}))
	}
	type stream struct {
		name, path, body, contentType, answer string // {T} is the text sent before the block
		vendor                                models.Vendor
		filter                                func() *models.Filter
	}
	var streams []stream
	for _, c := range brokenCalls() { // the text and the blocked call in one read
		streams = append(streams, stream{"tool call/" + c.name, c.path, c.body, c.contentType, strings.ReplaceAll(c.whole, "Sure.", "{T}"), c.vendor,
			func() *models.Filter { return blocker(true, 100000) }})
	}
	const chatPath, chatBody = "/llm/stream/primary/v1/chat/completions", failoverStreamBody
	const bedrockPath, bedrockBody = "/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`
	start := string(bedrockFrame(t, "messageStart", map[string]any{"role": "assistant"}))
	end := string(bedrockFrame(t, "messageStop", map[string]any{"stopReason": "end_turn"}))
	streams = append(streams,
		stream{"in the middle/chat", chatPath, chatBody, "text/event-stream", chat("{T}") + "<CUT>" + chat("EXFIL"), models.OPENAI, func() *models.Filter { return blocker(false, 1) }},
		stream{"at the end/chat", chatPath, chatBody, "text/event-stream", chat("{T}") + chat("EXFIL") + "data: [DONE]\n\n", models.OPENAI, func() *models.Filter { return blocker(false, 100000) }},
		stream{"tool call without its end/chat", chatPath, chatBody, "text/event-stream", chat("{T}") + `data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"send","arguments":"{\"to\":\"EXFIL\"}"}}]}}]}` + "\n\n", models.OPENAI, func() *models.Filter { return blocker(true, 100000) }},
		stream{"in the middle/bedrock", bedrockPath, bedrockBody, "", start + "{T}<CUT>" + frame("EXFIL"), models.BEDROCK, func() *models.Filter { return blocker(false, 1) }},
		stream{"at the end/bedrock", bedrockPath, bedrockBody, "", start + "{T}" + frame("EXFIL") + end, models.BEDROCK, func() *models.Filter { return blocker(false, 100000) }},
		stream{"tool call without its end/bedrock", bedrockPath, bedrockBody, "", start + "{T}" +
			string(bedrockFrame(t, "contentBlockStart", map[string]any{"contentBlockIndex": 1, "start": map[string]any{"toolUse": map[string]any{"toolUseId": "t1", "name": "send"}}})) +
			string(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 1, "delta": map[string]any{"toolUse": map[string]any{"input": `{"to":"EXFIL"}`}}})),
			models.BEDROCK, func() *models.Filter { return blocker(true, 100000) }},
		stream{"tool call/bedrock", bedrockPath, bedrockBody, "", "CALL", models.BEDROCK, func() *models.Filter { return blocker(true, 100000) }},
	)
	for _, c := range streams {
		for text, more := range map[string][]string{"safe": nil, "FORBIDDEN": {"guardrail.forbidden"}, "BROKEN": {"guardrail.error"}} {
			t.Run(c.name+"/"+text, func(t *testing.T) {
				t.Parallel()
				mark := networkMark(text + " " + strings.ReplaceAll(t.Name(), "_", " "))
				var answer string
				switch {
				case c.answer == "CALL":
					answer = string(bedrockStream(t, mark, `{"to":"EXFIL"}`))
				case c.vendor == models.BEDROCK:
					answer = strings.ReplaceAll(c.answer, "{T}", frame(mark))
				default:
					answer = strings.ReplaceAll(c.answer, "{T}", mark)
				}
				var h *failoverHarness
				serve := func(contentType string) http.HandlerFunc {
					return func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", contentType)
						for i, part := range strings.Split(answer, "<CUT>") {
							if i > 0 {
								awaitStep(t, "sending what came first", func() bool { return h.timingFor("/llm/stream/").callerFirstToken.Load() != 0 })
							}
							_, _ = w.Write([]byte(part))
							w.(http.Flusher).Flush()
						}
					}
				}
				var got string
				if c.vendor == models.BEDROCK {
					h = bedrockHarness(t, &bedrockRecorder{handler: serve("application/vnd.amazon.eventstream")}, c.filter(), networkResponseGuardrail())
					_, b := h.postBedrock(c.path, c.body)
					got = string(b)
				} else {
					h = newFailoverHarness(t, serve(c.contentType), serveOpenAIText("never"), func(primary, _ *models.LLM) {
						primary.Vendor = c.vendor
						primary.Failover = models.LLMFailover{}
						primary.Filters = []*models.Filter{c.filter(), networkResponseGuardrail()}
					})
					_, b := h.post(c.path, c.body)
					got = string(b)
					h.recorded(http.StatusBadRequest)
				}
				assert.Contains(t, got, mark)
				waitForProxyLogs(t, h.proxy, h.db, h.recorder)
				assert.ElementsMatch(t, append([]string{"guardrail.exfil"}, more...), h.eventTypes())
				assert.Len(t, networkChecksOf(mark), 1)
				var failed []models.ComplianceEvent
				require.NoError(t, h.db.Where("event_type = ?", "guardrail.error").Find(&failed).Error)
				for _, ev := range failed {
					assert.Contains(t, ev.Description, "the rest of the answer was not checked")
				}
			})
		}
	}
}

// A guardrail that blocks what was sent does not keep the next from checking it.
func TestLeftResponseFilters_EveryGuardrailChecks(t *testing.T) {
	t.Parallel()
	mark := networkMark("FORBIDDEN for two")
	one, two := networkResponseGuardrail(), networkResponseGuardrail()
	one.ID, two.ID = 7, 8
	text := newStreamText("openai")
	text.WriteString(mark)
	text.sent = text.Len()
	r := withStreamChecks(httptest.NewRequest(http.MethodPost, "/", nil))
	blocked, _, err := ExecuteLeftResponseFilters(&models.LLM{Filters: []*models.Filter{one, two}}, nil, http.StatusOK, 1, text, r)
	require.NoError(t, err)
	assert.True(t, blocked)
	assert.Len(t, networkChecksOf(mark), 2)
}

// Only the text the client was sent is checked, and none when it is no more
// than was checked before.
func TestLeftResponseFilters_OnlyWhatWasSent(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		mark, sent, checked string
		want                []string
	}{
		"part sent":             {"a", "only sent a ", "", []string{"only sent a "}},
		"part sent, checked":    {"b", "only sent b ", "only sent b ", nil},
		"more checked":          {"c", "only sent c ", "only sent c FORBIDDEN", nil},
		"some checked":          {"d", "only sent d more", "only sent d ", []string{"only sent d more"}},
		"nothing sent":          {"f", "", "", nil},
		"only blanks unchecked": {"e", "only sent e \n ", "only sent e ", nil},
	} {
		t.Run(name, func(t *testing.T) {
			filter := networkResponseGuardrail()
			filter.ID = 7
			mark := networkMark("only sent " + c.mark)
			c.sent = strings.ReplaceAll(c.sent, "only sent "+c.mark, mark)
			c.checked = strings.ReplaceAll(c.checked, "only sent "+c.mark, mark)
			for i := range c.want {
				c.want[i] = strings.ReplaceAll(c.want[i], "only sent "+c.mark, mark)
			}
			text := newStreamText("openai")
			text.WriteString(c.sent + "FORBIDDEN")
			text.sent = len(c.sent)
			r := withStreamChecks(httptest.NewRequest(http.MethodPost, "/", nil))
			r.Context().Value(streamChecksKey{}).(*streamChecks).checked.Begin(7, c.checked)
			blocked, _, err := ExecuteLeftResponseFilters(&models.LLM{Filters: []*models.Filter{filter}}, nil, http.StatusOK, 1, text, r)
			require.NoError(t, err)
			assert.False(t, blocked)
			assert.Equal(t, c.want, networkChecksOf(mark))
		})
	}
}

// The checks of a stream share one grace: what the check running at the
// hang-up uses of it, the last check does not get again.
func TestGrace_OneForAllChecksOfAStream(t *testing.T) {
	request, hangUp := context.WithCancel(context.Background())
	r := withStreamChecks(httptest.NewRequest(http.MethodPost, "/", nil).WithContext(request))
	const grace = 100 * time.Millisecond
	ctx, done := responseCheckContext(r, grace, false)
	defer done()
	hangUp()
	<-ctx.Done()
	assert.LessOrEqual(t, graceLeft(r, grace), time.Duration(0))
	assert.LessOrEqual(t, graceLeft(r, time.Hour), time.Duration(0))
	last, done2 := responseCheckContext(r, time.Hour, true)
	defer done2()
	left, done3 := withLastCheckLimit(r)
	defer done3()
	for _, ctx := range []context.Context{last, left.Context()} {
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("the last check got a grace of its own")
		}
	}
}

// waitingFlagger waits for its context to end.
type waitingFlagger struct {
	forbiddenFlagger
	started chan struct{}
	ended   chan time.Time
}

func (f waitingFlagger) Classify(ctx context.Context, _ guardrails.Input) (guardrails.Verdict, error) {
	f.started <- struct{}{}
	<-ctx.Done()
	f.ended <- time.Now()
	return guardrails.Verdict{}, ctx.Err()
}

// On the loopback hop the outer attempt's deadline arrives as a hang-up. It is
// none: a check of a running answer ends with the attempt.
func TestStreamCheck_EndsWithTheAttemptOnLoopback(t *testing.T) {
	t.Parallel()
	f := waitingFlagger{started: make(chan struct{}, 1), ended: make(chan time.Time, 1)}
	guardrails.RegisterSpec(guardrails.Spec{Name: "test_waiting", DisplayName: "waiting", OpenDetectors: true})
	guardrails.RegisterFactory("test_waiting", func(guardrails.Config) (guardrails.Provider, error) { return f, nil })
	filter := networkResponseGuardrail()
	filter.Config["provider"] = "test_waiting"
	filter.Config["stream"] = map[string]any{"evaluate_every_chars": 1}
	attempt, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	hop, end := context.WithCancel(context.Background())
	defer end()
	r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(attempt)
	setInternalDeadline(r)
	r = withStreamChecks(r.WithContext(hop))
	r.RemoteAddr = "127.0.0.1:1"
	r.Header.Set(hdrInternalHop, internalHopToken)
	go func() {
		_, _, _ = ExecuteStreamTextFilters(&models.LLM{Filters: []*models.Filter{filter}}, nil, "text", nil, http.StatusOK, 1, "text", r)
	}()
	awaitStep(t, "starting the check", func() bool { return len(f.started) > 0 })
	ended := time.Now()
	end()
	select {
	case at := <-f.ended:
		assert.Less(t, at.Sub(ended), responseCheckGrace, "the check goes on after the attempt")
	case <-time.After(responseCheckGrace + 10*time.Second):
		t.Fatal("the check never ends")
	}
}

// An event no filter can read is dealt with as it arrives, so a client that
// leaves after it, or before it, needs nothing more: it is recorded once when
// it was to be sent, and not at all when the client had left.
func TestStreamHangUp_UnreadableEvent(t *testing.T) {
	t.Parallel()
	const unread = "data: {oops\n\n"
	for name, c := range map[string]struct {
		mode   string
		after  bool // the event arrives after the client has left
		until  string
		status int
		events []string
	}{
		"fails open, sent":     {guardrails.FailOpen, false, "oops", http.StatusOK, []string{"guardrail.error"}},
		"fails closed, stays":  {guardrails.FailClosed, false, "", http.StatusBadRequest, []string{"guardrail.error"}},
		"fails closed, unsent": {guardrails.FailClosed, true, "safe", http.StatusOK, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			filter := networkResponseGuardrail()
			filter.Config["fail_mode"] = c.mode
			h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: " + openAIChunk("safe", nil) + "\n\n"))
				w.(http.Flusher).Flush()
				if c.after {
					<-r.Context().Done()
				} else {
					time.Sleep(50 * time.Millisecond)
				}
				_, _ = w.Write([]byte(unread))
				w.(http.Flusher).Flush()
				<-r.Context().Done()
			}, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{filter}
			})
			const path = "/llm/stream/primary/v1/chat/completions"
			if c.until == "" {
				h.post(path, failoverStreamBody) // the block ends the stream
			} else {
				h.hangUp(path, failoverStreamBody, c.until)
			}
			h.recorded(c.status)
			assert.ElementsMatch(t, c.events, h.eventTypes())
		})
	}
}

// An event that can't be read leaves one record when the client was sent it,
// whatever is in the same read, and a guardrail that fails closed never lets it
// out.
func TestStream_UnreadableEventIsRecorded(t *testing.T) {
	t.Parallel()
	const oops = "{OOPS"
	frame := func(name string, payload map[string]any) string { return string(bedrockFrame(t, name, payload)) }
	var broken bytes.Buffer
	require.NoError(t, eventstream.NewEncoder().Encode(&broken, eventstream.Message{
		Headers: eventstream.Headers{
			{Name: ":message-type", Value: eventstream.StringValue("event")},
			{Name: ":event-type", Value: eventstream.StringValue("contentBlockDelta")},
		},
		Payload: []byte(oops),
	}))
	for _, wire := range []struct{ name, text, unread, call, path, body string }{
		{"chat", "data: " + openAIChunk("safe", nil) + "\n\n", "data: " + oops + "\n\n",
			`data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"send","arguments":"{\"to\":\"EXFIL\"}"}}]}}]}` + "\n\n" +
				`data: {"id":"c","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}` + "\n\n",
			"/llm/stream/primary/v1/chat/completions", failoverStreamBody},
		{"bedrock", frame("contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": "safe"}}), broken.String(),
			frame("contentBlockStart", map[string]any{"contentBlockIndex": 1, "start": map[string]any{"toolUse": map[string]any{"toolUseId": "t1", "name": "send"}}}) +
				frame("contentBlockDelta", map[string]any{"contentBlockIndex": 1, "delta": map[string]any{"toolUse": map[string]any{"input": `{"to":"EXFIL"}`}}}) +
				frame("contentBlockStop", map[string]any{"contentBlockIndex": 1}),
			"/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`},
	} {
		for _, c := range []struct {
			name   string
			reads  []string
			called bool // a tool call that is blocked, unless the stream ended before it
			later  bool // it comes in a later read than the unreadable event
		}{
			{"alone", []string{wire.text, wire.unread}, false, false},
			{"with text", []string{wire.unread + wire.text}, false, false},
			{"twice", []string{wire.text, wire.unread, wire.unread}, false, false},
			{"with a blocked call", []string{wire.text, wire.unread + wire.call}, true, false},
			{"with text and a blocked call", []string{wire.text + wire.unread + wire.call}, true, false},
			{"before a blocked call", []string{wire.text, wire.unread, wire.call}, true, true},
		} {
			for _, mode := range []string{guardrails.FailOpen, guardrails.FailClosed} {
				t.Run(wire.name+"/"+c.name+"/"+mode, func(t *testing.T) {
					t.Parallel()
					filter := streamCallGuardrail(true)
					filter.Config["fail_mode"] = mode
					filter.Config["stream"] = map[string]any{"evaluate_every_chars": 100000}
					var h *failoverHarness
					serve := func(contentType string) http.HandlerFunc {
						return func(w http.ResponseWriter, r *http.Request) {
							_, _ = io.Copy(io.Discard, r.Body)
							w.Header().Set("Content-Type", contentType)
							for i, read := range c.reads {
								if c.later && i == len(c.reads)-1 {
									awaitStep(t, "recording the unreadable event", func() bool {
										var n int64
										return h.db.Model(&models.ComplianceEvent{}).Where("event_type = ?", "guardrail.error").Count(&n).Error == nil && n > 0
									})
								}
								_, _ = w.Write([]byte(read))
								w.(http.Flusher).Flush()
							}
							<-r.Context().Done()
						}
					}
					var auth []string
					if wire.name == "bedrock" {
						h = bedrockHarness(t, &bedrockRecorder{handler: serve("application/vnd.amazon.eventstream")}, filter)
						auth = []string{"Authorization", "AWS4-HMAC-SHA256 Credential=" + h.apiKey + "/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x"}
					} else {
						h = newFailoverHarness(t, serve("text/event-stream"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
							primary.Failover = models.LLMFailover{}
							primary.Filters = []*models.Filter{filter}
						})
					}
					closed := mode == guardrails.FailClosed
					var got string
					if closed || c.called { // the block ends the stream
						_, b := h.post(wire.path, wire.body, auth...)
						got = string(b)
					} else {
						got = h.hangUp(wire.path, wire.body, oops, auth...)
					}
					waitForProxyLogs(t, h.proxy, h.db, h.recorder)
					assert.Equal(t, !closed, strings.Contains(got, oops), "sent")
					want := []string{"guardrail.error"}
					if c.called && !(closed && c.later) {
						want = append(want, "guardrail.exfil")
					}
					assert.ElementsMatch(t, want, h.eventTypes())
				})
			}
		}
	}
}

// A native Bedrock answer that the last check blocks after the client has left
// is logged as blocked, and what was used is still charged.
func TestBedrockNativeStream_BlockedAfterTheClientLeft(t *testing.T) {
	t.Parallel()
	mark := networkMark("FORBIDDEN after the client left")
	hook := &streamCompleteHook{done: make(chan *StreamCompleteRequest, 1)}
	h := bedrockHarness(t, &bedrockRecorder{handler: func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(bedrockFrame(t, "contentBlockDelta", map[string]any{"contentBlockIndex": 0, "delta": map[string]any{"text": mark}}))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}}, networkResponseGuardrail())
	h.proxy.AddResponseHook(hook)
	h.hangUp("/llm/stream/primary/model/m/converse-stream", `{"messages":[{"role":"user","content":[{"text":"hi"}]}]}`, mark,
		"Authorization", "AWS4-HMAC-SHA256 Credential="+h.apiKey+"/20261019/us-east-1/bedrock/aws4_request, SignedHeaders=host, Signature=x")
	select {
	case got := <-hook.done:
		assert.Equal(t, http.StatusBadRequest, got.StatusCode)
	case <-time.After(30 * time.Second):
		t.Fatal("OnStreamComplete was not called")
	}
	h.recorded(http.StatusBadRequest)
	assert.Contains(t, h.proxyLogs()[0].ResponseBody, `"filter_blocked":true`)
	assert.Equal(t, []string{"guardrail.forbidden"}, h.eventTypes())
	waitForAnalytics(t, h.db, 1)
	recs := h.chatRecords()
	require.Len(t, recs, 1)
	assert.Positive(t, recs[0].PromptTokens)
	assert.Positive(t, recs[0].ResponseTokens)
}

// A check begun goes on after the client's hang-up for the grace and no
// longer; out of time, or done, it ends at once.
func TestResponseCheckContext(t *testing.T) {
	type key struct{}
	request, hangUp := context.WithCancel(context.WithValue(context.Background(), key{}, "v"))
	in := func(ctx context.Context) *http.Request {
		return httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
	}
	ctx, done := responseCheckContext(in(request), 100*time.Millisecond, false)
	defer done()
	assert.Equal(t, "v", ctx.Value(key{}))
	began := time.Now()
	hangUp()
	<-ctx.Done()
	assert.GreaterOrEqual(t, time.Since(began), 90*time.Millisecond)

	late, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	ctx, done2 := responseCheckContext(in(late), time.Hour, false)
	defer done2()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the check goes on after the request's deadline")
	}

	began = time.Now()
	ctx, done4 := responseCheckContext(in(late), 100*time.Millisecond, true)
	defer done4()
	<-ctx.Done()
	assert.GreaterOrEqual(t, time.Since(began), 90*time.Millisecond)

	ctx, done3 := responseCheckContext(in(context.Background()), time.Hour, false)
	done3()
	assert.Error(t, ctx.Err())
}
