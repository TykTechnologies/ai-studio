package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/switches"
)

// TAS-76: Claude models that reject sampling parameters (Sonnet 5.5 and the
// other NoSampling models) answer any temperature/top_p with a 400. OpenAI
// clients send temperature by default, so the translating paths leave both
// out for those models; older models still get them, and native passthrough
// bodies are sent as written.

func samplingPtr(v float64) *float64 { return &v }

const samplingChatBody = `"temperature":0.7,"top_p":0.9,"messages":[{"role":"user","content":"hi"}]`

// The OpenAI shape to Anthropic goes through the langchaingo driver, which
// leaves the parameters out (third_party/langchaingo/llms/anthropic).
func TestClaudeSampling_OpenAIShapeToAnthropic(t *testing.T) {
	cases := []struct {
		name, body string
		dropped    bool
	}{
		{"sonnet 5.5 drops them", `{"model":"claude-sonnet-5-5",` + samplingChatBody + `}`, true},
		{"older model keeps them", `{"model":"claude-sonnet-4-5-20250929",` + samplingChatBody + `}`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			capture := &capturingVendor{serve: serveAnthropic(t)}
			h := newFailoverHarness(t, capture.handler, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.ANTHROPIC
				primary.Failover = models.LLMFailover{}
				primary.DefaultModel = "claude-sonnet-5-5"
			})
			resp, out := h.post("/ai/primary/v1/chat/completions", tc.body)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
			sent := capture.last(t)
			if tc.dropped {
				assert.NotContains(t, sent, "temperature")
				assert.NotContains(t, sent, "top_p")
				return
			}
			assert.JSONEq(t, `0.7`, string(sent["temperature"]))
			assert.JSONEq(t, `0.9`, string(sent["top_p"]))
		})
	}
}

// A request without a model (the /ai/ bridge requires one, other callers of
// ToLangchainOptions do not) is sent with DefaultModel, and the driver judges
// that model.
func TestClaudeSampling_DefaultModelFallback(t *testing.T) {
	capture := &capturingVendor{serve: serveAnthropic(t)}
	vendor := newFakeVendor(t, capture.handler)
	conf := &models.LLM{Vendor: models.ANTHROPIC, APIEndpoint: vendor.server.URL, APIKey: "k", DefaultModel: "claude-sonnet-5-5"}
	var req ChatCompletionRequest
	require.NoError(t, json.Unmarshal([]byte(`{`+samplingChatBody+`}`), &req))

	llm, err := switches.FetchDriver(conf, nil, nil, nil)
	require.NoError(t, err)
	_, err = llm.GenerateContent(context.Background(), req.DriverMessages(conf.Vendor), req.ToLangchainOptions(conf)...)
	require.NoError(t, err)
	sent := capture.last(t)
	assert.JSONEq(t, `"claude-sonnet-5-5"`, string(sent["model"]))
	assert.NotContains(t, sent, "temperature")
	assert.NotContains(t, sent, "top_p")
}

// The legacy completions endpoint uses the same driver.
func TestClaudeSampling_LegacyCompletionsToAnthropic(t *testing.T) {
	for model, dropped := range map[string]bool{"claude-sonnet-5-5": true, "claude-sonnet-4-5-20250929": false} {
		t.Run(model, func(t *testing.T) {
			capture := &capturingVendor{serve: serveAnthropic(t)}
			h := newFailoverHarness(t, capture.handler, serveOpenAIText("never"), func(primary, _ *models.LLM) {
				primary.Vendor = models.ANTHROPIC
				primary.Failover = models.LLMFailover{}
				primary.DefaultModel = model
			})
			resp, out := h.post("/ai/primary/v1/completions",
				`{"model":"`+model+`","prompt":"hi","max_tokens":20,"temperature":0.7,"top_p":0.9}`)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
			sent := capture.last(t)
			if dropped {
				assert.NotContains(t, sent, "temperature")
				assert.NotContains(t, sent, "top_p")
				return
			}
			assert.JSONEq(t, `0.7`, string(sent["temperature"]))
			assert.JSONEq(t, `0.9`, string(sent["top_p"]))
		})
	}
}

// The OpenAI shape to Bedrock Converse.
func TestClaudeSampling_OpenAIShapeToConverse(t *testing.T) {
	req := func(model string) *ChatCompletionRequest {
		return &ChatCompletionRequest{
			Model:       model,
			Messages:    []Message{{Role: "user", Content: "hi"}},
			Temperature: samplingPtr(0.7),
			TopP:        samplingPtr(0.9),
		}
	}
	conf := &models.LLM{Vendor: models.BEDROCK, DefaultModel: "us.anthropic.claude-sonnet-5-5-v1:0"}

	for _, tc := range []struct {
		name, model string
		dropped     bool
	}{
		{"sonnet 5.5 inference profile", "global.anthropic.claude-sonnet-5-5-v1:0", true},
		{"default model fallback", "", true},
		{"older Claude", "us.anthropic.claude-sonnet-4-5-20250929-v1:0", false},
		{"not Claude", "amazon.nova-pro-v1:0", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, fail := bedrockConverseInput(conf, req(tc.model), tc.model)
			require.NoError(t, fail.err)
			assertConverseSampling(t, input.InferenceConfig, tc.dropped)
		})
	}

	// tool_choice is not this change's business: a forced choice still goes
	// out, and the vendor's 400 explains it.
	r := req("us.anthropic.claude-sonnet-5-5-v1:0")
	r.Tools = []Tool{{Type: "function", Function: FunctionConfig{Name: "f", Parameters: map[string]any{"type": "object"}}}}
	r.ToolChoice = "required"
	input, fail := bedrockConverseInput(conf, r, r.Model)
	require.NoError(t, fail.err)
	require.NotNil(t, input.ToolConfig)
	assert.IsType(t, &types.ToolChoiceMemberAny{}, input.ToolConfig.ToolChoice)
}

// The Anthropic Messages to Bedrock Converse bridge.
func TestClaudeSampling_AnthropicToConverse(t *testing.T) {
	req := &AnthropicMessagesRequest{
		Messages:    []AnthropicMessage{{Role: "user", Content: json.RawMessage(`"hi"`)}},
		MaxTokens:   20,
		Temperature: samplingPtr(0.7),
		TopP:        samplingPtr(0.9),
		Tools:       []AnthropicTool{{Name: "f", InputSchema: map[string]any{"type": "object"}}},
		ToolChoice:  &AnthropicToolChoice{Type: "any"},
	}
	for modelID, dropped := range map[string]bool{
		"us.anthropic.claude-sonnet-5-5-v1:0":          true,
		"anthropic.claude-opus-4-7-v1:0":               true,
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0": false,
	} {
		t.Run(modelID, func(t *testing.T) {
			input, err := (&Proxy{}).buildConverseInputFromAnthropic(modelID, req)
			require.NoError(t, err)
			assertConverseSampling(t, input.InferenceConfig, dropped)
			require.NotNil(t, input.InferenceConfig.MaxTokens)
			assert.EqualValues(t, 20, *input.InferenceConfig.MaxTokens)
			require.NotNil(t, input.ToolConfig)
			assert.IsType(t, &types.ToolChoiceMemberAny{}, input.ToolConfig.ToolChoice)
		})
	}
	// The request itself is not changed.
	assert.Equal(t, 0.7, *req.Temperature)
}

// Native Anthropic passthrough sends the client's body as written, sampling
// parameters included.
func TestClaudeSampling_NativePassthroughVerbatim(t *testing.T) {
	capture := &capturingVendor{serve: serveAnthropic(t)}
	h := newFailoverHarness(t, capture.handler, serveOpenAIText("never"), func(primary, _ *models.LLM) {
		primary.Vendor = models.ANTHROPIC
		primary.Failover = models.LLMFailover{}
		primary.DefaultModel = "claude-sonnet-5-5"
	})
	body := `{"model":"claude-sonnet-5-5","max_tokens":20,"temperature":0.7,"top_p":0.9,"top_k":5,` +
		`"messages":[{"role":"user","content":"hi"}]}`
	resp, out := h.post("/llm/rest/primary/v1/messages", body)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(out))
	capture.mu.Lock()
	sent := string(capture.bodies[len(capture.bodies)-1])
	capture.mu.Unlock()
	assert.Equal(t, body, sent)
}

func assertConverseSampling(t *testing.T, cfg *types.InferenceConfiguration, dropped bool) {
	t.Helper()
	if dropped {
		if cfg == nil {
			return // nothing else was set
		}
		assert.Nil(t, cfg.Temperature)
		assert.Nil(t, cfg.TopP)
		return
	}
	require.NotNil(t, cfg)
	require.NotNil(t, cfg.Temperature)
	require.NotNil(t, cfg.TopP)
	assert.InDelta(t, 0.7, *cfg.Temperature, 1e-6)
	assert.InDelta(t, 0.9, *cfg.TopP, 1e-6)
}
