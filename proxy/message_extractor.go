package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// MessageExtractor converts vendor-specific request formats to langchaingo MessageContent
type MessageExtractor interface {
	// ExtractMessages parses the request body and returns normalized messages.
	// The error is errUnreadableMessages when the body carries messages that
	// can't be read; any other error means it is not a request of this format.
	ExtractMessages(r *http.Request, body []byte) ([]llms.MessageContent, error)

	// VendorName returns the vendor this extractor handles
	VendorName() string
}

// errUnreadableMessages is the error for a request that does carry messages,
// but in a shape its extractor can't read. Request filters must not run on
// such a request as if it had none: a script reading input.messages would let
// it through unseen.
var errUnreadableMessages = errors.New("the messages can't be read")

// decodeMessages decodes a JSON body into T, a struct of only the fields that
// hold the messages, so the type of any other field does not matter. The error
// is errUnreadableMessages when one of T's fields has an unexpected type, and
// another error when the body is not a JSON object.
func decodeMessages[T any](body []byte) (T, error) {
	var v, again T
	err := json.Unmarshal(body, &v)
	var typeErr *json.UnmarshalTypeError
	if !errors.As(err, &typeErr) || !bytes.HasPrefix(bytes.TrimLeft(body, " \t\r\n"), []byte("{")) {
		return v, err
	}
	// A number no float64 holds (1e999), in a field nobody reads, is such an
	// error too: decode again without converting numbers.
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	err = dec.Decode(&again)
	if errors.As(err, &typeErr) {
		return again, fmt.Errorf("%w: %s has an unexpected type", errUnreadableMessages, typeErr.Field)
	}
	return again, err
}

// encoding/json fills a struct field from a key in any letter case, the last
// one in the body winning, while vendors read only the exact spelling: an added
// "Messages": [] would hide the messages from the filters. So each struct here
// names a field twice. A key goes to the field with exactly its spelling, or
// else to the first one that differs only in case (encoding/json documents that
// order in cachedTypeFields); the upper-case one comes first and takes every
// other spelling. Its type decides what becomes of them.
type (
	// ignoredKey drops the value, as the vendor does.
	ignoredKey struct{}
	// refusedKey refuses the request, for a vendor that reads any spelling.
	refusedKey struct{}
)

func (*ignoredKey) UnmarshalJSON([]byte) error { return nil }

func (*refusedKey) UnmarshalJSON([]byte) error {
	return fmt.Errorf("%w: a key's letter case is wrong", errUnreadableMessages)
}

// checkContent says what is wrong with an OpenAI or Anthropic content that
// holds something the extractors would pass over without knowing what it is:
// it must be a string or a list of typed parts, and a text part's text a
// string. Parts of other types are fine.
func checkContent(content any) error {
	switch v := content.(type) {
	case nil, string:
		return nil
	case []any:
		for i, p := range v {
			if p == nil {
				continue
			}
			part, _ := p.(map[string]any)
			typ, ok := part["type"].(string)
			if !ok {
				return fmt.Errorf("[%d] is not a content part with a type", i)
			}
			if typ != "text" || part["text"] == nil {
				continue
			}
			if _, ok := part["text"].(string); !ok {
				return fmt.Errorf("[%d].text is not a string", i)
			}
		}
		return nil
	}
	return errors.New(" is neither a string nor a list")
}

// MessageExtractorRegistry manages extractors for different vendors
type MessageExtractorRegistry struct {
	extractors map[string]MessageExtractor
}

// NewMessageExtractorRegistry creates a new registry for message extractors
func NewMessageExtractorRegistry() *MessageExtractorRegistry {
	return &MessageExtractorRegistry{
		extractors: make(map[string]MessageExtractor),
	}
}

// Register adds a message extractor to the registry
func (r *MessageExtractorRegistry) Register(extractor MessageExtractor) {
	r.extractors[strings.ToLower(extractor.VendorName())] = extractor
}

// Extract uses the appropriate extractor to parse messages from the request
func (r *MessageExtractorRegistry) Extract(vendor string, req *http.Request, body []byte) ([]llms.MessageContent, error) {
	extractor, ok := r.extractors[strings.ToLower(vendor)]
	if !ok {
		return nil, fmt.Errorf("no message extractor for vendor: %s", vendor)
	}
	return extractor.ExtractMessages(req, body)
}

// MessageTools names the tool behind each message Extract returns, for
// formats whose extractor knows them (scripting.ScriptInput.MessageTools);
// nil for the others.
func (r *MessageExtractorRegistry) MessageTools(vendor string, body []byte) []scripting.MessageTool {
	mt, ok := r.extractors[strings.ToLower(vendor)].(interface {
		messageTools(body []byte) []scripting.MessageTool
	})
	if !ok {
		return nil
	}
	return mt.messageTools(body)
}

// FailsClosed reports whether a request the format's extractor cannot read
// is refused when the LLM has request filters, instead of being screened as
// an empty prompt.
func (r *MessageExtractorRegistry) FailsClosed(vendor string) bool {
	fc, ok := r.extractors[strings.ToLower(vendor)].(interface{ failClosed() bool })
	return ok && fc.failClosed()
}

// OpenAIMessageExtractor extracts messages from OpenAI-format requests
type OpenAIMessageExtractor struct{}

// VendorName returns "openai"
func (e *OpenAIMessageExtractor) VendorName() string {
	return "openai"
}

// openAIRequest is the part of a chat request that holds the messages; V is
// what becomes of a key in another letter case.
type openAIRequest[V any] struct {
	OtherMessages V `json:"MESSAGES"`
	Messages      []struct {
		OtherRole    V      `json:"ROLE"`
		Role         string `json:"role"`
		OtherContent V      `json:"CONTENT"`
		Content      any    `json:"content"`
	} `json:"messages"`
}

// ExtractMessages wraps the existing ChatCompletionRequest.GetMessages()
// method, on a request holding only what that method reads.
func (e *OpenAIMessageExtractor) ExtractMessages(r *http.Request, body []byte) ([]llms.MessageContent, error) {
	return openAIMessages[ignoredKey](body)
}

func openAIMessages[V any](body []byte) ([]llms.MessageContent, error) {
	in, err := decodeMessages[openAIRequest[V]](body)
	if err != nil {
		return nil, fmt.Errorf("invalid OpenAI request: %w", err)
	}
	req := &ChatCompletionRequest{Messages: make([]Message, len(in.Messages))}
	for i, m := range in.Messages {
		if err := checkContent(m.Content); err != nil {
			return nil, fmt.Errorf("invalid OpenAI request: %w: messages[%d].content%v", errUnreadableMessages, i, err)
		}
		req.Messages[i] = Message{Role: m.Role, Content: m.Content}
	}
	// Reuse existing GetMessages() from translator_models.go
	return req.GetMessages(), nil
}

// AnthropicMessageExtractor extracts messages from Anthropic-format requests
type AnthropicMessageExtractor struct{}

// VendorName returns "anthropic"
func (e *AnthropicMessageExtractor) VendorName() string {
	return "anthropic"
}

// ExtractMessages parses Anthropic's format (separate system field + messages array)
func (e *AnthropicMessageExtractor) ExtractMessages(r *http.Request, body []byte) ([]llms.MessageContent, error) {
	type request struct {
		OtherSystem   ignoredKey  `json:"SYSTEM"`
		System        interface{} `json:"system"` // string or array of content blocks
		OtherMessages ignoredKey  `json:"MESSAGES"`
		Messages      []struct {
			OtherRole    ignoredKey  `json:"ROLE"`
			Role         string      `json:"role"`
			OtherContent ignoredKey  `json:"CONTENT"`
			Content      interface{} `json:"content"` // string or array of content blocks
		} `json:"messages"`
	}

	req, err := decodeMessages[request](body)
	if err != nil {
		return nil, fmt.Errorf("invalid Anthropic request: %w", err)
	}
	if err := checkContent(req.System); err != nil {
		return nil, fmt.Errorf("invalid Anthropic request: %w: system%v", errUnreadableMessages, err)
	}

	messages := []llms.MessageContent{}

	// Add system message first if present
	if req.System != nil {
		systemText := e.extractContent(req.System)
		if systemText != "" {
			messages = append(messages, llms.MessageContent{
				Role:  llms.ChatMessageTypeSystem,
				Parts: []llms.ContentPart{llms.TextPart(systemText)},
			})
		}
	}

	// Convert messages array
	for i, msg := range req.Messages {
		if err := checkContent(msg.Content); err != nil {
			return nil, fmt.Errorf("invalid Anthropic request: %w: messages[%d].content%v", errUnreadableMessages, i, err)
		}
		content := e.extractContent(msg.Content)
		role := e.convertRole(msg.Role)

		messages = append(messages, llms.MessageContent{
			Role:  role,
			Parts: []llms.ContentPart{llms.TextPart(content)},
		})
	}

	return messages, nil
}

// extractContent handles both string and array content formats
func (e *AnthropicMessageExtractor) extractContent(content interface{}) string {
	switch v := content.(type) {
	case string:
		return v
	case []interface{}:
		text := ""
		for _, block := range v {
			if blockMap, ok := block.(map[string]interface{}); ok {
				if blockType, ok := blockMap["type"].(string); ok && blockType == "text" {
					if t, ok := blockMap["text"].(string); ok {
						text += t
					}
				}
			}
		}
		return text
	default:
		return ""
	}
}

// convertRole maps Anthropic roles to langchaingo types
func (e *AnthropicMessageExtractor) convertRole(role string) llms.ChatMessageType {
	switch role {
	case "user":
		return llms.ChatMessageTypeHuman
	case "assistant":
		return llms.ChatMessageTypeAI
	default:
		return llms.ChatMessageTypeHuman
	}
}

// GoogleAIMessageExtractor extracts messages from Google AI/Vertex format requests
type GoogleAIMessageExtractor struct{}

// VendorName returns "google_ai"
func (e *GoogleAIMessageExtractor) VendorName() string {
	return "google_ai"
}

// googleList is a list in a Google request. Google also accepts a single
// object in its place, and its own examples send one.
type googleList[T any] []T

func (l *googleList[T]) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '{' {
		*l = make([]T, 1)
		return json.Unmarshal(b, &(*l)[0])
	}
	return json.Unmarshal(b, (*[]T)(l))
}

type (
	googlePart struct {
		OtherText ignoredKey `json:"TEXT"`
		Text      string     `json:"text"`
	}
	// googleContent and googleRequest take their lists as a slice or as a
	// googleList.
	googleContent[Parts any] struct {
		OtherRole  ignoredKey `json:"ROLE"`
		Role       string     `json:"role"` // "user" or "model"
		OtherParts ignoredKey `json:"PARTS"`
		Parts      Parts      `json:"parts"`
	}
	googleRequest[Parts, Contents any] struct {
		OtherSystemInstruction ignoredKey `json:"SYSTEMINSTRUCTION"`
		SystemInstruction      struct {
			OtherParts ignoredKey `json:"PARTS"`
			Parts      Parts      `json:"parts"`
		} `json:"systemInstruction"`
		OtherContents ignoredKey `json:"CONTENTS"`
		Contents      Contents   `json:"contents"`
	}
	googleSlices = googleRequest[[]googlePart, []googleContent[[]googlePart]]
	googleLists  = googleRequest[googleList[googlePart], googleList[googleContent[googleList[googlePart]]]]
)

// decodeGoogleMessages decodes a request with lists and, only if that fails,
// with single objects in their place: googleList costs several more passes
// over the body.
func decodeGoogleMessages(body []byte) (googleSlices, error) {
	req, err := decodeMessages[googleSlices](body)
	if !errors.Is(err, errUnreadableMessages) {
		return req, err
	}
	in, err := decodeMessages[googleLists](body)
	if err != nil {
		return googleSlices{}, err
	}
	req = googleSlices{}
	req.SystemInstruction.Parts = in.SystemInstruction.Parts
	for _, c := range in.Contents {
		req.Contents = append(req.Contents, googleContent[[]googlePart]{Role: c.Role, Parts: c.Parts})
	}
	return req, nil
}

// ExtractMessages parses Google AI's contents/parts structure
func (e *GoogleAIMessageExtractor) ExtractMessages(r *http.Request, body []byte) ([]llms.MessageContent, error) {
	req, err := decodeGoogleMessages(body)
	if err != nil {
		return nil, fmt.Errorf("invalid Google AI request: %w", err)
	}

	messages := []llms.MessageContent{}

	// Add system instruction if present
	if len(req.SystemInstruction.Parts) > 0 {
		systemText := ""
		for _, part := range req.SystemInstruction.Parts {
			systemText += part.Text
		}
		if systemText != "" {
			messages = append(messages, llms.MessageContent{
				Role:  llms.ChatMessageTypeSystem,
				Parts: []llms.ContentPart{llms.TextPart(systemText)},
			})
		}
	}

	// Convert contents
	for _, content := range req.Contents {
		text := ""
		for _, part := range content.Parts {
			text += part.Text
		}

		role := e.convertRole(content.Role)
		messages = append(messages, llms.MessageContent{
			Role:  role,
			Parts: []llms.ContentPart{llms.TextPart(text)},
		})
	}

	return messages, nil
}

// convertRole normalizes Google AI roles ("model" → ChatMessageTypeAI)
func (e *GoogleAIMessageExtractor) convertRole(role string) llms.ChatMessageType {
	if role == "model" {
		return llms.ChatMessageTypeAI
	}
	return llms.ChatMessageTypeHuman
}

// VertexMessageExtractor is an alias for GoogleAIMessageExtractor (same format)
type VertexMessageExtractor struct {
	GoogleAIMessageExtractor
}

// VendorName returns "vertex"
func (e *VertexMessageExtractor) VendorName() string {
	return "vertex"
}

// OllamaMessageExtractor uses OpenAI format
type OllamaMessageExtractor struct {
	OpenAIMessageExtractor
}

// VendorName returns "ollama"
func (e *OllamaMessageExtractor) VendorName() string {
	return "ollama"
}

// ExtractMessages reads the OpenAI format. Ollama is written in Go and reads a
// key in any letter case, so another spelling is refused, not ignored.
func (e *OllamaMessageExtractor) ExtractMessages(r *http.Request, body []byte) ([]llms.MessageContent, error) {
	return openAIMessages[refusedKey](body)
}
