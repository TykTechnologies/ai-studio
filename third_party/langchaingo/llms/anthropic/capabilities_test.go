package anthropic

// Tyk: tests for capabilities.go (not in upstream).

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

func TestNormalizeModelID(t *testing.T) {
	for in, want := range map[string]string{
		"claude-sonnet-5-5":                            "claude-sonnet-5-5",
		" Claude-Sonnet-5-5 ":                          "claude-sonnet-5-5",
		"claude-sonnet-4-5-20250929":                   "claude-sonnet-4-5",
		"anthropic.claude-sonnet-5-5":                  "claude-sonnet-5-5",
		"us.anthropic.claude-sonnet-5-5":               "claude-sonnet-5-5",
		"global.anthropic.claude-opus-5-5":             "claude-opus-5-5",
		"au.anthropic.claude-sonnet-5-5":               "claude-sonnet-5-5",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0": "claude-sonnet-4-5",
		"anthropic.claude-opus-4-6-v1":                 "claude-opus-4-6",
		"claude-sonnet-4-5@20250929":                   "claude-sonnet-4-5",
		"claude-opus-4-1@20250805":                     "claude-opus-4-1",
		"arn:aws:bedrock:us-east-1:123:inference-profile/us.anthropic.claude-opus-5-5": "claude-opus-5-5",
		"gpt-5": "gpt-5",
		"":      "",
	} {
		if got := NormalizeModelID(in); got != want {
			t.Errorf("NormalizeModelID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestModelCapabilities(t *testing.T) {
	none := Capabilities{}
	adaptive := Capabilities{AdaptiveThinkingOnly: true}
	noSampling := Capabilities{NoSampling: true, AdaptiveThinkingOnly: true}
	strict := Capabilities{NoSampling: true, AdaptiveThinkingOnly: true, NoForcedToolChoice: true, ThinksByDefault: true}
	thinks := Capabilities{NoSampling: true, AdaptiveThinkingOnly: true, ThinksByDefault: true}
	for model, want := range map[string]Capabilities{
		// Sonnet 5.5 in every ID form.
		"claude-sonnet-5-5":                            strict,
		"anthropic.claude-sonnet-5-5":                  strict,
		"us.anthropic.claude-sonnet-5-5":               strict,
		"global.anthropic.claude-sonnet-5-5":           strict,
		"anthropic.claude-sonnet-5-5-v1:0":             strict,
		"claude-sonnet-5-5@20261001":                   strict,
		"claude-opus-5-5":                              strict,
		"claude-fable-5-1":                             strict,
		"claude-fable-5-2":                             strict,
		"claude-mythos-5-1":                            strict,
		"claude-mythos-5-2":                            strict,
		"claude-mythos-5":                              thinks,
		"claude-mythos-preview":                        thinks,
		"claude-fable-5":                               thinks,
		"claude-opus-5":                                thinks,
		"claude-opus-4-8":                              noSampling,
		"claude-opus-4-7":                              noSampling,
		"us.anthropic.claude-opus-4-7-v1:0":            noSampling,
		"claude-sonnet-5":                              thinks,
		"claude-haiku-5-5":                             thinks,
		"claude-opus-4-6":                              adaptive,
		"claude-sonnet-4-6":                            adaptive,
		"claude-sonnet-4-6@default":                    adaptive,
		"claude-sonnet-4-5-20250929":                   none,
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0": none,
		"claude-opus-4-5-20251101":                     none,
		"claude-haiku-4-5-20251001":                    none,
		"claude-3-5-sonnet-20241022":                   none,
		"claude-luna":                                  none,
		"":                                             none,
	} {
		if got := ModelCapabilities(model); got != want {
			t.Errorf("ModelCapabilities(%q) = %+v, want %+v", model, got, want)
		}
	}
}

// capturingServer records each request body and answers with a short text
// reply (buffered or streamed).
func capturingServer(t *testing.T) (*httptest.Server, *[]map[string]any) {
	t.Helper()
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body: %v", err)
		}
		bodies = append(bodies, body)
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(strings.Join([]string{
				`event: message_start`,
				`data: {"type":"message_start","message":{"id":"m","type":"message","role":"assistant","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`,
				``,
				`event: message_delta`,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
				``,
				`event: message_stop`,
				`data: {"type":"message_stop"}`,
				``, ``,
			}, "\n")))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"4"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &bodies
}

func capLLM(t *testing.T, url, model string) *LLM {
	t.Helper()
	llm, err := New(WithToken("test"), WithBaseURL(url+"/v1"), WithModel(model))
	if err != nil {
		t.Fatal(err)
	}
	return llm
}

var capMsgs = []llms.MessageContent{llms.TextParts(llms.ChatMessageTypeHuman, "What is 2+2?")}

func TestCapabilities_SamplingOnTheWire(t *testing.T) {
	sampling := []llms.CallOption{llms.WithTemperature(0.7), llms.WithTopP(0.9), llms.WithTopK(40), llms.WithMaxTokens(100)}
	stream := llms.WithStreamingFunc(func(context.Context, []byte) error { return nil })
	for _, tc := range []struct {
		name, clientModel string
		opts              []llms.CallOption
		wantSampling      bool
	}{
		{"sonnet 5.5 (client model)", "claude-sonnet-5-5", sampling, false},
		{"sonnet 5.5 streaming", "claude-sonnet-5-5", append(append([]llms.CallOption{}, sampling...), stream), false},
		{"sonnet 5.5 (request model)", "claude-sonnet-4-5-20250929", append(append([]llms.CallOption{}, sampling...), llms.WithModel("us.anthropic.claude-sonnet-5-5")), false},
		{"sonnet 4.5 unchanged", "claude-sonnet-4-5-20250929", sampling, true},
		{"unknown model unchanged", "claude-luna", sampling, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, bodies := capturingServer(t)
			if _, err := capLLM(t, srv.URL, tc.clientModel).GenerateContent(context.Background(), capMsgs, tc.opts...); err != nil {
				t.Fatal(err)
			}
			body := (*bodies)[0]
			_, hasTemp := body["temperature"]
			_, hasTopP := body["top_p"]
			if hasTemp != tc.wantSampling || hasTopP != tc.wantSampling {
				t.Fatalf("temperature sent %v, top_p sent %v, want %v (body %v)", hasTemp, hasTopP, tc.wantSampling, body)
			}
			if _, ok := body["top_k"]; ok {
				t.Fatalf("top_k must never be sent: %v", body)
			}
		})
	}
}

func TestCapabilities_ThinkingOnTheWire(t *testing.T) {
	budget := llms.WithMetadata(map[string]any{"thinking_config": &llms.ThinkingConfig{BudgetTokens: 2048}})
	for _, tc := range []struct {
		model string
		want  string
	}{
		{"claude-opus-4-6", `{"type":"adaptive"}`},
		{"claude-sonnet-5-5", `{"type":"adaptive"}`},
		{"claude-sonnet-4-5-20250929", `{"budget_tokens":2048,"type":"enabled"}`},
	} {
		t.Run(tc.model, func(t *testing.T) {
			srv, bodies := capturingServer(t)
			if _, err := capLLM(t, srv.URL, tc.model).GenerateContent(context.Background(), capMsgs, budget, llms.WithMaxTokens(4096)); err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal((*bodies)[0]["thinking"])
			if string(got) != tc.want {
				t.Fatalf("thinking sent %s, want %s", got, tc.want)
			}
		})
	}

	// No thinking_config: nothing is sent, so the model's default applies
	// (adaptive on Sonnet 5.5); "disabled" is never sent.
	srv, bodies := capturingServer(t)
	if _, err := capLLM(t, srv.URL, "claude-sonnet-5-5").GenerateContent(context.Background(), capMsgs); err != nil {
		t.Fatal(err)
	}
	if v, ok := (*bodies)[0]["thinking"]; ok {
		t.Fatalf("thinking sent without a thinking_config: %v", v)
	}
}

func TestCapabilities_ForcedToolChoice(t *testing.T) {
	tools := llms.WithTools([]llms.Tool{{Type: "function", Function: &llms.FunctionDefinition{
		Name: "get_weather", Parameters: map[string]any{"type": "object"}}}})
	named := map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}}

	for _, choice := range []any{"required", named} {
		srv, bodies := capturingServer(t)
		_, err := capLLM(t, srv.URL, "claude-sonnet-5-5").GenerateContent(context.Background(), capMsgs, tools, llms.WithToolChoice(choice))
		if !errors.Is(err, ErrForcedToolChoiceUnsupported) {
			t.Fatalf("tool_choice %v on claude-sonnet-5-5: err %v, want ErrForcedToolChoiceUnsupported", choice, err)
		}
		if !strings.Contains(err.Error(), "tool_choice any/tool is not supported by claude-sonnet-5-5; use auto") {
			t.Fatalf("error text: %v", err)
		}
		if len(*bodies) != 0 {
			t.Fatal("the request must not be sent")
		}
	}

	// auto and none still go through on Sonnet 5.5.
	for _, choice := range []string{"auto", "none"} {
		srv, bodies := capturingServer(t)
		if _, err := capLLM(t, srv.URL, "claude-sonnet-5-5").GenerateContent(context.Background(), capMsgs, tools, llms.WithToolChoice(choice)); err != nil {
			t.Fatalf("tool_choice %s: %v", choice, err)
		}
		if len(*bodies) != 1 {
			t.Fatalf("tool_choice %s: request not sent", choice)
		}
	}

	// Sonnet 4.6 accepts forced tool choice: sent as any.
	srv, bodies := capturingServer(t)
	if _, err := capLLM(t, srv.URL, "claude-sonnet-4-6").GenerateContent(context.Background(), capMsgs, tools, llms.WithToolChoice("required")); err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal((*bodies)[0]["tool_choice"])
	if string(got) != `{"type":"any"}` {
		t.Fatalf("tool_choice sent %s, want {\"type\":\"any\"}", got)
	}
}

// The thinking decision follows the capability table, so a model it lists
// keeps its thinking budget in every ID form (Visor on #1259): Haiku 5.5 and
// a Bedrock ARN for it get adaptive thinking; an older model on a Bedrock ID
// keeps budget thinking; a model that never thinks sends none.
func TestCapabilities_ThinkingKeptForTableModels(t *testing.T) {
	budget := llms.WithMetadata(map[string]any{"thinking_config": &llms.ThinkingConfig{BudgetTokens: 2048}})
	for _, tc := range []struct {
		model string
		want  string
	}{
		{"claude-haiku-5-5", `{"type":"adaptive"}`},
		{"claude-fable-5-2", `{"type":"adaptive"}`},
		{"arn:aws:bedrock:us-east-1:123:inference-profile/us.anthropic.claude-haiku-5-5", `{"type":"adaptive"}`},
		{"au.anthropic.claude-sonnet-5-5", `{"type":"adaptive"}`},
		{"us.anthropic.claude-sonnet-4-5-20250929-v1:0", `{"budget_tokens":2048,"type":"enabled"}`},
		{"claude-3-7-sonnet-20250219", `{"budget_tokens":2048,"type":"enabled"}`},
		{"claude-3-5-haiku-20241022", `null`},
	} {
		t.Run(tc.model, func(t *testing.T) {
			srv, bodies := capturingServer(t)
			if _, err := capLLM(t, srv.URL, tc.model).GenerateContent(context.Background(), capMsgs, budget, llms.WithMaxTokens(4096)); err != nil {
				t.Fatal(err)
			}
			got, _ := json.Marshal((*bodies)[0]["thinking"])
			if string(got) != tc.want {
				t.Fatalf("thinking sent %s, want %s", got, tc.want)
			}
		})
	}
	for model, want := range map[string]bool{
		"claude-haiku-5-5":              true,
		"claude-mythos-5-1":             true,
		"us.anthropic.claude-haiku-5-5": true,
		"claude-sonnet-4-5-20250929":    true,
		"claude-3-5-haiku-20241022":     false,
		"":                              false,
	} {
		if got := supportsReasoningForModel(model); got != want {
			t.Errorf("supportsReasoningForModel(%q) = %v, want %v", model, got, want)
		}
	}
}
