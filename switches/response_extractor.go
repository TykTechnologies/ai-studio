package switches

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/guardrails/segments"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
)

// ErrNoResponseText marks an ExtractResponseText error for a response that
// parsed but carries no text (one made only of tool calls, say), as against
// one that could not be read.
var ErrNoResponseText = errors.New("no text in response")

// noTextError is an error that is ErrNoResponseText with its own message.
type noTextError string

func (e noTextError) Error() string        { return string(e) }
func (e noTextError) Is(target error) bool { return target == ErrNoResponseText }

// ExtractResponseText extracts the generated text of a whole (not streamed)
// response body for the response filters. The body is read by its shape, not
// by the LLM's vendor, because one vendor serves several shapes (OpenAI chat
// and text completions and the Responses API; Ollama's native and
// OpenAI-compatible endpoints; Bedrock Converse and each model family's
// InvokeModel body; Vertex serving Anthropic models).
//
// An error wrapping ErrNoResponseText is a body of a known shape that carries
// no text (tool calls only, embeddings, a model list). Any other error is a
// body the gateway cannot read, which a response guardrail treats as an
// extraction failure under its fail mode (TAS-94 D1): a shape this function
// does not know is never passed as text-free. Nor is a known envelope that
// shows no text (an empty text field does not count), tool call or image (a
// message with its answer in a field the gateway does not read, a content
// block of an unknown type, an empty answer, a vendor's refusal), as for a
// stream that ends without one (TAS-94 vhgj.235, vhgj.237): the error is a
// *NoReadableContentError naming the vendor's finish reason.
func ExtractResponseText(vendor models.Vendor, responseBody []byte) (string, error) {
	// Decision models answer typed questions instead of generating text, in
	// either the OpenAI or the System One format. Filters get the answers
	// rendered one per line ("topic: choice=billing (confidence 0.9)").
	// A chat completion always carries choices; only a body without them is
	// taken for a decision, so a chat response that happens to have an
	// "answers" field keeps its normal extraction.
	if _, ok := decisions.DetectResponseFormat(responseBody); ok && !hasChoices(responseBody) {
		resp, err := decisions.ParseResponse(responseBody, nil)
		if err != nil {
			return "", fmt.Errorf("failed to parse decision response: %w", err)
		}
		return decisions.RenderAnswers(resp), nil
	}
	if vendor == models.SYSTEMONE {
		return "", fmt.Errorf("no answers in decision response")
	}

	var body map[string]json.RawMessage
	if err := json.Unmarshal(responseBody, &body); err != nil {
		return "", fmt.Errorf("failed to parse %s response: %w", vendor, err)
	}
	var t textReading
	if !t.read(body) {
		return "", fmt.Errorf("unrecognized %s response: no field the gateway reads text from", vendor)
	}
	if !t.shown {
		return "", &NoReadableContentError{Reason: FinishReason(responseBody)}
	}
	if len(t.texts) == 0 {
		return "", noTextError(fmt.Sprintf("no text content in %s response", vendor))
	}
	return strings.Join(t.texts, "\n"), nil
}

// textReading collects the text of a response body: one entry per choice,
// candidate or message, the parts of each joined as they came.
type textReading struct {
	texts []string
	// shown: the body showed text (an empty text field does not count), a
	// tool call or an image, or is a shape that carries no text (embeddings,
	// a list, a count, redacted or encrypted reasoning). A body that shows
	// none has its text, if any, where the gateway does not look, as for a
	// stream that ends with no text (vhgj.237).
	shown bool
}

func (t *textReading) add(s string) {
	if s != "" {
		t.texts = append(t.texts, s)
		t.shown = true
	}
}

// read reads body by its shape and reports whether it knew the shape.
func (t *textReading) read(body map[string]json.RawMessage) bool {
	str := func(key string) (string, bool) {
		var s string
		return s, json.Unmarshal(body[key], &s) == nil && body[key] != nil
	}
	switch {
	case body["choices"] != nil:
		// OpenAI chat completions (message) and text completions (text),
		// and every OpenAI-compatible endpoint.
		return t.choices(body["choices"])
	case body["candidates"] != nil:
		// Google AI and Vertex (Gemini).
		return t.candidates(body["candidates"])
	case body["promptFeedback"] != nil:
		// Gemini refused the prompt: no candidates, nothing generated.
		t.shown = true
		return true
	case body["output"] != nil:
		if text, shown, ok := responsesOutputText(body["output"]); ok {
			// OpenAI Responses API.
			t.add(text)
			t.shown = t.shown || shown
			return true
		}
		// Bedrock Converse, and Nova's InvokeModel body.
		var out struct {
			Message *struct {
				Content []json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(body["output"], &out) != nil || out.Message == nil {
			return false
		}
		return t.parts(out.Message.Content)
	case body["content"] != nil:
		// Anthropic Messages (also from Vertex and Bedrock InvokeModel).
		var blocks []json.RawMessage
		if json.Unmarshal(body["content"], &blocks) != nil {
			return false
		}
		return t.parts(blocks)
	case body["message"] != nil:
		// Ollama /api/chat.
		return t.message(body["message"])
	}
	// Bodies whose text is one string field: Ollama /api/generate
	// (response, and its reasoning in thinking), Anthropic text completions
	// (completion), Bedrock InvokeModel for Llama (generation),
	// transcriptions and Cohere (text).
	for _, key := range []string{"response", "completion", "generation", "text"} {
		if s, ok := str(key); ok {
			if body["thinking"] != nil {
				thinking, ok := str("thinking")
				if !ok && string(body["thinking"]) != "null" {
					return false
				}
				t.add(thinking)
			}
			t.add(s)
			return true
		}
	}
	// Lists of generations, each with its text: Mistral (outputs), Cohere
	// (generations), Titan (results[].outputText).
	for _, key := range []string{"outputs", "generations", "results"} {
		if body[key] == nil {
			continue
		}
		var items []struct {
			Text       *string `json:"text"`
			OutputText *string `json:"outputText"`
		}
		if json.Unmarshal(body[key], &items) != nil {
			return false
		}
		for _, it := range items {
			switch {
			case it.Text != nil:
				t.add(*it.Text)
			case it.OutputText != nil:
				t.add(*it.OutputText)
			case key != "results":
				return false
			}
			// A results entry with neither is a moderation result: no text.
			t.shown = true
		}
		return true
	}
	// Answers that carry no generated text: embeddings (data, embedding,
	// embeddings), model and file lists (data, models), and token counts.
	for _, key := range []string{"data", "embedding", "embeddings", "models", "input_tokens", "totalTokens"} {
		if body[key] != nil {
			t.shown = true
			return true
		}
	}
	return false
}

// choices reads OpenAI choices. Every choice is read (n > 1), and a choice
// with none of message, text or delta is not a shape the gateway knows.
func (t *textReading) choices(raw json.RawMessage) bool {
	var choices []map[string]json.RawMessage
	if json.Unmarshal(raw, &choices) != nil || len(choices) == 0 {
		return false
	}
	for _, c := range choices {
		known := false
		if c["message"] != nil {
			if !t.message(c["message"]) {
				return false
			}
			known = true
		}
		if c["delta"] != nil {
			if !t.message(c["delta"]) {
				return false
			}
			known = true
		}
		if c["text"] != nil {
			var s string
			if json.Unmarshal(c["text"], &s) != nil {
				return false
			}
			t.add(s)
			known = true
		}
		if !known {
			return false
		}
	}
	return true
}

// message reads a chat message: its reasoning (reasoning_content from
// DeepSeek and vLLM, reasoning from Ollama's and OpenRouter's
// OpenAI-compatible endpoints, thinking from Ollama /api/chat), its content
// (a string or a list of parts), a refusal, and an audio answer's
// transcript. Reasoning reaches the client like the answer, so it is
// screened like the answer. Tool calls (and images) carry no text.
func (t *textReading) message(raw json.RawMessage) bool {
	var m struct {
		ReasoningContent *string         `json:"reasoning_content"`
		Reasoning        *string         `json:"reasoning"`
		Thinking         *string         `json:"thinking"`
		Content          json.RawMessage `json:"content"`
		Refusal          *string         `json:"refusal"`
		Audio            *struct {
			Transcript string `json:"transcript"`
		} `json:"audio"`
		ToolCalls    []json.RawMessage `json:"tool_calls"`
		FunctionCall json.RawMessage   `json:"function_call"`
		Images       []json.RawMessage `json:"images"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	for _, r := range []*string{m.ReasoningContent, m.Reasoning, m.Thinking} {
		if r != nil {
			t.add(*r)
		}
	}
	var b strings.Builder
	var s string
	var parts []json.RawMessage
	switch {
	case len(m.Content) == 0 || string(m.Content) == "null":
	case json.Unmarshal(m.Content, &s) == nil:
		b.WriteString(s)
	case json.Unmarshal(m.Content, &parts) == nil:
		text, shown, ok := partsText(parts)
		if !ok {
			return false
		}
		b.WriteString(text)
		t.shown = t.shown || shown
	default:
		return false
	}
	if m.Refusal != nil {
		b.WriteString(*m.Refusal)
	}
	if m.Audio != nil {
		b.WriteString(m.Audio.Transcript)
	}
	if len(m.ToolCalls) > 0 || present(m.FunctionCall) || len(m.Images) > 0 {
		t.shown = true
	}
	t.add(b.String())
	return true
}

// present reports whether a JSON field was sent with a value.
func present(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// candidates reads every Gemini candidate's text parts.
func (t *textReading) candidates(raw json.RawMessage) bool {
	var cands []struct {
		Content struct {
			Parts []json.RawMessage `json:"parts"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &cands) != nil {
		return false
	}
	for _, c := range cands {
		if !t.parts(c.Content.Parts) {
			return false
		}
	}
	return true
}

// parts adds the text of one message's parts, and reports whether every
// part could be read.
func (t *textReading) parts(parts []json.RawMessage) bool {
	text, shown, ok := partsText(parts)
	t.add(text)
	t.shown = t.shown || shown
	return ok
}

// partsText joins the text of a list of content parts or blocks: the text
// (or refusal) of every part that has one, whatever its type, so a text part
// of a type added later is still screened, and reasoning: Anthropic thinking
// blocks (thinking), Bedrock Converse reasoningContent.reasoningText.text,
// and Gemini thought parts (text). Tool calls, images, and redacted or
// encrypted reasoning have no text. shown is true when a part has text (an
// empty text field does not count), or is a tool call, an image or redacted
// reasoning (Anthropic tool_use, image and redacted_thinking blocks, Bedrock
// toolUse, image and reasoningContent, Gemini functionCall, inlineData and
// fileData). ok is false when a part does not decode (a text
// that is not a string, say): an extraction failure, never a part skipped
// as text-free (TAS-94 vhgj.232).
func partsText(parts []json.RawMessage) (text string, shown, ok bool) {
	var b strings.Builder
	inReasoning := false
	// write adds a part's text. A newline goes between reasoning and the
	// answer, either way round, so a detector sees where one ends: a secret
	// at the end of the reasoning does not run into the answer
	// (midsommar-clean-tz79). Parts of one kind are joined as they came.
	write := func(s *string, reasoning bool) {
		if s == nil || *s == "" {
			return
		}
		shown = true
		if b.Len() > 0 && reasoning != inReasoning {
			b.WriteByte('\n')
		}
		b.WriteString(*s)
		inReasoning = reasoning
	}
	for _, raw := range parts {
		var p struct {
			Type             string  `json:"type"`
			Thought          bool    `json:"thought"`
			Text             *string `json:"text"`
			Refusal          *string `json:"refusal"`
			Thinking         *string `json:"thinking"`
			ReasoningContent *struct {
				ReasoningText *struct {
					Text string `json:"text"`
				} `json:"reasoningText"`
			} `json:"reasoningContent"`
			ToolUse      json.RawMessage `json:"toolUse"`
			FunctionCall json.RawMessage `json:"functionCall"`
			InlineData   json.RawMessage `json:"inlineData"`
			FileData     json.RawMessage `json:"fileData"`
			Image        json.RawMessage `json:"image"`
		}
		if json.Unmarshal(raw, &p) != nil {
			return "", false, false
		}
		write(p.Thinking, true)
		write(reasoningText(p.ReasoningContent), true)
		// A Gemini thought part's text is reasoning.
		write(p.Text, p.Thought)
		write(p.Refusal, false)
		if strings.HasSuffix(p.Type, "tool_use") || p.Type == "image" || p.Type == "redacted_thinking" || p.ReasoningContent != nil ||
			present(p.ToolUse) || present(p.FunctionCall) || present(p.InlineData) || present(p.FileData) || present(p.Image) {
			shown = true
		}
	}
	return b.String(), shown, true
}

// reasoningText is a Bedrock reasoningContent block's text, nil when it has
// none (redacted reasoning).
func reasoningText(rc *struct {
	ReasoningText *struct {
		Text string `json:"text"`
	} `json:"reasoningText"`
}) *string {
	if rc == nil || rc.ReasoningText == nil {
		return nil
	}
	return &rc.ReasoningText.Text
}

// NoReadableContentError is a response of a known shape that shows no text,
// tool call or image: an extraction failure, which a response guardrail
// decides by its fail mode. A vendor's refusal or content filter is one
// too (midsommar-clean-8ytn); Reason names it so the client understands a
// block.
type NoReadableContentError struct {
	// Reason is the vendor's finish reason as FinishReason renders it, or
	// empty.
	Reason string
}

func (e *NoReadableContentError) Error() string {
	if e.Reason == "" {
		return "upstream returned no readable content"
	}
	return "upstream returned no readable content (" + e.Reason + ")"
}

// Finish reasons the gateway names in an error, per field. Only these are
// echoed, so a vendor (or anything posing as one) cannot put its own text
// in the client's error.
var finishReasons = map[string]map[string]bool{
	"finish_reason": keySet("stop", "length", "content_filter", "tool_calls", "function_call"),
	"finishReason": keySet("STOP", "MAX_TOKENS", "SAFETY", "RECITATION", "LANGUAGE", "OTHER", "BLOCKLIST",
		"PROHIBITED_CONTENT", "SPII", "MALFORMED_FUNCTION_CALL", "IMAGE_SAFETY", "UNEXPECTED_TOOL_CALL"),
	"stop_reason": keySet("end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn", "refusal"),
}

func keySet(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}

// FinishReason names the finish reasons a response body or stream event
// carries ("finish_reason: content_filter", "finishReason: SAFETY",
// "stop_reason: refusal"; several joined with ", "): OpenAI choices,
// Gemini candidates, an Anthropic message or a stream's message_delta. A
// value the gateway does not know is named "unrecognized".
func FinishReason(body []byte) string {
	var b struct {
		StopReason *string `json:"stop_reason"`
		Delta      struct {
			StopReason *string `json:"stop_reason"`
		} `json:"delta"`
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
		} `json:"choices"`
		Candidates []struct {
			FinishReason requestformat.GeminiFinishReason `json:"finishReason"`
		} `json:"candidates"`
	}
	if json.Unmarshal(body, &b) != nil {
		return ""
	}
	var out []string
	add := func(field string, v *string) {
		if v == nil || *v == "" {
			return
		}
		value := *v
		if !finishReasons[field][value] {
			value = "unrecognized"
		}
		s := field + ": " + value
		for _, o := range out {
			if o == s {
				return
			}
		}
		out = append(out, s)
	}
	add("stop_reason", b.StopReason)
	add("stop_reason", b.Delta.StopReason)
	for _, c := range b.Choices {
		add("finish_reason", c.FinishReason)
	}
	for _, c := range b.Candidates {
		reason := string(c.FinishReason)
		add("finishReason", &reason)
	}
	return strings.Join(out, ", ")
}

// hasChoices reports whether a body has a top-level choices field.
func hasChoices(body []byte) bool {
	var probe struct {
		Choices json.RawMessage `json:"choices"`
	}
	return json.Unmarshal(body, &probe) == nil && len(probe.Choices) > 0
}

// responsesOutputText reads the text of an OpenAI Responses API output
// array, in order (parts of one item joined, items one per line): the
// output_text and refusal parts of its message items, and the reasoning of
// its reasoning items (summary texts, and reasoning_text content from
// open-weight models). ok is false when output is not an array; an output
// holding only tool calls or encrypted reasoning has no text. shown is true
// when an item had text or is a tool call (a *_call item, image generation
// included), and for reasoning without text when nothing else in the output is
// unknown: reasoning must not hide an item the gateway cannot read.
func responsesOutputText(output json.RawMessage) (text string, shown, ok bool) {
	var items []struct {
		Type    string `json:"type"`
		Summary []struct {
			Text string `json:"text"`
		} `json:"summary"`
		Content []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Refusal string `json:"refusal"`
		} `json:"content"`
	}
	if json.Unmarshal(output, &items) != nil {
		return "", false, false
	}
	var messages []string
	reasoning, unknown := false, false
	for _, item := range items {
		var b strings.Builder
		switch item.Type {
		case "message":
			for _, part := range item.Content {
				switch part.Type {
				case "output_text":
					b.WriteString(part.Text)
				case "refusal":
					b.WriteString(part.Refusal)
				default:
					unknown = true
				}
			}
		case "reasoning":
			reasoning = true // encrypted, it is a known item with no text
			for _, s := range item.Summary {
				b.WriteString(s.Text)
			}
			for _, part := range item.Content {
				b.WriteString(part.Text)
			}
		case "mcp_list_tools", "compaction":
			// Known items with nothing the model says to the user.
		default:
			if segments.ResponsesCallType(item.Type) {
				shown = true
			} else {
				unknown = true
			}
		}
		if b.Len() > 0 {
			messages = append(messages, b.String())
		}
	}
	text = strings.Join(messages, "\n")
	return text, shown || text != "" || reasoning && !unknown, true
}

// ExtractStreamingChunkText extracts text from a streaming chunk
// Returns concatenated text from ALL SSE events in the chunk
// A single network read may contain multiple SSE events
func ExtractStreamingChunkText(vendor models.Vendor, chunk []byte) string {
	// Extract all SSE data payloads from the chunk
	dataPayloads := extractAllSSEDataPayloads(chunk)
	if len(dataPayloads) == 0 {
		return ""
	}

	// Extract text from each payload and concatenate
	var fullText strings.Builder
	for _, payload := range dataPayloads {
		var text string
		switch vendor {
		case models.OPENAI, models.OLLAMA:
			text = extractOpenAIChunkText(payload)
		case models.ANTHROPIC:
			text = extractAnthropicChunkText(payload)
		case models.GOOGLEAI, models.VERTEX:
			text = extractGoogleAIChunkText(payload)
		case models.BEDROCK:
			text = extractBedrockChunkText(payload)
		default:
			text = extractOpenAIChunkText(payload)
		}
		if text != "" {
			fullText.WriteString(text)
		}
	}

	return fullText.String()
}

// extractAllSSEDataPayloads extracts all "data: {...}" payloads from an SSE chunk
// A single chunk may contain multiple SSE events
func extractAllSSEDataPayloads(chunk []byte) [][]byte {
	chunkStr := string(chunk)
	lines := strings.Split(chunkStr, "\n")

	var payloads [][]byte
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data: ") {
			jsonData := strings.TrimPrefix(line, "data: ")
			jsonData = strings.TrimSpace(jsonData)

			// Skip [DONE] markers and empty data
			if jsonData != "" && jsonData != "[DONE]" {
				payloads = append(payloads, []byte(jsonData))
			}
		}
	}

	return payloads
}

// stripSSEFraming removes SSE framing from chunks
// Handles both simple format ("data: {...}") and event format ("event: ...\ndata: {...}")
func stripSSEFraming(chunk []byte) []byte {
	chunkStr := string(chunk)

	// Split by newlines to handle multi-line SSE events
	lines := strings.Split(chunkStr, "\n")

	// Find the line that starts with "data: "
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data: ") {
			jsonData := strings.TrimPrefix(line, "data: ")
			jsonData = strings.TrimSpace(jsonData)

			// Skip [DONE] markers and empty chunks
			if jsonData == "" || jsonData == "[DONE]" {
				return []byte{}
			}

			return []byte(jsonData)
		}
	}

	// No "data: " prefix found - might be raw JSON
	// Try to use as-is if it looks like JSON
	trimmed := strings.TrimSpace(chunkStr)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		return []byte(trimmed)
	}

	return []byte{}
}

// extractOpenAIChunkText extracts text from an OpenAI SSE chunk: every
// choice's chat delta, or its text on a text completions stream.
func extractOpenAIChunkText(chunk []byte) string {
	var chunkData struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
			Text string `json:"text"`
		} `json:"choices"`
	}

	if err := json.Unmarshal(chunk, &chunkData); err != nil {
		return ""
	}

	var b strings.Builder
	for _, c := range chunkData.Choices {
		b.WriteString(c.Delta.Content)
		b.WriteString(c.Text)
	}
	return b.String()
}

// extractAnthropicChunkText extracts text from Anthropic SSE chunk
func extractAnthropicChunkText(chunk []byte) string {
	var chunkData struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}

	if err := json.Unmarshal(chunk, &chunkData); err != nil {
		return ""
	}

	// Anthropic sends different chunk types, we want content_block_delta
	if chunkData.Type == "content_block_delta" && chunkData.Delta.Type == "text_delta" {
		return chunkData.Delta.Text
	}

	return ""
}

// extractGoogleAIChunkText extracts text from Google AI SSE chunk
func extractGoogleAIChunkText(chunk []byte) string {
	var chunkData struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text string `json:"text"`
				} `json:"parts"`
			} `json:"content"`
		} `json:"candidates"`
	}

	if err := json.Unmarshal(chunk, &chunkData); err != nil {
		return ""
	}

	if len(chunkData.Candidates) == 0 {
		return ""
	}

	// Concatenate all text parts
	var fullText string
	for _, part := range chunkData.Candidates[0].Content.Parts {
		fullText += part.Text
	}

	return fullText
}

// extractBedrockChunkText extracts text from a Bedrock ConverseStream SSE chunk.
// The SDK-mediated streaming proxy wraps decoded events as SSE JSON.
func extractBedrockChunkText(chunk []byte) string {
	var chunkData struct {
		ContentBlockIndex int `json:"contentBlockIndex"`
		Delta             struct {
			Text string `json:"text"`
		} `json:"delta"`
	}

	if err := json.Unmarshal(chunk, &chunkData); err != nil {
		return ""
	}

	return chunkData.Delta.Text
}
