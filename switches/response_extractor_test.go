package switches

import (
	"errors"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// A buffered OpenAI Responses API answer has output items, not choices. Its
// text (output_text, a refusal, and reasoning summaries) must reach response
// filters, in order; tool calls are not text.
func TestExtractResponseText_OpenAIResponses(t *testing.T) {
	body := `{"id":"resp_1","object":"response","status":"completed","output":[
		{"type":"reasoning","id":"rs_1","summary":[{"type":"summary_text","text":"thinking"}]},
		{"type":"message","id":"msg_1","role":"assistant","content":[
			{"type":"output_text","text":"First part. ","annotations":[]},
			{"type":"output_text","text":"Second part.","annotations":[]}]},
		{"type":"function_call","id":"fc_1","call_id":"c1","name":"shell","arguments":"{\"cmd\":\"ls\"}"},
		{"type":"message","id":"msg_2","role":"assistant","content":[{"type":"refusal","refusal":"I can't help with that."}]}]}`
	for _, vendor := range []models.Vendor{models.OPENAI, models.OLLAMA} {
		got, err := ExtractResponseText(vendor, []byte(body))
		if err != nil {
			t.Fatalf("%s: %v", vendor, err)
		}
		if want := "thinking\nFirst part. Second part.\nI can't help with that."; got != want {
			t.Errorf("%s: got %q, want %q", vendor, got, want)
		}
	}

	// Only a tool call: no text, which is not an unreadable body (the tool
	// call is screened on its own).
	got, err := ExtractResponseText(models.OPENAI, []byte(`{"object":"response","output":[{"type":"function_call","call_id":"c1","name":"shell","arguments":"{}"}]}`))
	if !errors.Is(err, ErrNoResponseText) || got != "" {
		t.Errorf("tool call only: %q %v", got, err)
	}

	// Chat completions are unchanged, and a body with neither shape is still
	// an error.
	got, err = ExtractResponseText(models.OPENAI, []byte(`{"choices":[{"message":{"role":"assistant","content":"hello"}}]}`))
	if err != nil || got != "hello" {
		t.Errorf("chat completion: %q %v", got, err)
	}
	if _, err := ExtractResponseText(models.OPENAI, []byte(`{"id":"x"}`)); err == nil {
		t.Error("a body with no choices and no output was accepted")
	}
}

// Every vendor and endpoint shape the proxy serves has its text read
// (TAS-94 D1: /v1/completions choices[].text was not, so a flagged answer
// passed unscreened). The vendor does not decide the shape: one vendor
// serves several.
func TestExtractResponseText_EveryShape(t *testing.T) {
	cases := []struct {
		name, vendor, body, want string
	}{
		{"openai chat", "openai", `{"object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"SECRET chat"},"finish_reason":"stop"}]}`, "SECRET chat"},
		{"openai text completions", "openai", `{"object":"text_completion","choices":[{"index":0,"text":"SECRET completion","finish_reason":"stop"}]}`, "SECRET completion"},
		{"openai chat, every choice (n=2)", "openai", `{"choices":[{"index":0,"message":{"content":"first"}},{"index":1,"message":{"content":"SECRET second"}}]}`, "first\nSECRET second"},
		{"openai completions, every choice", "openai", `{"choices":[{"index":0,"text":"a"},{"index":1,"text":"SECRET b"}]}`, "a\nSECRET b"},
		{"openai content parts", "openai", `{"choices":[{"message":{"content":[{"type":"text","text":"SECRET "},{"type":"text","text":"parts"}]}}]}`, "SECRET parts"},
		{"openai refusal", "openai", `{"choices":[{"message":{"content":null,"refusal":"SECRET refusal"}}]}`, "SECRET refusal"},
		{"openai audio transcript", "openai", `{"choices":[{"message":{"content":null,"audio":{"id":"a","data":"AAAA","transcript":"SECRET spoken"}}}]}`, "SECRET spoken"},
		{"openai responses", "openai", `{"object":"response","output":[{"type":"message","content":[{"type":"output_text","text":"SECRET responses"}]}]}`, "SECRET responses"},
		{"openai transcription", "openai", `{"text":"SECRET transcript"}`, "SECRET transcript"},
		{"ollama openai-compatible completions", "ollama", `{"choices":[{"text":"SECRET ollama completion"}]}`, "SECRET ollama completion"},
		{"ollama native chat", "ollama", `{"model":"llama3","message":{"role":"assistant","content":"SECRET ollama chat"},"done":true}`, "SECRET ollama chat"},
		{"ollama native generate", "ollama", `{"model":"llama3","response":"SECRET ollama generate","done":true}`, "SECRET ollama generate"},
		{"anthropic messages", "anthropic", `{"type":"message","role":"assistant","content":[{"type":"text","text":"SECRET "},{"type":"tool_use","id":"t","name":"x","input":{}},{"type":"text","text":"anthropic"}]}`, "SECRET anthropic"},
		{"anthropic text completions", "anthropic", `{"type":"completion","completion":"SECRET legacy"}`, "SECRET legacy"},
		{"anthropic shape on vertex", "vertex", `{"type":"message","content":[{"type":"text","text":"SECRET vertex claude"}]}`, "SECRET vertex claude"},
		{"openai shape on anthropic (compat endpoint)", "anthropic", `{"choices":[{"message":{"content":"SECRET compat"}}]}`, "SECRET compat"},
		{"google", "google_ai", `{"candidates":[{"content":{"parts":[{"text":"SECRET "},{"text":"gemini"}]}}]}`, "SECRET gemini"},
		{"google, every candidate", "vertex", `{"candidates":[{"content":{"parts":[{"text":"one"}]}},{"content":{"parts":[{"text":"SECRET two"}]}}]}`, "one\nSECRET two"},
		{"bedrock converse", "bedrock", `{"output":{"message":{"role":"assistant","content":[{"text":"SECRET converse"}]}},"stopReason":"end_turn"}`, "SECRET converse"},
		{"bedrock invoke anthropic", "bedrock", `{"type":"message","content":[{"type":"text","text":"SECRET invoke claude"}]}`, "SECRET invoke claude"},
		{"bedrock invoke llama", "bedrock", `{"generation":"SECRET llama","stop_reason":"stop"}`, "SECRET llama"},
		{"bedrock invoke mistral", "bedrock", `{"outputs":[{"text":"SECRET mistral","stop_reason":"stop"}]}`, "SECRET mistral"},
		{"bedrock invoke titan", "bedrock", `{"inputTextTokenCount":3,"results":[{"outputText":"SECRET titan"}]}`, "SECRET titan"},
		{"bedrock invoke cohere", "bedrock", `{"generations":[{"text":"SECRET cohere"}]}`, "SECRET cohere"},
		{"bedrock invoke openai", "bedrock", `{"choices":[{"message":{"content":"SECRET gpt-oss"}}]}`, "SECRET gpt-oss"},
		{"unknown vendor", "huggingface", `{"choices":[{"text":"SECRET hf"}]}`, "SECRET hf"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractResponseText(models.Vendor(tc.vendor), []byte(tc.body))
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Model reasoning reaches the client like the answer, so it is read like
// the answer, in every vendor's shape, and an answer of reasoning only is
// not text-free (TAS-94 vhgj.231). Redacted and encrypted reasoning has no
// text.
func TestExtractResponseText_Reasoning(t *testing.T) {
	cases := []struct {
		name, vendor, body, want string
	}{
		{"anthropic thinking and a tool call", "anthropic", `{"type":"message","content":[{"type":"thinking","thinking":"SECRET thought","signature":"s"},{"type":"tool_use","id":"t","name":"x","input":{}}]}`, "SECRET thought"},
		{"anthropic thinking and text", "anthropic", `{"type":"message","content":[{"type":"thinking","thinking":"SECRET ","signature":"s"},{"type":"text","text":"answer"}]}`, "SECRET \nanswer"},
		{"deepseek/vllm reasoning_content", "openai", `{"choices":[{"message":{"role":"assistant","reasoning_content":"SECRET reasoning","content":"answer"}}]}`, "SECRET reasoning\nanswer"},
		{"reasoning_content only", "openai", `{"choices":[{"message":{"role":"assistant","reasoning_content":"SECRET reasoning","content":null}}]}`, "SECRET reasoning"},
		{"ollama /v1 reasoning", "ollama", `{"choices":[{"message":{"role":"assistant","reasoning":"SECRET reasoning","content":""}}]}`, "SECRET reasoning"},
		{"ollama native chat thinking", "ollama", `{"model":"m","message":{"role":"assistant","thinking":"SECRET thinking","content":""},"done":true}`, "SECRET thinking"},
		{"ollama native generate thinking", "ollama", `{"model":"m","thinking":"SECRET thinking","response":"","done":true}`, "SECRET thinking"},
		{"responses reasoning summary", "openai", `{"object":"response","output":[{"type":"reasoning","summary":[{"type":"summary_text","text":"SECRET summary"}]},{"type":"function_call","call_id":"c","name":"f","arguments":"{}"}]}`, "SECRET summary"},
		{"responses reasoning text", "openai", `{"object":"response","output":[{"type":"reasoning","summary":[],"content":[{"type":"reasoning_text","text":"SECRET raw"}]}]}`, "SECRET raw"},
		{"bedrock converse reasoning", "bedrock", `{"output":{"message":{"content":[{"reasoningContent":{"reasoningText":{"text":"SECRET reasoning","signature":"s"}}},{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]}}}`, "SECRET reasoning"},
		{"gemini thought", "google_ai", `{"candidates":[{"content":{"parts":[{"text":"SECRET thought","thought":true},{"functionCall":{"name":"f","args":{}}}]}}]}`, "SECRET thought"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractResponseText(models.Vendor(tc.vendor), []byte(tc.body))
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// Reasoning and the answer are joined with a newline, so a detector
// anchored on a word boundary sees a secret at the end of the reasoning
// (midsommar-clean-tz79). Parts of one kind are joined as they came.
func TestExtractResponseText_ReasoningAnswerBoundary(t *testing.T) {
	token := "ghp_" + strings.Repeat("aB3", 12)
	cases := []struct {
		name, vendor, body, want string
	}{
		{"anthropic thinking then text", "anthropic",
			`{"type":"message","content":[{"type":"thinking","thinking":"key ` + token + `","signature":"s"},{"type":"text","text":"all fine here"}]}`,
			"key " + token + "\nall fine here"},
		{"gemini thought then answer", "google_ai",
			`{"candidates":[{"content":{"parts":[{"text":"key ` + token + `","thought":true},{"text":"all fine here"}]}}]}`,
			"key " + token + "\nall fine here"},
		{"bedrock reasoning then text", "bedrock",
			`{"output":{"message":{"content":[{"reasoningContent":{"reasoningText":{"text":"key ` + token + `"}}},{"text":"all fine here"}]}}}`,
			"key " + token + "\nall fine here"},
		{"answer then reasoning", "anthropic",
			`{"type":"message","content":[{"type":"text","text":"key ` + token + `"},{"type":"thinking","thinking":"more","signature":"s"}]}`,
			"key " + token + "\nmore"},
		{"text parts of one kind", "anthropic",
			`{"type":"message","content":[{"type":"text","text":"ghp_"},{"type":"text","text":"rest"}]}`,
			"ghp_rest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ExtractResponseText(models.Vendor(tc.vendor), []byte(tc.body))
			if err != nil {
				t.Fatalf("error: %v", err)
			}
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// A body of a known shape with no text is ErrNoResponseText (not
// unreadable); a body the gateway does not know is an error that is not
// ErrNoResponseText, so a response guardrail applies its fail mode to it.
func TestExtractResponseText_NoTextAndUnreadable(t *testing.T) {
	noText := map[string]string{
		"openai tool calls":             `{"choices":[{"message":{"content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]}}]}`,
		"anthropic tool use":            `{"type":"message","content":[{"type":"tool_use","id":"t","name":"x","input":{}}]}`,
		"google function call":          `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"f","args":{}}}]}}]}`,
		"google prompt blocked":         `{"promptFeedback":{"blockReason":"SAFETY"}}`,
		"bedrock tool use":              `{"output":{"message":{"content":[{"toolUse":{"toolUseId":"t","name":"f","input":{}}}]}}}`,
		"embeddings":                    `{"object":"list","data":[{"object":"embedding","embedding":[0.1,0.2],"index":0}]}`,
		"ollama embed":                  `{"model":"m","embeddings":[[0.1]]}`,
		"google embed":                  `{"embedding":{"values":[0.1]}}`,
		"model list":                    `{"object":"list","data":[{"id":"gpt-4o","object":"model"}]}`,
		"google model list":             `{"models":[{"name":"models/gemini"}]}`,
		"moderation":                    `{"id":"m","results":[{"flagged":false,"categories":{}}]}`,
		"anthropic count":               `{"input_tokens":12}`,
		"google count":                  `{"totalTokens":12}`,
		"anthropic redacted thinking":   `{"type":"message","content":[{"type":"redacted_thinking","data":"xyz"},{"type":"tool_use","id":"t","name":"x","input":{}}]}`,
		"responses encrypted reasoning": `{"object":"response","output":[{"type":"reasoning","summary":[],"encrypted_content":"xyz"}]}`,
		// vhgj.235: an image or a tool call is shown, so the body is
		// text-free rather than unreadable.
		"openai legacy function call": `{"choices":[{"message":{"role":"assistant","content":null,"function_call":{"name":"f","arguments":"{}"}}}]}`,
		"openai image":                `{"choices":[{"message":{"role":"assistant","content":null,"images":[{"type":"image_url","image_url":{"url":"data:x"}}]}}]}`,
		"gemini image":                `{"candidates":[{"content":{"parts":[{"inlineData":{"mimeType":"image/png","data":"x"}}]}}]}`,
		"responses image generation":  `{"object":"response","output":[{"type":"image_generation_call","result":"x"}]}`,
		"bedrock redacted reasoning":  `{"output":{"message":{"content":[{"reasoningContent":{"redactedContent":"eA=="}}]}}}`,
	}
	for name, body := range noText {
		if _, err := ExtractResponseText(models.OPENAI, []byte(body)); !errors.Is(err, ErrNoResponseText) {
			t.Errorf("%s: want ErrNoResponseText, got %v", name, err)
		}
	}
	unreadable := map[string]string{
		"not json":                     `SECRET plain text`,
		"json array":                   `["SECRET"]`,
		"unknown field":                `{"answer_text":"SECRET"}`,
		"choice of an unknown shape":   `{"choices":[{"index":0,"output":"SECRET"}]}`,
		"empty choices":                `{"choices":[]}`,
		"message is a string":          `{"message":"SECRET"}`,
		"content is a string":          `{"type":"message","content":"SECRET"}`,
		"generations of unknown shape": `{"generations":[{"answer":"SECRET"}]}`,
		// A part whose text is not a string is not skipped as text-free
		// (vhgj.232).
		"part text is an object":    `{"choices":[{"message":{"content":[{"type":"text","text":{"value":"SECRET"}}]}}]}`,
		"anthropic text is a list":  `{"type":"message","content":[{"type":"text","text":["SECRET"]}]}`,
		"gemini text is a number":   `{"candidates":[{"content":{"parts":[{"text":42}]}}]}`,
		"reasoning is not a string": `{"choices":[{"message":{"reasoning":{"text":"SECRET"},"content":null}}]}`,
		// vhgj.235: a known envelope with no text field, tool call or image
		// has its text where the gateway does not look.
		"openai message, unknown field only": `{"choices":[{"message":{"role":"assistant","answer":"SECRET"}}]}`,
		"openai message, null content only":  `{"choices":[{"message":{"role":"assistant","content":null}}]}`,
		"anthropic block of unknown type":    `{"type":"message","content":[{"type":"text_v9","body":"SECRET"}]}`,
		"anthropic empty content":            `{"type":"message","content":[]}`,
		"gemini part of unknown shape":       `{"candidates":[{"content":{"parts":[{"body":"SECRET"}]}}]}`,
		"gemini candidate with no parts":     `{"candidates":[{"content":{"role":"model"}}]}`,
		"bedrock block of unknown shape":     `{"output":{"message":{"content":[{"answer":"SECRET"}]}}}`,
		"responses item of unknown type":     `{"object":"response","output":[{"type":"message_v2","content":[{"type":"output_text_v2","text":"SECRET"}]}]}`,
		"empty generations":                  `{"generations":[]}`,
		// vhgj.237: an empty text field is no text, so the answer in an
		// unknown field beside it is not passed as text-free, and neither is
		// a plain empty answer with no refusal signal.
		"openai empty content and an unknown field": `{"choices":[{"message":{"role":"assistant","content":"","answer":"SECRET"}}]}`,
		"anthropic empty text and an unknown block": `{"type":"message","content":[{"type":"text","text":""},{"type":"text_v9","body":"SECRET"}]}`,
		"openai empty answer":                       `{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"stop"}]}`,
		"gemini empty text":                         `{"candidates":[{"content":{"parts":[{"text":""}]},"finishReason":"STOP"}]}`,
		// vhgj.238 probes: text the gateway does not read beside a refusal.
		"openai choice-level field, content_filter": `{"choices":[{"message":{"role":"assistant","content":null},"finish_reason":"content_filter","answer":"SECRET"}]}`,
		"openai top-level field, content_filter":    `{"choices":[{"message":{"role":"assistant","content":null},"finish_reason":"content_filter"}],"output_text":"SECRET"}`,
		"n=2, refusal beside an unread choice":      `{"choices":[{"index":0,"message":{"role":"assistant","content":null},"finish_reason":"content_filter"},{"index":1,"message":{"role":"assistant","content":null},"finish_reason":"stop","answer":"SECRET"}]}`,
		"gemini candidate-level field, SAFETY":      `{"candidates":[{"finishReason":"SAFETY","output":"SECRET"}]}`,
		"gemini content.text, SAFETY":               `{"candidates":[{"finishReason":"SAFETY","content":{"role":"model","text":"SECRET"}}]}`,
		"gemini SAFETY beside an unread candidate":  `{"candidates":[{"finishReason":"SAFETY"},{"finishReason":"STOP","content":{"parts":[{"body":"SECRET"}]}}]}`,
		"anthropic top-level field, refusal":        `{"type":"message","content":[],"stop_reason":"refusal","completion_text":"SECRET"}`,
		"anthropic text block with body, refusal":   `{"type":"message","content":[{"type":"text","body":"SECRET"}],"stop_reason":"refusal"}`,
		// 8ytn: a vendor refusal with no text is no exception.
		"openai content_filter":                `{"choices":[{"index":0,"message":{"role":"assistant","content":null},"finish_reason":"content_filter"}]}`,
		"gemini SAFETY":                        `{"candidates":[{"finishReason":"SAFETY","safetyRatings":[]}]}`,
		"anthropic refusal":                    `{"type":"message","role":"assistant","content":[],"stop_reason":"refusal"}`,
		"content_filter with an unknown field": `{"choices":[{"message":{"role":"assistant","content":null,"answer":"SECRET"},"finish_reason":"content_filter"}]}`,
		"gemini SAFETY with an unknown part":   `{"candidates":[{"content":{"parts":[{"body":"SECRET"}]},"finishReason":"SAFETY"}]}`,
		"anthropic refusal with unknown block": `{"type":"message","content":[{"type":"text_v9","body":"SECRET"}],"stop_reason":"refusal"}`,
	}
	for name, body := range unreadable {
		_, err := ExtractResponseText(models.OPENAI, []byte(body))
		if err == nil || errors.Is(err, ErrNoResponseText) {
			t.Errorf("%s: want an unreadable error, got %v", name, err)
		}
	}
}

// 8ytn: an answer with no readable content names the vendor's finish
// reason, from a fixed list only, so a client sees why it was blocked.
func TestExtractResponseText_NoReadableContentNamesTheReason(t *testing.T) {
	cases := map[string]string{
		`{"choices":[{"message":{"role":"assistant","content":null},"finish_reason":"content_filter"}]}`:        "upstream returned no readable content (finish_reason: content_filter)",
		`{"candidates":[{"finishReason":"SAFETY"}]}`:                                                            "upstream returned no readable content (finishReason: SAFETY)",
		`{"candidates":[{"finishReason":3}]}`:                                                                   "upstream returned no readable content (finishReason: SAFETY)",
		`{"candidates":[{"finishReason":7}]}`:                                                                   "upstream returned no readable content (finishReason: unrecognized)",
		`{"candidates":[{"finishReason":"RECITATION"},{"finishReason":"SPII"}]}`:                                "upstream returned no readable content (finishReason: RECITATION, finishReason: SPII)",
		`{"type":"message","content":[],"stop_reason":"refusal"}`:                                               "upstream returned no readable content (stop_reason: refusal)",
		`{"choices":[{"message":{"role":"assistant","content":""},"finish_reason":"<script>SECRET</script>"}]}`: "upstream returned no readable content (finish_reason: unrecognized)",
		`{"choices":[{"message":{"role":"assistant","answer":"SECRET"}}]}`:                                      "upstream returned no readable content",
	}
	for body, want := range cases {
		_, err := ExtractResponseText(models.OPENAI, []byte(body))
		var nr *NoReadableContentError
		if !errors.As(err, &nr) || errors.Is(err, ErrNoResponseText) {
			t.Errorf("%s: want a NoReadableContentError, got %v", body, err)
			continue
		}
		if err.Error() != want {
			t.Errorf("%s: got %q, want %q", body, err.Error(), want)
		}
	}
	if got := FinishReason([]byte(`{"type":"message_delta","delta":{"stop_reason":"refusal"}}`)); got != "stop_reason: refusal" {
		t.Errorf("message_delta: got %q", got)
	}
}

// The per-chunk extractor reads a text completions stream (choices[].text)
// and every choice.
func TestExtractStreamingChunkText_Completions(t *testing.T) {
	chunk := []byte("data: {\"choices\":[{\"index\":0,\"text\":\"SECRET \"},{\"index\":1,\"text\":\"two\"}]}\n\ndata: [DONE]\n\n")
	if got := ExtractStreamingChunkText(models.OPENAI, chunk); got != "SECRET two" {
		t.Errorf("got %q", got)
	}
}
