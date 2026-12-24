package llmclient

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard/netguardtest"
)

func decisionRequest() *decisions.Request {
	return &decisions.Request{Model: "m", Input: []byte(`"the input"`), Questions: []decisions.Question{{Type: decisions.TypeChoice, Name: "category",
		Instructions: "Choose.", Choices: []decisions.Choice{{Value: "a", Description: "A"}, {Value: "b", Description: "B"}}}}}
}

func TestDecide(t *testing.T) {
	const (
		openAI    = `{"model":"m-2026","answers":[{"type":"choice","name":"category","choice":"b","confidence":0.9}],"usage":{"input_tokens":50,"output_tokens":1,"input_tokens_details":{"cached_tokens":10}}}`
		systemOne = `{"model":"m-2026","answers":{"category":{"type":"choice","choice":"b","confidence":0.9}},"usage":{"input_tokens":50,"output_tokens":1}}`
	)
	for name, tc := range map[string]struct {
		vendor       models.Vendor
		base         string
		answer, path string
		cached       int
	}{
		"openai":              {models.OPENAI, "/v1", openAI, "/v1/decisions", 10},
		"openai, bare host":   {models.OPENAI, "", openAI, "/v1/decisions", 10},
		"systemone":           {models.SYSTEMONE, "", systemOne, "/v1/systemone", 0},
		"systemone, own path": {models.SYSTEMONE, "/kev/v1", systemOne, "/kev/v1/systemone", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("AI_STUDIO_ENV_REF_ALLOWLIST", "DECIDE_KEY")
			t.Setenv("DECIDE_KEY", "sk-1")
			var body []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.path, r.URL.Path)
				assert.Equal(t, "Bearer sk-1", r.Header.Get("Authorization"))
				body, _ = io.ReadAll(r.Body)
				_, _ = io.WriteString(w, tc.answer)
			}))
			defer srv.Close()
			got, err := Decide(context.Background(), &models.LLM{Vendor: tc.vendor, APIEndpoint: srv.URL + tc.base, APIKey: "$ENV/DECIDE_KEY"}, decisionRequest())
			require.NoError(t, err)
			require.Len(t, got.Response.Answers, 1)
			assert.Equal(t, "b", got.Response.Answers[0].Choice)
			assert.Equal(t, []any{"m-2026", 50, 1, tc.cached}, []any{got.Usage.Model, got.Usage.PromptTokens, got.Usage.CompletionTokens, got.Usage.CacheReadPromptTokens})
			format, _ := decisions.FormatForPath(tc.path)
			sent, err := decisions.ParseRequest(body, format)
			require.NoError(t, err)
			assert.Equal(t, "m", sent.Model)
			var input string
			require.NoError(t, json.Unmarshal(sent.Input, &input))
			assert.Equal(t, "the input", input)
		})
	}
}

func TestDecide_Errors(t *testing.T) {
	var reached bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer elsewhere.Close()
	var status int
	var answer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", elsewhere.URL)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	llm := &models.LLM{Vendor: models.OPENAI, APIEndpoint: srv.URL, APIKey: "sk"}
	for _, status = range []int{http.StatusTemporaryRedirect, http.StatusBadRequest, http.StatusInternalServerError} {
		answer = `{"error":{"message":"bad input: the input"}}`
		_, err := Decide(context.Background(), llm, decisionRequest())
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "the input")
	}
	assert.False(t, reached, "a redirect does not take the input elsewhere")

	status, answer = http.StatusOK, "the input"
	_, err := Decide(context.Background(), llm, decisionRequest())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "the input")
	answer = `{"model":"m","usage":{"input_tokens":7}}`
	got, err := Decide(context.Background(), llm, decisionRequest())
	require.NoError(t, err, "it was charged")
	assert.Nil(t, got.Response)
	assert.Equal(t, 7, got.Usage.PromptTokens)

	small := answer
	answer = `{"model":"m","pad":"` + strings.Repeat("x", maxDecisionBytes) + `"}`
	_, err = Decide(context.Background(), llm, decisionRequest())
	assert.Error(t, err, "more than it reads")
	answer = small

	for _, bad := range []*models.LLM{nil, {Vendor: models.ANTHROPIC, APIEndpoint: srv.URL, APIKey: "sk"}, {Vendor: models.OPENAI, APIKey: "sk"}} {
		_, err = Decide(context.Background(), bad, decisionRequest())
		assert.Error(t, err)
	}
	netguardtest.BlockInternal(t)
	t.Setenv(netguard.EnvAllowInternal, "")
	t.Setenv(netguard.EnvAllowedInternalHosts, "")
	_, err = Decide(context.Background(), llm, decisionRequest())
	assert.Error(t, err, "an internal host without the switch")
	llm.AllowInternalHost = true
	_, err = Decide(context.Background(), llm, decisionRequest())
	assert.NoError(t, err)
}

// Errors are logged: none has the endpoint's URL, its query or its user info.
func TestDecide_ErrorsWithoutURL(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for name, tc := range map[string]struct {
		ctx      context.Context
		closed   bool
		location string // none: no answer
	}{
		"refused connection":  {ctx: context.Background(), closed: true},
		"no answer":           {ctx: context.Background()},
		"canceled":            {ctx: canceled},
		"redirect":            {ctx: context.Background(), location: "http://user:a-password@127.0.0.1/elsewhere?key=a-key"},
		"redirect, not a URL": {ctx: context.Background(), location: "http://user:a-password@%zz/elsewhere?key=a-key"},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.location == "" {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Location", tc.location)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}))
		defer srv.Close()
		if tc.closed {
			srv.Close()
		}
		llm := &models.LLM{Vendor: models.OPENAI, APIEndpoint: "http://user:a-password@" + strings.TrimPrefix(srv.URL, "http://") + "/a-path?key=a-key", APIKey: "sk"}
		_, err := Decide(tc.ctx, llm, decisionRequest())
		require.Error(t, err, name)
		for _, part := range []string{"http://", "user", "a-password", "a-path", "key", "elsewhere"} {
			assert.NotContains(t, err.Error(), part, name)
		}
		switch name {
		case "canceled":
			assert.ErrorIs(t, err, context.Canceled)
		case "refused connection":
			assert.ErrorContains(t, err, "connection refused")
		}
	}
	llm := &models.LLM{Vendor: models.OPENAI, APIEndpoint: "http://user:a-password@%zz/a-path?key=a-key", APIKey: "sk"}
	_, err := Decide(context.Background(), llm, decisionRequest())
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "a-")
}

// Nor what a server sends that is not HTTP.
func TestDecide_ErrorsWithoutAnswer(t *testing.T) {
	for _, answer := range []string{
		"HTTP/1.1 the-input\r\n\r\n",
		"HTTP/1.1 200 OK\r\nthe-input\r\n\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: the-input\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: the-input\r\n\r\n",
		"HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\nthe-input\r\n",
		"HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\nthe-input",
		"the-input",
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if assert.NoError(t, err) {
				_, _ = io.WriteString(conn, answer)
				conn.Close()
			}
		}))
		_, err := Decide(context.Background(), &models.LLM{Vendor: models.OPENAI, APIEndpoint: srv.URL, APIKey: "sk"}, decisionRequest())
		srv.Close()
		require.ErrorContains(t, err, "not HTTP", answer)
		assert.NotContains(t, err.Error(), "the-input")
	}
}
