package switches

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/responses"
)

// ErrNoResponseText marks an ExtractResponseText error for a response that
// parsed but carries no text (one made only of tool calls, say), as against
// one that could not be read.
var ErrNoResponseText = errors.New("no text in response")

// noTextError is an error that is ErrNoResponseText with its own message.
type noTextError string

func (e noTextError) Error() string        { return string(e) }
func (e noTextError) Is(target error) bool { return target == ErrNoResponseText }

// ExtractResponseText extracts the assistant/model message content from a vendor-specific response body
// This leverages the existing vendor parsers for consistency
// Returns the response text that would be sent to the user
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

	switch vendor {
	case models.OPENAI, models.OLLAMA:
		var resp responses.OpenAIResponse
		if err := json.Unmarshal(responseBody, &resp); err != nil {
			return "", fmt.Errorf("failed to parse OpenAI response: %w", err)
		}
		if len(resp.Choices) == 0 {
			if text, ok := responsesOutputText(responseBody); ok {
				return text, nil
			}
			return "", fmt.Errorf("no choices in OpenAI response")
		}
		return resp.Choices[0].Message.Content, nil

	case models.ANTHROPIC:
		var resp responses.AnthropicResponse
		if err := json.Unmarshal(responseBody, &resp); err != nil {
			return "", fmt.Errorf("failed to parse Anthropic response: %w", err)
		}
		// Concatenate all text content blocks
		var fullText string
		for _, content := range resp.Content {
			if content.GetType() == "text" {
				// Type assert to TextContent to access Text field
				if textContent, ok := content.(*responses.TextContent); ok {
					fullText += textContent.Text
				}
			}
		}
		if fullText == "" {
			return "", noTextError("no text content in Anthropic response")
		}
		return fullText, nil

	case models.GOOGLEAI, models.VERTEX:
		var resp responses.GoogleAIChatResponse
		if err := json.Unmarshal(responseBody, &resp); err != nil {
			return "", fmt.Errorf("failed to parse Google AI response: %w", err)
		}
		if len(resp.Candidates) == 0 {
			return "", fmt.Errorf("no candidates in Google AI response")
		}
		// Concatenate all text parts from first candidate
		var fullText string
		for _, part := range resp.Candidates[0].Content.Parts {
			fullText += part.Text
		}
		if fullText == "" {
			return "", noTextError("no text content in Google AI response")
		}
		return fullText, nil

	case models.BEDROCK:
		var resp responses.BedrockConverseResponse
		if err := json.Unmarshal(responseBody, &resp); err != nil {
			return "", fmt.Errorf("failed to parse Bedrock Converse response: %w", err)
		}
		var fullText string
		for _, c := range resp.Output.Message.Content {
			fullText += c.Text
		}
		if fullText == "" {
			return "", noTextError("no text content in Bedrock response")
		}
		return fullText, nil

	default:
		// For unknown vendors, try OpenAI format as it's most common
		var resp responses.OpenAIResponse
		if err := json.Unmarshal(responseBody, &resp); err != nil {
			return "", fmt.Errorf("unsupported vendor for response extraction: %s", vendor)
		}
		if len(resp.Choices) == 0 {
			return "", fmt.Errorf("no choices in response")
		}
		return resp.Choices[0].Message.Content, nil
	}
}

// hasChoices reports whether a body has a top-level choices field.
func hasChoices(body []byte) bool {
	var probe struct {
		Choices json.RawMessage `json:"choices"`
	}
	return json.Unmarshal(body, &probe) == nil && len(probe.Choices) > 0
}

// responsesOutputText reads the text of an OpenAI Responses API body: the
// output_text and refusal parts of its message items, in order (parts of
// one message joined, messages one per line). ok is false for a body with no
// output array; a body whose output holds only tool calls or reasoning has
// no text.
func responsesOutputText(body []byte) (string, bool) {
	var resp struct {
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			} `json:"content"`
		} `json:"output"`
	}
	if json.Unmarshal(body, &resp) != nil || resp.Output == nil {
		return "", false
	}
	var messages []string
	for _, item := range resp.Output {
		if item.Type != "message" {
			continue
		}
		var b strings.Builder
		for _, part := range item.Content {
			switch part.Type {
			case "output_text":
				b.WriteString(part.Text)
			case "refusal":
				b.WriteString(part.Refusal)
			}
		}
		if b.Len() > 0 {
			messages = append(messages, b.String())
		}
	}
	return strings.Join(messages, "\n"), true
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

// extractOpenAIChunkText extracts text from OpenAI SSE chunk
func extractOpenAIChunkText(chunk []byte) string {
	var chunkData struct {
		Choices []struct {
			Delta struct {
				Content string `json:"content"`
			} `json:"delta"`
		} `json:"choices"`
	}

	if err := json.Unmarshal(chunk, &chunkData); err != nil {
		return ""
	}

	if len(chunkData.Choices) == 0 {
		return ""
	}

	return chunkData.Choices[0].Delta.Content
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
