package proxy

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/declared"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	ledgercapture "github.com/TykTechnologies/midsommar/v2/pkg/contextledger/capture"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
)

// ledgerRows installs a ledger recorder for the test. The returned function
// closes it and gives the rows of every call the harness has answered.
func ledgerRows(t *testing.T, h *failoverHarness) func() []*ledgercapture.Entry {
	t.Helper()
	var entries []*ledgercapture.Entry
	r := ledgercapture.New(func(e *ledgercapture.Entry) bool { entries = append(entries, e); return true },
		ledgercapture.Options{Workers: 1})
	key, err := contextledger.NewKey(1, []byte(strings.Repeat("k", contextledger.KeySize)))
	require.NoError(t, err)
	r.SetKey(key, 3)
	r.SetToolPins(true)
	ledgercapture.Install(r)
	t.Cleanup(func() { ledgercapture.Install(nil); _ = r.Close(context.Background()) })
	return func() []*ledgercapture.Entry {
		// The client has its response before the handler starts the analysis.
		require.Eventually(t, func() bool { return h.inFlight.Load() == 0 }, 10*time.Second, time.Millisecond)
		h.proxy.waitForAnalyzers()
		require.NoError(t, r.Close(context.Background()))
		return entries
	}
}

const (
	ledgerBody  = `{"model":"claude-x","max_tokens":9,"system":"You are an agent.","messages":[{"role":"user","content":"MASKME please"}]}`
	ledgerAgent = "0000000000000a11"
)

var ledgerStreamBody = `{"stream":true,` + ledgerBody[1:]

var claudeCodeHeaders = []string{"User-Agent", "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id", callSession,
	"X-Claude-Code-Agent-Id", ledgerAgent, "X-Claude-Code-Prompt-Id", callTurn}

// serveClaude answers with text, streamed when asked to.
func serveClaude(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		const usage = `"usage":{"input_tokens":6,"cache_read_input_tokens":40,"cache_creation_input_tokens":20,"output_tokens":5}`
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"`+text+`"}],"stop_reason":"end_turn",`+usage+`}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []string{
			`{"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[],` + usage + `}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text[:2] + `"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text[2:] + `"}}`,
			`{"type":"content_block_stop","index":0}`,
			`{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`,
			`{"type":"message_stop"}`,
		} {
			_, _ = io.WriteString(w, "data: "+e+"\n\n")
		}
	}
}

func ledgerHarness(t *testing.T, serve http.HandlerFunc, filters ...*models.Filter) *failoverHarness {
	return newFailoverHarness(t, serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor, primary.DefaultModel = models.ANTHROPIC, "claude-x"
		primary.Failover = models.LLMFailover{}
		primary.Filters = filters
	})
}

func TestLedger_NativeCalls(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	rows := ledgerRows(t, h)
	start := time.Now()
	var requestIDs []string
	for _, c := range [][2]string{
		{"/llm/call/primary/v1/messages", ledgerBody}, {"/llm/rest/primary/v1/messages", ledgerBody},
		{"/llm/call/primary/v1/messages", ledgerStreamBody}, {"/llm/stream/primary/v1/messages", ledgerStreamBody},
	} {
		resp, body := h.post(c[0], c[1], claudeCodeHeaders...)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
		requestIDs = append(requestIDs, resp.Header.Get(requestid.Header))
		require.Eventually(t, func() bool { return h.inFlight.Load() == 0 }, 10*time.Second, time.Millisecond)
		h.proxy.waitForAnalyzers() // the calls in their order
	}
	entries := rows()
	require.Len(t, entries, 4)
	for i, e := range entries {
		call := e.Call
		assert.Equal(t, requestIDs[i], call.RequestID)
		assert.NotEmpty(t, call.RequestID)
		assert.Equal(t, h.app.ID, call.AppID)
		assert.Equal(t, callSession, call.SessionID)
		assert.Equal(t, ledgerAgent, call.ThreadID)
		assert.Equal(t, callTurn, call.TurnID)
		assert.Equal(t, h.primary.ID, call.LLMID)
		assert.Equal(t, "claude-x", call.Model)
		assert.Equal(t, contextledger.FormatAnthropic, call.WireFormat)
		assert.Equal(t, uint(3), call.TaxonomyVersionID)
		assert.Equal(t, []int64{6, 40, 20, 5}, []int64{call.UncachedTokens, call.CacheReadTokens, call.CacheWriteTokens, call.OutputTokens})
		assert.WithinRange(t, call.CalledAt, start.Add(-time.Second), time.Now())
		assert.Nil(t, call.ChainHashReceived, "nothing changed the body")
		last := e.Blocks[len(e.Blocks)-1]
		assert.Equal(t, contextledger.PartOutput, last.Part)
		assert.Equal(t, "hello", last.Content.Body)
		assert.Equal(t, i == 0, call.Delta == contextledger.DeltaFirst)
	}
}

// A call's tool definitions come with the agent that has them and its span.
func TestLedger_ToolDefinitions(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	rows := ledgerRows(t, h)
	resp, body := h.post("/llm/call/primary/v1/messages", `{"tools":[{"name":"mcp__my_server__tool","description":"d"}],`+ledgerBody[1:], claudeCodeHeaders...)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	entries := rows()
	require.Len(t, entries, 1)
	e := entries[0]
	require.Len(t, e.Tools, 1)
	assert.Equal(t, []string{"my_server", "tool"}, []string{e.Tools[0].Server, e.Tools[0].Tool})
	assert.Equal(t, "claude_code", e.AgentType)
	assert.Contains(t, []int{0, 8}, len(e.SpanID))
	assert.Empty(t, ledgerAgentType(strings.Repeat("x", 65)))
}

// The definitions come with what an erasure finds their call by: the ids agent
// tracing has, also when the ledger has another session, and with tracing off the
// subject only. An unsafe value is stored as the trace stores it.
func TestLedger_CallerOfToolDefinitions(t *testing.T) {
	long := strings.Repeat("u", 300)
	for name, c := range map[string]struct {
		tracing bool
		body    string
		headers []string
		want    models.IntegrityCaller
	}{
		"off":           {false, "", []string{"X-Tyk-Session-Id", "mine-1", "X-Tyk-User-Id", "jane"}, models.IntegrityCaller{}},
		"same session":  {true, "", nil, models.IntegrityCaller{TraceSession: callSession}},
		"other session": {true, "", []string{"X-Tyk-Session-Id", "mine-1", "X-Tyk-User-Id", "jane"}, models.IntegrityCaller{TraceSession: "mine-1", EndUser: "jane"}},
		"in the body":   {true, `"metadata":{"session_id":"mine-2"},"user":"joe",`, nil, models.IntegrityCaller{TraceSession: "mine-2", EndUser: "joe"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := ledgerHarness(t, serveClaude("hello"))
			if c.tracing {
				withCapture(t)
				declared.SetDefault(agentTraceDefaults())
				t.Cleanup(func() { declared.SetDefault(nil) })
			}
			rows := ledgerRows(t, h)
			resp, body := h.post("/llm/call/primary/v1/messages", `{"tools":[{"name":"Read"}],`+c.body+ledgerBody[1:], append(slices.Clone(claudeCodeHeaders), c.headers...)...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			resp, body = h.post("/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			entries := rows()
			require.Len(t, entries, 2)
			for _, e := range entries {
				want := c.want
				if len(e.Tools) == 0 {
					want = models.IntegrityCaller{}
				}
				assert.Equal(t, want, e.IntegrityCaller)
			}
		})
	}
	assert.Equal(t, models.IntegrityCaller{OnBehalfOf: models.BoundTraceIdentity(long)}, ledgerCaller(t.Context(), long, nil)())
}

// A declared agent type has the tool definitions of the type it names.
func TestLedger_ToolDefinitionsOfADeclaredAgent(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	rows := ledgerRows(t, h)
	resp, body := h.post("/llm/call/primary/v1/messages", `{"tools":[{"name":"Read"}],`+ledgerBody[1:],
		append(slices.Clone(claudeCodeHeaders), authidentity.HeaderAgentType, "claude-code")...)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	entries := rows()
	require.Len(t, entries, 1)
	assert.Equal(t, models.AgentTypeClaudeCode, entries[0].AgentType)
}

// A client that signed in can't have its tool definitions kept under another
// agent type by declaring one.
func TestLedger_ToolDefinitionsOfASignedInAgent(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	bearer, _ := h.issueSignInToken()
	rows := ledgerRows(t, h)
	headers := append(signInBearer(bearer), authidentity.HeaderSessionID, callSession, "User-Agent", "codex_cli_rs/0.150.0", authidentity.HeaderAgentType, "codex")
	resp, body := h.post("/llm/call/primary/v1/messages", `{"tools":[{"name":"Read"}],`+ledgerBody[1:], headers...)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	entries := rows()
	require.Len(t, entries, 1)
	require.Len(t, entries[0].Tools, 1)
	assert.Equal(t, models.AgentTypeClaudeCode, entries[0].AgentType)
}

// Tokens the gateway estimated, a negative or huge count, a failed call, another API
// and a call without a session leave no row.
func TestLedger_NoRow(t *testing.T) {
	noUsage := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Once upon a time\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}
	counts := func(input, output int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":%d,"cache_read_input_tokens":40,"output_tokens":%d}}`, input, output)
		}
	}
	session := []string{"X-Tyk-Session-Id", "mine"}
	for name, tc := range map[string]struct {
		serve      http.HandlerFunc
		vendor     models.Vendor
		path, body string
		headers    []string
		status     int
	}{
		"no session":      {serveClaude("hello"), models.ANTHROPIC, "/llm/call/primary/v1/messages", ledgerBody, nil, 200},
		"vendor error":    {serveStatus(500), models.ANTHROPIC, "/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders, 500},
		"estimated usage": {noUsage, models.OPENAI, "/llm/stream/primary/v1/chat/completions", failoverStreamBody, session, 200},
		"negative input":  {counts(-6, 5), models.ANTHROPIC, "/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders, 200},
		"huge input":      {counts(math.MaxInt64, 5), models.ANTHROPIC, "/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders, 200},
		"huge sum":        {counts(math.MaxInt32, 5), models.ANTHROPIC, "/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders, 200},
		"huge output":     {counts(6, math.MaxInt32+1), models.ANTHROPIC, "/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders, 200},
		"negative output": {counts(6, -5), models.ANTHROPIC, "/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders, 200},
	} {
		t.Run(name, func(t *testing.T) {
			h := newFailoverHarness(t, tc.serve, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor, primary.Failover = tc.vendor, models.LLMFailover{}
				if tc.vendor == models.ANTHROPIC {
					primary.DefaultModel = "claude-x"
				}
			})
			rows := ledgerRows(t, h)
			resp, body := h.post(tc.path, tc.body, tc.headers...)
			require.Equal(t, tc.status, resp.StatusCode, string(body))
			assert.Empty(t, rows())
			assert.Eventually(t, func() bool { return len(h.proxyLogs()) > 0 }, 10*time.Second, 5*time.Millisecond, "the call was analyzed")
		})
	}
}

// sessionRequest is a call of a coding agent with a known session.
func sessionRequest(session string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/messages", nil)
	return r.WithContext(authidentity.With(r.Context(), &authidentity.Identity{IdentityContext: authidentity.IdentityContext{SessionID: session}}))
}

// takingHandler does with a record what a handler may once it has it.
type takingHandler struct{ analytics.AnalyticsHandler }

func (takingHandler) RecordExchange(_ context.Context, _ *models.ProxyLog, rec *models.LLMChatRecord) {
	*rec = models.LLMChatRecord{}
}

// The analytics handler owns the chat record once it has it.
func TestLedger_ReadsTheRecordBeforeItsHandOff(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	rows := ledgerRows(t, h)
	r := sessionRequest("s")
	r = r.WithContext(analytics.WithHandler(r.Context(), takingHandler{h.recorder}))
	answer := []byte(`{"type":"message","role":"assistant","model":"claude-x","content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":6,"output_tokens":5}}`)
	AnalyzeResponse(h.service, h.primary, h.app, http.StatusOK, answer, []byte(ledgerBody), r)
	entries := rows()
	require.Len(t, entries, 1)
	assert.Equal(t, "s", entries[0].Call.SessionID)
	assert.Equal(t, []int64{6, 5}, []int64{entries[0].Call.UncachedTokens, entries[0].Call.OutputTokens})
}

// A judge's call is recorded with its own interaction type and never passes the
// proxy. Even one that names the session has no row.
func TestLedger_JudgeHasNoRow(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	rows := ledgerRows(t, h)
	answer := []byte(`{"content":[{"type":"text","text":"ok"}]}`)
	for _, kind := range []models.InteractionType{models.GuardrailJudgeInteraction, models.ProxyInteraction} {
		recordLedgerCall(sessionRequest(string(kind)), h.primary, &models.LLMChatRecord{InteractionType: kind, PromptTokens: 1}, 200, []byte(ledgerBody), answer)
	}
	entries := rows()
	require.Len(t, entries, 1)
	assert.Equal(t, string(models.ProxyInteraction), entries[0].Call.SessionID)
}

// Without the vendor's usage, or with a prompt stored at the vendor, the ledger
// could not account for the input.
func TestLedger_InputTheGatewayCannotSee(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	rows := ledgerRows(t, h)
	answer := []byte(`{"content":[{"type":"text","text":"ok"}]}`)
	for _, rec := range []models.LLMChatRecord{
		{Name: "no usage"},
		{Name: "stored prompt", PromptTokens: 1, RequestedModel: "arn:aws:bedrock:us-east-1:123456789012:prompt/ABCDEFGHIJ:1"},
		{Name: "all cached", CacheReadPromptTokens: 1},
		{Name: "profile", PromptTokens: 1, RequestedModel: "arn:aws:bedrock:us-east-1:123456789012:inference-profile/us.anthropic.claude-x"},
	} {
		rec.InteractionType = models.ProxyInteraction
		recordLedgerCall(sessionRequest("s"), h.primary, &rec, 200, []byte(ledgerBody), answer)
	}
	var got []string
	for _, e := range rows() {
		got = append(got, e.Call.Model)
	}
	assert.Equal(t, []string{"all cached", "profile"}, got)
}

func TestLedger_RefusedResponse(t *testing.T) {
	for name, body := range map[string]string{"buffered": ledgerBody, "streamed": ledgerStreamBody} {
		t.Run(name, func(t *testing.T) {
			h := ledgerHarness(t, serveClaude("FORBIDDEN text"), forbiddenResponseGuardrail())
			rows := ledgerRows(t, h)
			_, got := h.post("/llm/call/primary/v1/messages", body, claudeCodeHeaders...)
			require.NotContains(t, string(got), "FORBIDDEN text")
			require.Contains(t, string(got), "Response blocked")
			assert.Empty(t, rows())
		})
	}
}

// masker replaces MASKME in any text.
type masker struct{}

func (masker) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{Redacts: true} }

func (masker) Classify(_ context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	v := guardrails.Verdict{Rewritten: map[int]string{}}
	for _, s := range in.Segments {
		if text := strings.ReplaceAll(s.Text, "MASKME", "[masked]"); text != s.Text {
			v.Flagged, v.Rewritten[s.Index] = true, text
			v.Findings = append(v.Findings, guardrails.Finding{Detector: "mask", Score: 1, SegmentIndex: s.Index})
		}
	}
	return v, nil
}

var registerMask sync.Once

func maskFilter() *models.Filter {
	registerMask.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "test_mask", DisplayName: "mask", OpenDetectors: true, Redacts: true})
		guardrails.RegisterFactory("test_mask", func(guardrails.Config) (guardrails.Provider, error) { return masker{}, nil })
	})
	return &models.Filter{Name: "mask", Kind: models.FilterKindGuardrail, Config: models.JSONMap{
		"provider": "test_mask", "detectors": []any{map[string]any{"name": "mask"}}, "on_detect": "redact",
	}}
}

// The rows hold what went to the vendor; the call keeps the digests of what the
// caller sent.
func TestLedger_FilteredRequest(t *testing.T) {
	mask := maskFilter()
	for name, tc := range map[string]struct{ path, body string }{
		"buffered": {"/llm/call/primary/v1/messages", ledgerBody},
		"streamed": {"/llm/stream/primary/v1/messages", ledgerStreamBody},
	} {
		t.Run(name, func(t *testing.T) {
			h := ledgerHarness(t, serveClaude("hello"), mask)
			rows := ledgerRows(t, h)
			resp, body := h.post(tc.path, tc.body, claudeCodeHeaders...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			entries := rows()
			require.Len(t, entries, 1)
			call := entries[0].Call
			assert.NotNil(t, call.ChainHashReceived)
			assert.NotEqual(t, call.ChainHash, call.ChainHashReceived)
			assert.Nil(t, call.StaticDigestReceived, "the system prompt went on as it came")
			for _, b := range entries[0].Blocks {
				assert.NotContains(t, b.Content.Body, "MASKME")
			}
			assert.Contains(t, entries[0].Blocks[1].Content.Body, "[masked]")
		})
	}
}

func TestKeepReceivedBody(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	assert.Same(t, r, KeepReceivedBody(r, []byte("a"), []byte("b")), "no ledger")

	h := ledgerHarness(t, serveClaude("hello"))
	ledgerRows(t, h)
	assert.Same(t, r, KeepReceivedBody(r, []byte("a"), []byte("a")), "no change")
	r = KeepReceivedBody(r, []byte("a"), []byte("b"))
	r = KeepReceivedBody(r, []byte("b"), []byte("c"))
	assert.Equal(t, "a", string(ReceivedBody(r)), "what the caller sent, not what an earlier filter made of it")
}

func TestLedgerFormat(t *testing.T) {
	for path, want := range map[string]string{
		"/llm/call/x/v1/chat/completions":                      contextledger.FormatOpenAI,
		"/llm/call/x/openai/deployments/d/chat/completions":    contextledger.FormatOpenAI,
		"/llm/stream/x/v1/responses":                           contextledger.FormatOpenAIResponses,
		"/llm/call/x/v1/messages":                              contextledger.FormatAnthropic,
		"/llm/call/x/v1/messages/":                             contextledger.FormatAnthropic,
		"/llm/call/x/v1beta/models/g:generateContent":          contextledger.FormatGoogleAI,
		"/llm/call/x/v1beta/models/g:streamGenerateContent":    contextledger.FormatGoogleAI,
		"/v1/publishers/anthropic/models/c@1:rawPredict":       contextledger.FormatAnthropic,
		"/v1/publishers/anthropic/models/c:streamRawPredict":   contextledger.FormatAnthropic,
		"/v1/publishers/mistralai/models/m:rawPredict":         "",
		"/llm/call/x/v1/messages/count_tokens":                 "",
		"/llm/call/x/v1/messages/batches":                      "",
		"/llm/call/x/v1/responses/compact":                     "",
		"/llm/call/x/v1beta/models/g:countTokens":              "",
		"/llm/call/x/v1/embeddings":                            "",
		"/llm/call/x/model/anthropic.claude-x:0/invoke":        "",
		"/llm/call/x/model/anthropic.claude-x/converse-stream": "",
	} {
		assert.Equal(t, want, ledgerFormat(path), path)
	}
}

// A sink that is stuck holds up neither responses nor the analytics.
func TestLedger_StuckSink(t *testing.T) {
	h := ledgerHarness(t, serveClaude("hello"))
	release := make(chan struct{})
	r := ledgercapture.New(func(*ledgercapture.Entry) bool { <-release; return true }, ledgercapture.Options{Workers: 1})
	key, err := contextledger.NewKey(1, []byte(strings.Repeat("k", contextledger.KeySize)))
	require.NoError(t, err)
	r.SetKey(key, 0)
	ledgercapture.Install(r)
	t.Cleanup(func() { ledgercapture.Install(nil); _ = r.Close(context.Background()) })
	defer close(release)
	for range 5 {
		resp, body := h.post("/llm/call/primary/v1/messages", ledgerBody, claudeCodeHeaders...)
		require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	}
	h.proxy.waitForAnalyzers()
	assert.Len(t, waitForLogs(t, h, 5), 5)
}

// What the ledger adds to a request before its response: comparing the bodies
// around the filters. The rest runs after it.
func BenchmarkKeepReceivedBody(b *testing.B) {
	rec := ledgercapture.New(func(*ledgercapture.Entry) bool { return true }, ledgercapture.Options{Workers: 1})
	key, err := contextledger.NewKey(1, []byte(strings.Repeat("k", contextledger.KeySize)))
	require.NoError(b, err)
	rec.SetKey(key, 0)
	ledgercapture.Install(rec)
	b.Cleanup(func() { ledgercapture.Install(nil); _ = rec.Close(context.Background()) })
	before := []byte(strings.Repeat("x", 740<<10))
	after := []byte(strings.Repeat("x", 740<<10))
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	for b.Loop() {
		KeepReceivedBody(r, before, after)
	}
}

// Of a streamed answer's events only a few are held at a time, however many it
// has, and all are read.
func TestEventPayloads(t *testing.T) {
	const size, most = 4 << 20, 16 << 20
	heap := func() int64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	for i, c := range []struct{ start, event, end string }{
		{"data: {}\n\n", "\n\n", ""}, {"", "data:\n\n", ""}, {"", "data: {}\n\n", "data: {}"}, {"[", "{},", "{}]"},
	} {
		n := size / len(c.event)
		body := []byte(c.start + strings.Repeat(c.event, n) + c.end)
		before, events := heap(), 0
		for range eventPayloads(body) {
			if events++; events == n/2 {
				assert.Less(t, heap()-before, int64(most), "%d", i)
			}
		}
		assert.GreaterOrEqual(t, events, n, "%d", i)
		runtime.KeepAlive(body)
	}
	long := strings.Repeat("a", 100<<10) // longer than a chunk
	assert.Equal(t, []string{"1", long, "2"}, func() (out []string) {
		for data := range eventPayloads([]byte("data: 1\n\ndata: " + long + "\n\ndata: 2")) {
			out = append(out, string(data))
		}
		return out
	}())
}

// An answer over the ledger's limits reaches the client as the vendor sent it;
// the ledger has no row for it.
func TestLedger_AnswerOverTheLimit(t *testing.T) {
	metrics.Init()
	var sent strings.Builder
	h := ledgerHarness(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		sent.Reset()
		out := io.MultiWriter(w, &sent)
		const usage = `"usage":{"input_tokens":6,"output_tokens":5}`
		_, _ = io.WriteString(out, `data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","model":"claude-x","content":[],`+usage+"}}\n\n")
		for i := range contextledger.MaxBlocks + 1 {
			_, _ = fmt.Fprintf(out, "data: {\"type\":\"content_block_start\",\"index\":%d,\"content_block\":{\"type\":\"text\",\"text\":\"a\"}}\n\n", i)
		}
		_, _ = io.WriteString(out, `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}`+"\n\ndata: {\"type\":\"message_stop\"}\n\n")
	})
	rows := ledgerRows(t, h)
	count := func() float64 { return scrapeMetric(t, "aistudio_ledger_calls_total", "outcome", "too_large") }
	before := count()
	resp, body := h.post("/llm/stream/primary/v1/messages", ledgerStreamBody, claudeCodeHeaders...)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.True(t, sent.String() == string(body), "%d bytes sent, %d received", sent.Len(), len(body))
	assert.Eventually(t, func() bool { return count() == before+1 }, 10*time.Second, 5*time.Millisecond, "the call was read")
	assert.Empty(t, rows())
}
