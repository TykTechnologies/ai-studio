package proxy

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident/agentspan"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/declared"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
)

// agentTraceDefaults is the extractor with the default configuration
// (config.AgentTracing: CompatHeaders, HarnessSessionHeaders).
func agentTraceDefaults() *declared.Extractor {
	return declared.New(declared.Options{
		CompatFamilies: []string{declared.FamilyHelicone, declared.FamilyPortkey, declared.FamilyOpenRouter, declared.FamilyBifrost,
			declared.FamilyAgentRouter, declared.FamilyCloudflare, declared.FamilyAgentCore, declared.FamilyMCPSession},
		Harness: []string{declared.HarnessClaudeCode, declared.HarnessCodexCLI, declared.HarnessOpenCode},
	})
}

// liveAgentSpan is the live LLM span's string attributes for a request with
// headers h, authenticated by the real middleware, and what agent tracing
// reads from the same request. The trace export writes that session id as
// gen_ai.conversation.id.
func liveAgentSpan(t *testing.T, cv *CredentialValidator, key string, h http.Header) (map[string]string, agenttrace.DeclaredContext) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
	req.Header = h.Clone()
	req.Header.Set("Authorization", "Bearer "+key)
	got := map[string]string{}
	rr := httptest.NewRecorder()
	cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, kv := range liveSpanAttributes(r, &models.LLM{Vendor: models.OPENAI, DefaultModel: "gpt-4o"}) {
			got[string(kv.Key)] = kv.Value.Emit()
		}
		w.WriteHeader(http.StatusTeapot)
	})).ServeHTTP(rr, req)
	require.Equal(t, http.StatusTeapot, rr.Code, rr.Body.String())
	return got, agentTraceDefaults().Headers(h, declared.BodyLLM, nil).Declared
}

// Every recorded harness request gets its session attributes on the live
// span, and the ids agree with the agent trace of the same call, but for two
// known differences: OpenCode v2 sub-agents, and Copilot, which tracing does
// not know.
func TestAgentSpan_RecordedHarnesses(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	files, err := filepath.Glob("../testdata/agent_tracing/harness/*/*.jsonl")
	require.NoError(t, err)

	agents := map[string]string{"claude-code": agentident.ClaudeCode, "codex-cli": agentident.Codex, "opencode": agentident.OpenCode, "goose": agentident.Goose,
		"copilot-cli": agentident.Copilot}
	seen := map[string]map[string]int{} // agent type: attribute: requests
	opencodeV2Subagents := 0
	for _, file := range files {
		dir := filepath.Base(filepath.Dir(file))
		agent, known := agents[strings.TrimRight(dir, "0123456789.-")]
		require.True(t, known, "%s: say in agents which agent type it is", dir)
		f, err := os.Open(file)
		require.NoError(t, err)
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		for n := 1; sc.Scan(); n++ {
			var rec struct {
				Headers map[string]string `json:"headers"`
			}
			require.NoError(t, json.Unmarshal(sc.Bytes(), &rec))
			hdr := http.Header{}
			for k, v := range rec.Headers {
				hdr.Set(k, v)
			}
			got, trace := liveAgentSpan(t, h.proxy.credValidator, h.apiKey, hdr)
			at := fmt.Sprintf("%s:%d", file, n)
			assert.Equal(t, agent, got[identityspan.AttrAgentTypeID], at)
			for name, want := range sentSessionValues(t, agent, hdr) {
				assert.Equal(t, want, got[name], "%s: %s", at, name)
			}
			if seen[agent] == nil {
				seen[agent] = map[string]int{}
			}
			for _, name := range agentSpanNames {
				if got[name] != "" {
					seen[agent][name]++
				}
			}

			session := got[identityspan.AttrConversationID]
			assert.NotEmpty(t, session, at)
			if strings.HasPrefix(dir, "opencode-2.") && got[agentspan.AttrParentSessionID] != "" {
				opencodeV2Subagents++ // TestAgentSpan_KnownDifference_OpenCodeV2Subagent
				assert.Equal(t, trace.SessionID, got[agentspan.AttrParentSessionID], at)
			} else if agent == agentident.Copilot {
				// Tracing reads the header only if AGENT_TRACING_HARNESS_SESSION_HEADERS names it.
				assert.Equal(t, hdr.Get("X-Client-Session-Id"), session, at)
				assert.Empty(t, trace.SessionID, at)
			} else {
				assert.Equal(t, trace.SessionID, session, at)
			}
			if trace.SubAgentID != "" {
				assert.Equal(t, trace.SubAgentID, got[agentspan.AttrSubagentID], at)
			}
		}
		require.NoError(t, sc.Err())
		require.NoError(t, f.Close())
	}

	assert.Positive(t, opencodeV2Subagents)
	has := func(agent string) (out []string) {
		for _, name := range agentSpanNames {
			if seen[agent][name] > 0 {
				out = append(out, name)
			}
		}
		return out
	}
	assert.Equal(t, []string{agentspan.AttrTurnID, agentspan.AttrSubagentID, agentspan.AttrRequestClass, agentspan.AttrAutonomy}, has(agentident.ClaudeCode))
	assert.Equal(t, []string{agentspan.AttrTurnID, agentspan.AttrSubagentID, agentspan.AttrRequestClass, agentspan.AttrAutonomy}, has(agentident.Codex))
	assert.Equal(t, []string{agentspan.AttrParentSessionID, agentspan.AttrRequestClass}, has(agentident.OpenCode))
	assert.Empty(t, has(agentident.Goose))
	assert.Empty(t, has(agentident.Copilot))
}

// sentSessionValues are the ids the recorded headers hold for the session
// attributes, empty for one that is not sent, and the request class if sent.
func sentSessionValues(t *testing.T, agent string, h http.Header) map[string]string {
	t.Helper()
	want := map[string]string{agentspan.AttrTurnID: "", agentspan.AttrParentSessionID: "", agentspan.AttrSubagentID: ""}
	switch agent {
	case agentident.ClaudeCode:
		want[agentspan.AttrTurnID] = h.Get("X-Claude-Code-Prompt-Id")
		want[agentspan.AttrSubagentID] = h.Get("X-Claude-Code-Agent-Id")
		if class := h.Get("X-Claude-Code-Request-Class"); class != "" {
			want[agentspan.AttrRequestClass] = class
		}
	case agentident.Codex:
		var m struct {
			TurnID     string `json:"turn_id"`
			RootTurnID string `json:"root_turn_id"`
		}
		if meta := h.Get("X-Codex-Turn-Metadata"); meta != "" {
			require.NoError(t, json.Unmarshal([]byte(meta), &m))
		}
		want[agentspan.AttrTurnID] = cmp.Or(m.RootTurnID, m.TurnID)
		if thread := h.Get("Thread-Id"); thread != h.Get("Session-Id") {
			want[agentspan.AttrSubagentID] = thread
		}
	case agentident.OpenCode:
		want[agentspan.AttrParentSessionID] = h.Get("X-Opencode-Parent-Session-Id")
	}
	return want
}

var agentSpanNames = []string{agentspan.AttrTurnID, agentspan.AttrParentSessionID, agentspan.AttrSubagentID, agentspan.AttrRequestClass, agentspan.AttrAutonomy}

// conversationIDs are the live span's gen_ai.conversation.id, the one agent
// tracing reads from the same request, and the live span's parent session.
func conversationIDs(t *testing.T, kv ...string) (live, trace, parent string) {
	t.Helper()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	hdr := http.Header{}
	for i := 0; i < len(kv); i += 2 {
		hdr.Set(kv[i], kv[i+1])
	}
	got, d := liveAgentSpan(t, h.proxy.credValidator, h.apiKey, hdr)
	return got[identityspan.AttrConversationID], d.SessionID, got[agentspan.AttrParentSessionID]
}

func TestAgentSpan_ConversationIDIsTheTraces(t *testing.T) {
	live, trace, _ := conversationIDs(t, "X-Tyk-Session-Id", "mine-1")
	assert.Equal(t, "mine-1", live)
	assert.Equal(t, live, trace)

	live, trace, _ = conversationIDs(t, "User-Agent", "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id", callSession)
	assert.Equal(t, callSession, live)
	assert.Equal(t, live, trace)
}

// This pins a known difference, not a wanted result. The identity has the
// OpenCode v2 sub-agent's own session; agent tracing groups a run under its
// root session. The live span's parent session joins the two.
func TestAgentSpan_KnownDifference_OpenCodeV2Subagent(t *testing.T) {
	const own, root = "ses_child00001", "ses_root000001"
	live, trace, parent := conversationIDs(t, "User-Agent", "opencode/latest/2.6.6/cli",
		"X-Opencode-Session-Id", own, "X-Opencode-Parent-Session-Id", root, "X-Session-Id", root, "X-Session-Affinity", root)
	assert.Equal(t, own, live)
	assert.Equal(t, root, trace)
	assert.Equal(t, trace, parent)
}

// This pins a known difference, not a wanted result. With both sent, the
// identity contract prefers the harness's own session id and agent tracing
// the X-Tyk-Session-Id header.
func TestAgentSpan_KnownDifference_HarnessWithTykSessionID(t *testing.T) {
	live, trace, _ := conversationIDs(t, "User-Agent", "claude-cli/2.1.355 (external, cli)",
		"X-Claude-Code-Session-Id", callSession, "X-Tyk-Session-Id", "mine-1")
	assert.Equal(t, callSession, live)
	assert.Equal(t, "mine-1", trace)
}

// For one request the token metric's agent_type is the span's
// tyk.identity.agent_type.id, whichever source won. Only a type that is not
// built in differs: the metric says other, the span the real one.
func TestAgentSpan_AgentTypeIsTheMetrics(t *testing.T) {
	metrics.Init()
	recorder := withSpanRecorder(t)
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	registered := ""
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{ResolveAgent: func(r *http.Request, id *AuthIdentity) error {
		if registered != "" {
			id.ApplySources(authidentity.Sources{Registry: &authidentity.AgentType{ID: registered}, Header: r.Header})
		}
		return nil
	}})
	for _, tc := range []struct{ name, declared, registered, span, metric string }{
		{"detected", "", "", "claude_code", "claude_code"},
		{"declared over detected", "codex", "", "codex", "codex"},
		{"registry over declared", "codex", "opencode", "opencode", "opencode"},
		{"declared, not built in", "my-agent", "", "my-agent", "other"},
		{"registered, not built in", "", "in-house", "in-house", "other"},
	} {
		for _, path := range []string{"/llm/call/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
			t.Run(tc.name+" "+path[:4], func(t *testing.T) {
				registered = tc.registered
				tokens := func(kv ...string) float64 {
					return scrapeMetric(t, "aistudio_agent_tokens_total", append(kv, "type", "prompt")...)
				}
				all, labelled, spans := tokens(), tokens("agent_type", tc.metric), len(recorder.Ended())
				headers := []string{"User-Agent", "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id", callSession}
				if tc.declared != "" {
					headers = append(headers, authidentity.HeaderAgentType, tc.declared)
				}
				resp, body := h.post(path, failoverChatBody, headers...)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

				require.Eventually(t, func() bool { return tokens() > all }, 5*time.Second, 10*time.Millisecond)
				assert.Equal(t, tokens()-all, tokens("agent_type", tc.metric)-labelled, "no other agent type is counted")
				typed := 0
				for _, span := range recorder.Ended()[spans:] {
					if v, ok := identityAttrs(span.Attributes())[identityspan.AttrAgentTypeID]; ok {
						typed++
						assert.Equal(t, tc.span, v.AsString(), span.Name())
					}
				}
				assert.Positive(t, typed)
			})
		}
	}
}

// Malformed values never reach the span.
func TestAgentSpan_BadHeaders(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	for _, bad := range []string{"fix the login bug", strings.Repeat("a", 65), "<script>", "é"} {
		hdr := http.Header{}
		hdr.Set("User-Agent", "claude-cli/2.1.355 (external, other)")
		for _, k := range []string{"Prompt-Id", "Agent-Id", "Parent-Agent-Id", "Request-Class", "Compaction"} {
			hdr.Set("X-Claude-Code-"+k, bad)
		}
		got, _ := liveAgentSpan(t, h.proxy.credValidator, h.apiKey, hdr)
		assert.Equal(t, agentident.ClaudeCode, got[identityspan.AttrAgentTypeID])
		for _, name := range agentSpanNames {
			assert.NotContains(t, got, name, "%q", bad)
		}
	}
}

// The live span names the repository a client says it works on, without what its
// address had besides, on an authenticated request, and no revision without a
// repository.
func TestLiveSpan_VCSReference(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	headers := func(kv ...string) http.Header {
		out := http.Header{}
		for i := 0; i < len(kv); i += 2 {
			out.Set(kv[i], kv[i+1])
		}
		return out
	}
	vcs := func(attrs map[string]string) map[string]string {
		out := map[string]string{}
		for k, v := range attrs {
			assert.NotContains(t, v, vcsSecret, k)
			if strings.HasPrefix(k, "vcs.") {
				out[k] = v
			}
		}
		return out
	}
	for name, c := range map[string]struct{ headers, want []string }{
		"reference":       {vcsHeaders, []string{"vcs.repository.url.full", "https://github.com/acme/shop", "vcs.ref.head.revision", "a1 (main)"}},
		"no revision":     {vcsHeaders[:4], []string{"vcs.repository.url.full", "https://github.com/acme/shop"}},
		"none":            {nil, nil},
		"only a revision": {vcsHeaders[4:], nil},
		"refused":         {[]string{"X-Tyk-Vcs-Repository", "https://ci:1/" + vcsSecret + "@github.com/acme/shop", "X-Tyk-Vcs-Revision", "a1"}, nil},
	} {
		want := map[string]string{}
		for i := 0; i < len(c.want); i += 2 {
			want[c.want[i]] = c.want[i+1]
		}
		got, _ := liveAgentSpan(t, h.proxy.credValidator, h.apiKey, headers(c.headers...))
		assert.Equal(t, want, vcs(got), name)
	}

	r := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", nil)
	r.Header = headers(vcsHeaders...)
	for _, kv := range liveSpanAttributes(r, &models.LLM{Vendor: models.OPENAI}) {
		assert.False(t, strings.HasPrefix(string(kv.Key), "vcs."), "not authenticated")
	}
}
