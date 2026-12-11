package proxy

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// midsommar-clean-tz79: reasoning and the answer were screened joined with
// no separator, so a secret at the end of the reasoning ran into the answer
// and a detector anchored on a word boundary (as the built-in secrets
// detector is) missed it. They are now joined with a newline, in whole
// bodies and in streams. These tests run the proxy package, which serves
// AI Studio and the Microgateway.

// boundaryToken is shaped like a GitHub token; it is not one.
var boundaryToken = "ghp_" + strings.Repeat("aB3", 12)

// boundaryFlagger flags a GitHub-token-shaped word, anchored as the
// built-in secrets detector's pattern is.
type boundaryFlagger struct{}

var boundaryPattern = regexp.MustCompile(`\bghp_[0-9A-Za-z]{36}\b`)

func (boundaryFlagger) Capabilities() guardrails.Capabilities { return guardrails.Capabilities{} }

func (boundaryFlagger) Classify(_ context.Context, in guardrails.Input) (guardrails.Verdict, error) {
	v := guardrails.Verdict{}
	for _, s := range in.Segments {
		if boundaryPattern.MatchString(s.Text) {
			v.Flagged = true
			v.Findings = append(v.Findings, guardrails.Finding{Detector: "token", Score: 1, SegmentIndex: s.Index})
		}
	}
	return v, nil
}

var registerBoundary sync.Once

func boundaryResponseGuardrail() *models.Filter {
	registerBoundary.Do(func() {
		guardrails.RegisterSpec(guardrails.Spec{Name: "test_token_boundary", DisplayName: "token", OpenDetectors: true})
		guardrails.RegisterFactory("test_token_boundary", func(guardrails.Config) (guardrails.Provider, error) { return boundaryFlagger{}, nil })
	})
	return &models.Filter{Name: "token", Kind: models.FilterKindGuardrail, ResponseFilter: true, Config: models.JSONMap{
		"provider": "test_token_boundary", "detectors": []any{map[string]any{"name": "token"}}, "on_detect": "block",
		"stream": map[string]any{"evaluate_every_chars": 1},
	}}
}

func TestStreamText_ReasoningAnswerBoundary(t *testing.T) {
	read := func(d streamDialect, body string) string {
		f := newEventFramer("text/event-stream")
		st := newStreamText(d)
		var seen strings.Builder
		for _, ev := range f.feed([]byte(body)) {
			seen.WriteString(st.observe(ev))
		}
		assert.Equal(t, st.String(), seen.String(), "observe returns what it adds")
		return st.String()
	}
	assert.Equal(t, "key "+boundaryToken+"\nall fine here", read("anthropic",
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"key \"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\""+boundaryToken+"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"all fine \"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"here\"}}\n\n"))
	assert.Equal(t, "think\nanswer\nmore thought", read("openai",
		"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"more thought\"}}]}\n\n"))
	assert.Equal(t, "thought\nanswer", read("google_ai",
		"data: {\"candidates\":[{\"content\":{\"parts\":[{\"text\":\"thought\",\"thought\":true},{\"text\":\"answer\"}]}}]}\n\n"))
}

func TestResponseGuardrail_SecretAtReasoningAnswerBoundary(t *testing.T) {
	sse := "text/event-stream"
	cases := []struct {
		name, route, contentType, path, req string
		vendor                              models.Vendor
		body                                string
	}{
		{"anthropic whole", "/llm/rest/primary", "application/json", "/v1/messages", `{"model":"m","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, models.ANTHROPIC,
			`{"type":"message","role":"assistant","content":[{"type":"thinking","thinking":"key ` + boundaryToken + `","signature":"s"},{"type":"text","text":"all fine here"}]}`},
		{"gemini whole", "/llm/rest/primary", "application/json", "/v1beta/models/m:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, models.GOOGLEAI,
			`{"candidates":[{"content":{"role":"model","parts":[{"text":"key ` + boundaryToken + `","thought":true},{"text":"all fine here"}]}}]}`},
		{"anthropic stream", "/llm/stream/primary", sse, "/v1/messages", `{"model":"m","stream":true,"max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`, models.ANTHROPIC,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"role\":\"assistant\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"key " + boundaryToken + "\"}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"all fine here\"}}\n\n" +
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"},
		{"openai-compatible reasoning_content stream", "/llm/stream/primary", sse, "/v1/chat/completions", `{"model":"m","stream":true,"messages":[{"role":"user","content":"hi"}]}`, models.OPENAI,
			"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"key " + boundaryToken + "\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{\"content\":\"all fine here\"}}]}\n\n" +
				"data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFailoverHarness(t, serveBody(tc.contentType, tc.body), serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = tc.vendor
				primary.Failover = models.LLMFailover{}
				primary.Filters = []*models.Filter{boundaryResponseGuardrail()}
			})
			resp, got := h.post(tc.route+tc.path, tc.req)
			assert.NotContains(t, string(got), boundaryToken)
			if tc.contentType == sse {
				require.Equal(t, http.StatusOK, resp.StatusCode, string(got))
				assert.Contains(t, string(got), "blocked by filter")
			} else {
				assert.Equal(t, http.StatusBadRequest, resp.StatusCode, string(got))
			}
		})
	}
}
