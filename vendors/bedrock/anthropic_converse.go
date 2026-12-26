package bedrockVendor

import (
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

// This file holds pure converters between a simplified Anthropic Messages shape
// and the AWS Bedrock Converse API. The simplified types live here (mirroring the
// existing ChatMessage / ToolDef pattern) so the vendor package stays free of any
// dependency on the proxy package — the proxy translator maps its wire structs
// into these before calling in.

// --- Simplified Anthropic input types (proxy maps its wire structs into these) ---

// AnthropicMsg is one conversation turn with already-decoded content blocks.
type AnthropicMsg struct {
	Role   string // "user" | "assistant"
	Blocks []AnthropicBlock
}

// AnthropicBlock is a single content block. Only the fields relevant to its Type
// are populated.
type AnthropicBlock struct {
	Type string // "text" | "image" | "document" | "tool_use" | "tool_result"

	Text string // text

	// image and document: the decoded bytes (the proxy decodes the client's
	// base64 and maps its media type), never base64 text.
	ImageFormat types.ImageFormat
	DocFormat   types.DocumentFormat
	DocName     string // required by Bedrock; unique per request
	Bytes       []byte

	// tool_use
	ToolUseID string
	Name      string
	Input     map[string]any

	// tool_result: ResultBlocks are its text, image and document sub-blocks.
	// ResultText is used only when there are none (string content).
	ResultText   string
	ResultBlocks []AnthropicBlock
	IsError      bool

	// prompt caching: a cache breakpoint sits at (and includes) this block.
	// CacheTTL is "1h" to ask for a one-hour cache, empty for Bedrock's default.
	CachePoint bool
	CacheTTL   string
}

// AnthropicSystemBlock is a system-prompt block.
type AnthropicSystemBlock struct {
	Text       string
	CachePoint bool
	CacheTTL   string // see AnthropicBlock.CacheTTL
}

// AnthropicToolSpec is a tool definition.
type AnthropicToolSpec struct {
	Name        string
	Description string
	InputSchema map[string]any
	CachePoint  bool
	CacheTTL    string // see AnthropicBlock.CacheTTL
}

// AnthropicToolChoiceSpec controls tool selection ("auto" | "any" | "tool").
type AnthropicToolChoiceSpec struct {
	Type string
	Name string
}

// AnthropicOutBlock is a simplified output block (text or tool_use) the proxy
// maps back onto the Anthropic response wire format.
type AnthropicOutBlock struct {
	Type  string // "text" | "tool_use"
	Text  string
	ID    string
	Name  string
	Input map[string]any
}

// --- Converters ---

// AnthropicMessagesToConverse maps Anthropic messages + system blocks to the
// Converse request shape. cache_control markers become Bedrock cache points
// inserted immediately after the block they apply to.
func AnthropicMessagesToConverse(msgs []AnthropicMsg, system []AnthropicSystemBlock) ([]types.Message, []types.SystemContentBlock) {
	var converseMsgs []types.Message
	for _, m := range msgs {
		var content []types.ContentBlock
		for _, b := range m.Blocks {
			switch b.Type {
			case "text":
				if b.Text == "" {
					continue // Bedrock rejects empty text blocks
				}
				content = append(content, &types.ContentBlockMemberText{Value: b.Text})
			case "tool_use":
				content = append(content, &types.ContentBlockMemberToolUse{
					Value: types.ToolUseBlock{
						ToolUseId: aws.String(b.ToolUseID),
						Name:      aws.String(b.Name),
						Input:     document.NewLazyDocument(b.Input),
					},
				})
			case "image":
				content = append(content, &types.ContentBlockMemberImage{Value: imageBlock(b)})
			case "document":
				content = append(content, &types.ContentBlockMemberDocument{Value: documentBlock(b)})
			case "tool_result":
				status := types.ToolResultStatusSuccess
				if b.IsError {
					status = types.ToolResultStatusError
				}
				content = append(content, &types.ContentBlockMemberToolResult{
					Value: types.ToolResultBlock{
						ToolUseId: aws.String(b.ToolUseID),
						Status:    status,
						Content:   toolResultContent(b),
					},
				})
			default:
				// The proxy only maps the types above; anything else is a bug
				// there, so say so instead of dropping it silently.
				log.Warn().Str("type", b.Type).Msg("bedrock converse: unsupported Anthropic content block type dropped")
				continue
			}
			if b.CachePoint {
				content = append(content, &types.ContentBlockMemberCachePoint{
					Value: cachePointBlock(b.CacheTTL),
				})
			}
		}
		if len(content) == 0 {
			continue
		}
		converseMsgs = append(converseMsgs, types.Message{
			Role:    convertToConverseRole(m.Role),
			Content: content,
		})
	}

	var systemBlocks []types.SystemContentBlock
	for _, s := range system {
		if s.Text != "" {
			systemBlocks = append(systemBlocks, &types.SystemContentBlockMemberText{Value: s.Text})
		}
		if s.CachePoint {
			systemBlocks = append(systemBlocks, &types.SystemContentBlockMemberCachePoint{
				Value: cachePointBlock(s.CacheTTL),
			})
		}
	}

	return converseMsgs, systemBlocks
}

// imageBlock is an image content block with its bytes inline.
func imageBlock(b AnthropicBlock) types.ImageBlock {
	return types.ImageBlock{Format: b.ImageFormat, Source: &types.ImageSourceMemberBytes{Value: b.Bytes}}
}

// documentBlock is a document content block with its bytes inline.
func documentBlock(b AnthropicBlock) types.DocumentBlock {
	return types.DocumentBlock{
		Format: b.DocFormat,
		Name:   aws.String(b.DocName),
		Source: &types.DocumentSourceMemberBytes{Value: b.Bytes},
	}
}

// toolResultContent maps a tool_result's sub-blocks to Converse tool result
// content. With no sub-blocks it is the single text block of ResultText, as
// Bedrock requires content on every tool result.
func toolResultContent(b AnthropicBlock) []types.ToolResultContentBlock {
	var out []types.ToolResultContentBlock
	for _, sb := range b.ResultBlocks {
		switch sb.Type {
		case "text":
			if sb.Text != "" {
				out = append(out, &types.ToolResultContentBlockMemberText{Value: sb.Text})
			}
		case "image":
			out = append(out, &types.ToolResultContentBlockMemberImage{Value: imageBlock(sb)})
		case "document":
			out = append(out, &types.ToolResultContentBlockMemberDocument{Value: documentBlock(sb)})
		default:
			log.Warn().Str("type", sb.Type).Msg("bedrock converse: unsupported Anthropic tool_result content block type dropped")
		}
	}
	if len(out) == 0 {
		out = []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberText{Value: b.ResultText}}
	}
	return out
}

// cachePointBlock builds a cache point, with a one-hour TTL when ttl is "1h".
// Any other value leaves the TTL unset, which Bedrock reads as 5 minutes.
func cachePointBlock(ttl string) types.CachePointBlock {
	cp := types.CachePointBlock{Type: types.CachePointTypeDefault}
	if ttl == "1h" {
		cp.Ttl = types.CacheTTLOneHour
	}
	return cp
}

// SupportsOneHourCacheTTL reports whether a cache point for modelID may carry a
// one-hour TTL. Bedrock only accepts an extended TTL on Anthropic models (Nova
// rejects it with a ValidationException), and Claude 3 models (3.7 Sonnet,
// 3.5 Sonnet v2) only have 5-minute caching and can reject any ttl; see the
// model table in the AWS Bedrock prompt-caching guide. Model IDs, system
// inference profiles and foundation-model ARNs name the model, so the check is
// textual. An application-inference-profile ARN names no model and is assumed
// to support it.
func SupportsOneHourCacheTTL(modelID string) bool {
	if strings.Contains(modelID, ":application-inference-profile/") {
		return true
	}
	if !strings.Contains(modelID, "anthropic.") {
		return false
	}
	id := modelID
	for {
		i := strings.Index(id, "claude-3")
		if i < 0 {
			return true
		}
		rest := id[i+len("claude-3"):]
		if rest == "" || rest[0] == '-' || rest[0] == '.' {
			return false
		}
		id = rest
	}
}

// AnthropicToolsToToolConfig converts Anthropic tool definitions and tool_choice
// to a Bedrock ToolConfiguration. Returns nil when there are no tools.
func AnthropicToolsToToolConfig(tools []AnthropicToolSpec, choice *AnthropicToolChoiceSpec) *types.ToolConfiguration {
	if len(tools) == 0 {
		return nil
	}

	bedrockTools := make([]types.Tool, 0, len(tools))
	for _, t := range tools {
		bedrockTools = append(bedrockTools, &types.ToolMemberToolSpec{
			Value: types.ToolSpecification{
				Name:        aws.String(t.Name),
				Description: aws.String(t.Description),
				InputSchema: &types.ToolInputSchemaMemberJson{
					Value: document.NewLazyDocument(t.InputSchema),
				},
			},
		})
		if t.CachePoint {
			bedrockTools = append(bedrockTools, &types.ToolMemberCachePoint{
				Value: cachePointBlock(t.CacheTTL),
			})
		}
	}

	cfg := &types.ToolConfiguration{Tools: bedrockTools}

	if choice != nil {
		switch choice.Type {
		case "any":
			cfg.ToolChoice = &types.ToolChoiceMemberAny{Value: types.AnyToolChoice{}}
		case "tool":
			if choice.Name != "" {
				cfg.ToolChoice = &types.ToolChoiceMemberTool{
					Value: types.SpecificToolChoice{Name: aws.String(choice.Name)},
				}
			}
		case "auto":
			cfg.ToolChoice = &types.ToolChoiceMemberAuto{Value: types.AutoToolChoice{}}
		}
	}

	return cfg
}

// ConverseOutputToAnthropicBlocks converts a Converse response message into
// Anthropic output blocks (text and tool_use).
func ConverseOutputToAnthropicBlocks(output *bedrockruntime.ConverseOutput) []AnthropicOutBlock {
	var blocks []AnthropicOutBlock
	if output == nil {
		return blocks
	}
	msgOutput, ok := output.Output.(*types.ConverseOutputMemberMessage)
	if !ok {
		return blocks
	}
	for _, block := range msgOutput.Value.Content {
		switch b := block.(type) {
		case *types.ContentBlockMemberText:
			blocks = append(blocks, AnthropicOutBlock{Type: "text", Text: b.Value})
		case *types.ContentBlockMemberToolUse:
			var input map[string]any
			if b.Value.Input != nil {
				_ = b.Value.Input.UnmarshalSmithyDocument(&input)
			}
			blocks = append(blocks, AnthropicOutBlock{
				Type:  "tool_use",
				ID:    aws.ToString(b.Value.ToolUseId),
				Name:  aws.ToString(b.Value.Name),
				Input: input,
			})
		}
	}
	return blocks
}

// ConvertConverseStopReasonAnthropic maps Bedrock stop reasons to Anthropic
// stop_reason values.
func ConvertConverseStopReasonAnthropic(reason types.StopReason) string {
	switch reason {
	case types.StopReasonEndTurn:
		return "end_turn"
	case types.StopReasonToolUse:
		return "tool_use"
	case types.StopReasonMaxTokens:
		return "max_tokens"
	case types.StopReasonStopSequence:
		return "stop_sequence"
	case types.StopReasonModelContextWindowExceeded:
		return "model_context_window_exceeded"
	case types.StopReasonContentFiltered, types.StopReasonGuardrailIntervened:
		return "refusal"
	default:
		return "end_turn"
	}
}
