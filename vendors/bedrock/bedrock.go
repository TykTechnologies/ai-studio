package bedrockVendor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
	"github.com/TykTechnologies/midsommar/v2/responses"
	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	v4signer "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/sirupsen/logrus"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/embeddings"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/schema"
)

type Bedrock struct{}

func New() models.LLMVendorProvider {
	return &Bedrock{}
}

// --- Client Cache ---
// AWS SDK clients are safe for concurrent use and expensive to create (LoadDefaultConfig
// performs filesystem I/O). Cache them keyed by LLM ID + credential fingerprint.

type clientCacheEntry struct {
	client      *bedrockruntime.Client
	fingerprint string // hash of credentials + region to detect config changes
}

var (
	clientCache sync.Map // map[uint]*clientCacheEntry keyed by LLM ID
)

// credentialFingerprint produces a short hash of the credential fields to detect changes.
func credentialFingerprint(accessKeyID, secretAccessKey, sessionToken, region string) string {
	h := sha256.Sum256([]byte(accessKeyID + "|" + secretAccessKey + "|" + sessionToken + "|" + region))
	return hex.EncodeToString(h[:8])
}

// --- Exported Helpers (used by proxy handlers) ---

// NewBedrockClient returns a cached bedrockruntime.Client for the given LLM config,
// creating a new one only if the LLM ID is unseen or credentials have changed.
func NewBedrockClient(llm *models.LLM) (*bedrockruntime.Client, error) {
	region, err := ParseRegionFromEndpoint(llm.APIEndpoint)
	if err != nil {
		// An endpoint that names no region takes it from metadata.aws_region,
		// as signed native requests do.
		if region = metadataString(llm.Metadata, "aws_region"); region == "" {
			return nil, fmt.Errorf("failed to parse region from endpoint: %w", err)
		}
	}

	accessKeyID, secretAccessKey, sessionToken, err := extractAWSCredentials(llm)
	if err != nil {
		return nil, err
	}

	// The endpoint is part of the key: the client has it baked in, so an LLM
	// moved to another endpoint must get a new one.
	fp := credentialFingerprint(accessKeyID, secretAccessKey, sessionToken, region+"|"+llm.APIEndpoint)

	// Check cache
	if cached, ok := clientCache.Load(llm.ID); ok {
		entry := cached.(*clientCacheEntry)
		if entry.fingerprint == fp {
			return entry.client, nil
		}
		// Credentials changed — fall through to create new client
	}

	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(
			accessKeyID, secretAccessKey, sessionToken,
		)),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load AWS config: %w", err)
	}

	// Use the configured endpoint if provided (e.g. cross-region bedrock-mantle endpoints),
	// otherwise let the SDK use the default bedrock-runtime endpoint for the region.
	var opts []func(*bedrockruntime.Options)
	endpoint := strings.TrimSuffix(llm.APIEndpoint, "/v1")
	endpoint = strings.TrimSuffix(endpoint, "/")
	// A plain region (ap-southeast-2) is not a URL: the SDK resolves its
	// default endpoint from the region set above.
	if endpoint != "" && !isPlainRegion(endpoint) && !strings.Contains(endpoint, "bedrock-runtime") {
		opts = append(opts, func(o *bedrockruntime.Options) {
			o.BaseEndpoint = &endpoint
		})
	}

	// Wrapped last, after the config (CA bundle, proxy) and the client's
	// defaults mode have built the SDK's own HTTP client (sdkHTTPClient).
	opts = append(opts, func(o *bedrockruntime.Options) {
		o.HTTPClient = newSDKHTTPClient(o.HTTPClient)
	})

	client := bedrockruntime.NewFromConfig(cfg, opts...)
	clientCache.Store(llm.ID, &clientCacheEntry{client: client, fingerprint: fp})
	return client, nil
}

// RuntimeBaseURL is the Bedrock runtime base URL requests to llm go to: the
// configured endpoint (without a trailing /v1), or for a plain region
// https://bedrock-runtime.{region}.amazonaws.com. An LLM with no endpoint
// takes the region from metadata.aws_region, as its SDK client does.
func RuntimeBaseURL(llm *models.LLM) (string, error) {
	if strings.TrimSpace(llm.APIEndpoint) == "" {
		return RuntimeBaseURLFor(metadataString(llm.Metadata, "aws_region"))
	}
	return RuntimeBaseURLFor(llm.APIEndpoint)
}

// Region is the region llm's requests are signed for when the host they go
// to names none: its endpoint's, else metadata.aws_region.
func Region(llm *models.LLM) (string, error) {
	region, err := ParseRegionFromEndpoint(llm.APIEndpoint)
	if err != nil {
		// An endpoint that names no region (a VPC endpoint, a proxy)
		// takes it from metadata.aws_region.
		if region = metadataString(llm.Metadata, "aws_region"); region == "" {
			return "", fmt.Errorf("failed to parse region: %w", err)
		}
	}
	return region, nil
}

// RuntimeBaseURLFor is RuntimeBaseURL for an endpoint other than the LLM's
// own, such as a plugin's upstream_override.
func RuntimeBaseURLFor(endpoint string) (string, error) {
	endpoint = strings.TrimSuffix(strings.TrimSuffix(endpoint, "/"), "/v1")
	switch {
	case endpoint == "":
		return "", fmt.Errorf("bedrock endpoint is empty")
	case isPlainRegion(endpoint):
		return "https://bedrock-runtime." + endpoint + ".amazonaws.com", nil
	}
	return strings.TrimSuffix(endpoint, "/"), nil
}

// isPlainRegion reports whether endpoint is a bare region such as
// us-east-1 rather than a URL or host.
func isPlainRegion(endpoint string) bool {
	return !strings.Contains(endpoint, ".") && !strings.Contains(endpoint, "/") && !strings.Contains(endpoint, ":")
}

// InvalidateClientCache removes a cached client for the given LLM ID.
// Useful when credentials are updated.
func InvalidateClientCache(llmID uint) {
	clientCache.Delete(llmID)
}

// ParseRegionFromEndpoint extracts the AWS region from a Bedrock endpoint URL.
// Expected format: https://bedrock-runtime.{region}.amazonaws.com
// Also accepts a plain region string like "us-east-1".
func ParseRegionFromEndpoint(endpoint string) (string, error) {
	if endpoint == "" {
		return "", fmt.Errorf("bedrock endpoint is empty")
	}

	// Plain region string (no dots, no slashes)
	if !strings.Contains(endpoint, ".") && !strings.Contains(endpoint, "/") {
		return endpoint, nil
	}

	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" {
		return "", fmt.Errorf("invalid bedrock endpoint URL: %s", endpoint)
	}

	// Parse region from hostname
	hostname := parsed.Hostname()
	parts := strings.Split(hostname, ".")

	// Standard format: bedrock-runtime.{region}.amazonaws.com
	if len(parts) >= 3 && parts[0] == "bedrock-runtime" {
		return parts[1], nil
	}

	// Cross-region/mantle format: bedrock-mantle.{region}.api.aws
	if len(parts) >= 3 && parts[0] == "bedrock-mantle" {
		return parts[1], nil
	}

	return "", fmt.Errorf("cannot extract region from endpoint: %s (expected bedrock-runtime.{region}.amazonaws.com or bedrock-mantle.{region}.api.aws)", endpoint)
}

// GetModelID returns the model ID to use, preferring the override if non-empty.
func GetModelID(llm *models.LLM, override string) string {
	if override != "" {
		return override
	}
	return llm.DefaultModel
}

// --- Format Conversion Helpers ---

// ChatMessage is a simplified message struct for format conversion.
type ChatMessage struct {
	Role    string
	Content string
	// ToolCalls are an assistant message's tool calls.
	ToolCalls []ChatToolCall
	// ToolCallID is the call a "tool" message answers.
	ToolCallID string
}

// ChatToolCall is a tool call in the history; Arguments is its JSON.
type ChatToolCall struct {
	ID, Name, Arguments string
}

// ConvertChatMessagesToConverse converts ChatMessage slices to Converse types.
// System messages are extracted into a separate slice as required by the Converse API.
// An assistant's tool calls become toolUse blocks (after its text, if any:
// Converse refuses an empty text block), and "tool" messages toolResult
// blocks, consecutive ones in one user turn, as Converse wants the results
// of parallel calls together.
func ConvertChatMessagesToConverse(messages []ChatMessage) ([]types.Message, []types.SystemContentBlock) {
	var converseMsgs []types.Message
	var systemBlocks []types.SystemContentBlock

	for _, msg := range messages {
		if msg.Role == "system" {
			systemBlocks = append(systemBlocks, &types.SystemContentBlockMemberText{
				Value: msg.Content,
			})
			continue
		}

		if msg.Role == "tool" {
			result := &types.ContentBlockMemberToolResult{Value: types.ToolResultBlock{
				ToolUseId: aws.String(msg.ToolCallID),
				Content:   []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberText{Value: msg.Content}},
			}}
			if n := len(converseMsgs); n > 0 && converseMsgs[n-1].Role == types.ConversationRoleUser && isToolResultTurn(converseMsgs[n-1]) {
				converseMsgs[n-1].Content = append(converseMsgs[n-1].Content, result)
				continue
			}
			converseMsgs = append(converseMsgs, types.Message{Role: types.ConversationRoleUser, Content: []types.ContentBlock{result}})
			continue
		}

		role := convertToConverseRole(msg.Role)
		var content []types.ContentBlock
		if msg.Content != "" || len(msg.ToolCalls) == 0 {
			content = append(content, &types.ContentBlockMemberText{Value: msg.Content})
		}
		for _, c := range msg.ToolCalls {
			var input map[string]any
			if err := json.Unmarshal([]byte(c.Arguments), &input); err != nil || input == nil {
				input = map[string]any{}
			}
			content = append(content, &types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{
				ToolUseId: aws.String(c.ID),
				Name:      aws.String(c.Name),
				Input:     document.NewLazyDocument(input),
			}})
		}
		converseMsgs = append(converseMsgs, types.Message{
			Role:    role,
			Content: content,
		})
	}

	return converseMsgs, systemBlocks
}

// isToolResultTurn reports whether every block of m is a toolResult.
func isToolResultTurn(m types.Message) bool {
	for _, b := range m.Content {
		if _, ok := b.(*types.ContentBlockMemberToolResult); !ok {
			return false
		}
	}
	return len(m.Content) > 0
}

// BuildInferenceConfig builds a Converse InferenceConfiguration from OpenAI parameters.
func BuildInferenceConfig(maxTokens *int, temperature *float64, topP *float64, stop any) *types.InferenceConfiguration {
	config := &types.InferenceConfiguration{}
	hasValues := false

	if maxTokens != nil {
		v := int32(*maxTokens)
		config.MaxTokens = &v
		hasValues = true
	}

	if temperature != nil {
		v := float32(*temperature)
		config.Temperature = &v
		hasValues = true
	}

	if topP != nil {
		v := float32(*topP)
		config.TopP = &v
		hasValues = true
	}

	if stop != nil {
		switch v := stop.(type) {
		case string:
			config.StopSequences = []string{v}
			hasValues = true
		case []string:
			config.StopSequences = v
			hasValues = true
		case []interface{}:
			seqs := make([]string, 0, len(v))
			for _, s := range v {
				if str, ok := s.(string); ok {
					seqs = append(seqs, str)
				}
			}
			if len(seqs) > 0 {
				config.StopSequences = seqs
				hasValues = true
			}
		}
	}

	if !hasValues {
		return nil
	}
	return config
}

// ToolChoiceAny, ToolChoiceAuto and ToolChoiceTool build Converse's
// toolChoice: some tool must be called, the model decides, or the named tool
// must be called. Converse has no "call no tool": a caller that wants none
// sends no tool configuration.
func ToolChoiceAny() types.ToolChoice {
	return &types.ToolChoiceMemberAny{Value: types.AnyToolChoice{}}
}

func ToolChoiceAuto() types.ToolChoice {
	return &types.ToolChoiceMemberAuto{Value: types.AutoToolChoice{}}
}

func ToolChoiceTool(name string) types.ToolChoice {
	return &types.ToolChoiceMemberTool{Value: types.SpecificToolChoice{Name: aws.String(name)}}
}

// BuildToolConfig converts tool definitions to Bedrock ToolConfiguration.
func BuildToolConfig(tools []ToolDef) *types.ToolConfiguration {
	if len(tools) == 0 {
		return nil
	}

	bedrockTools := make([]types.Tool, 0, len(tools))
	for _, tool := range tools {
		if tool.Type != "function" {
			continue
		}

		bedrockTools = append(bedrockTools, &types.ToolMemberToolSpec{
			Value: types.ToolSpecification{
				Name:        aws.String(tool.Function.Name),
				Description: aws.String(tool.Function.Description),
				InputSchema: &types.ToolInputSchemaMemberJson{
					Value: document.NewLazyDocument(tool.Function.Parameters),
				},
			},
		})
	}

	if len(bedrockTools) == 0 {
		return nil
	}

	return &types.ToolConfiguration{
		Tools: bedrockTools,
	}
}

// ToolDef is a simplified tool definition for format conversion.
type ToolDef struct {
	Type     string
	Function ToolFuncDef
}

// ToolFuncDef is a simplified function definition.
type ToolFuncDef struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// ConvertConverseStopReason maps Bedrock stop reasons to OpenAI finish_reason values.
func ConvertConverseStopReason(reason types.StopReason) string {
	switch reason {
	case types.StopReasonEndTurn:
		return "stop"
	case types.StopReasonToolUse:
		return "tool_calls"
	case types.StopReasonMaxTokens, types.StopReasonModelContextWindowExceeded:
		return "length"
	case types.StopReasonStopSequence:
		return "stop"
	case types.StopReasonContentFiltered:
		return "content_filter"
	case types.StopReasonGuardrailIntervened:
		return "content_filter"
	default:
		return "stop"
	}
}

// ExtractTextFromContentBlocks extracts concatenated text from Converse ContentBlocks.
func ExtractTextFromContentBlocks(blocks []types.ContentBlock) string {
	var sb strings.Builder
	for _, block := range blocks {
		if textBlock, ok := block.(*types.ContentBlockMemberText); ok {
			sb.WriteString(textBlock.Value)
		}
	}
	return sb.String()
}

// MarshalToolInput renders a Converse tool-use Input as the JSON string OpenAI
// clients expect in tool_calls[].function.arguments.
//
// json.Marshal cannot be used here. Input is a document.Interface - a smithy
// document wrapper whose payload lives in an unexported field - so the standard
// marshaller sees a struct with nothing exported and produces "{}". Every
// Bedrock tool call then reaches the client with empty arguments: schema-valid,
// and silently useless to the caller. MarshalSmithyDocument is the accessor that
// returns the real payload.
func MarshalToolInput(input document.Interface) string {
	if input == nil {
		return "{}"
	}
	raw, err := input.MarshalSmithyDocument()
	if err != nil {
		logrus.WithError(err).Warn("Failed to marshal Bedrock tool use input; sending empty arguments")
		return "{}"
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return "{}"
	}
	return string(raw)
}

// ExtractToolCallsFromContentBlocks extracts tool calls from Converse ContentBlocks as OpenAI format.
func ExtractToolCallsFromContentBlocks(blocks []types.ContentBlock) []map[string]interface{} {
	var toolCalls []map[string]interface{}
	for _, block := range blocks {
		if toolBlock, ok := block.(*types.ContentBlockMemberToolUse); ok {
			toolCalls = append(toolCalls, map[string]interface{}{
				"id":   aws.ToString(toolBlock.Value.ToolUseId),
				"type": "function",
				"function": map[string]interface{}{
					"name":      aws.ToString(toolBlock.Value.Name),
					"arguments": MarshalToolInput(toolBlock.Value.Input),
				},
			})
		}
	}
	return toolCalls
}

// --- LLMVendorProvider Interface Implementation ---

func (v *Bedrock) GetTokenCounts(choice *llms.ContentChoice) (int, int, int) {
	// Token counts for Bedrock come from ConverseOutput.Usage directly,
	// not from langchaingo GenerationInfo.
	return 0, 0, 0
}

func (v *Bedrock) GetDriver(_ *models.LLM, _ *models.LLMSettings, _ schema.Memory, _ func(ctx context.Context, chunk []byte) error) (llms.Model, error) {
	return nil, fmt.Errorf("bedrock uses direct AWS SDK calls via Converse API; use the Bedrock-specific proxy handlers instead")
}

func (v *Bedrock) GetEmbedder(_ *models.EmbedderSpec) (*embeddings.EmbedderImpl, error) {
	return nil, nil
}

// AnalyzeResponse reads the usage of a buffered answer: Converse's, or that of
// InvokeModel or Bedrock's OpenAI-compatible API, whose answer is in the
// model's own format.
func (v *Bedrock) AnalyzeResponse(llm *models.LLM, app *models.App, _ int, body []byte, _ *http.Request) (*models.LLM, *models.App, models.ITokenResponse, error) {
	if !json.Valid(body) {
		logrus.Warn("Failed to parse Bedrock response for analytics: not valid JSON")
		return llm, app, &responses.GenericResponse{}, nil
	}
	var converse responses.BedrockConverseResponse
	err := json.Unmarshal(body, &converse)
	var own struct {
		Content []json.RawMessage `json:"content"`
		Choices []json.RawMessage `json:"choices"`
		Usage   json.RawMessage   `json:"usage"`
	}
	_ = json.Unmarshal(body, &own) // a member of another type is left out
	usage := OwnUsage(own.Usage)
	if err == nil && converse.Usage.InputTokens == usage.PromptTokens && converse.Usage.OutputTokens == usage.CompletionTokens &&
		converse.Usage.CacheReadInputTokens == usage.CacheReadPromptTokens && converse.Usage.CacheWriteInputTokens == usage.CacheWritePromptTokens {
		return llm, app, &converse, nil
	}
	usage.Choices = max(len(own.Choices), min(len(own.Content), 1), converse.GetChoiceCount()) // Nova's content is where Converse's is
	return llm, app, &usage, nil
}

// OwnUsage reads a usage object in a model's own format. Claude's and Nova's
// count cached tokens apart from the input, as Converse does. OpenAI's (chat
// completions, which Mistral has too, and Responses) count them in it; they are
// taken out, as each has its own price.
func OwnUsage(raw json.RawMessage) responses.GenericResponse {
	body, err := json.Marshal(map[string]json.RawMessage{"usage": raw})
	if err != nil {
		return responses.GenericResponse{}
	}
	usage := requestformat.ParseUsage(string(models.BEDROCK), body)
	var own struct {
		PromptTokens       int                              `json:"prompt_tokens"`
		InputTokensDetails json.RawMessage                  `json:"input_tokens_details"`
		CacheCreation      responses.AnthropicCacheCreation `json:"cache_creation"`
	}
	_ = json.Unmarshal(raw, &own)
	if own.PromptTokens > 0 || own.InputTokensDetails != nil {
		usage.InputTokens = max(0, usage.InputTokens-usage.CacheReadTokens-usage.CacheWriteTokens)
	}
	return responses.GenericResponse{
		PromptTokens:             usage.InputTokens,
		CompletionTokens:         usage.OutputTokens,
		CacheWritePromptTokens:   usage.CacheWriteTokens,
		CacheWrite1hPromptTokens: own.CacheCreation.Ephemeral1hInputTokens,
		CacheReadPromptTokens:    usage.CacheReadTokens,
	}
}

func (v *Bedrock) AnalyzeStreamingResponse(llm *models.LLM, app *models.App, _ int, resps []byte, _ *http.Request, _ [][]byte) (*models.LLM, *models.App, models.ITokenResponse, error) {
	aggregate := &responses.GenericResponse{
		Choices: 1,
	}

	// Parse SSE-formatted events from the SDK-mediated streaming proxy
	lines := strings.Split(string(resps), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" || data == "" {
			continue
		}

		// Try to parse as metadata event (contains usage)
		var metadata responses.BedrockConverseStreamMetadataEvent
		if err := json.Unmarshal([]byte(data), &metadata); err == nil && metadata.Usage.TotalTokens > 0 {
			aggregate.PromptTokens = metadata.Usage.InputTokens
			aggregate.CompletionTokens = metadata.Usage.OutputTokens
		}
	}

	return llm, app, aggregate, nil
}

func (v *Bedrock) ProxySetAuthHeader(r *http.Request, llm *models.LLM) error {
	region, err := SigningRegion(r, llm)
	if err != nil {
		return err
	}

	accessKeyID, secretAccessKey, sessionToken, err := extractAWSCredentials(llm)
	if err != nil {
		return err
	}

	// Read and hash the request body for SigV4 signing
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return fmt.Errorf("failed to read request body for signing: %w", err)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))

	payloadHash := sha256Hex(body)

	creds := aws.Credentials{
		AccessKeyID:     accessKeyID,
		SecretAccessKey: secretAccessKey,
		SessionToken:    sessionToken,
	}

	// The signer sees a copy without the headers a proxy on the way may
	// change, so they go out unsigned: AWS's own front end appends the
	// caller's address to X-Forwarded-For, and a signature covering it never
	// matches (403 SignatureDoesNotMatch on every request that carried one).
	toSign := r.Clone(r.Context())
	for _, h := range unsignedHeaders {
		toSign.Header.Del(h)
	}
	signer := v4signer.NewSigner()
	err = signer.SignHTTP(r.Context(), creds, toSign, payloadHash, "bedrock", region, time.Now())
	if err != nil {
		return fmt.Errorf("failed to sign request with SigV4: %w", err)
	}
	for _, h := range signatureHeaders {
		if v := toSign.Header.Values(h); len(v) > 0 {
			r.Header[h] = v
		}
	}

	return nil
}

// unsignedHeaders are left out of a request's SigV4 signature: proxies,
// AWS's front end included, append to or rewrite them in transit.
var unsignedHeaders = []string{"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "X-Forwarded-Port", "Forwarded", "X-Real-Ip", "Via"}

// signatureHeaders are what SignHTTP adds to the request it signs.
var signatureHeaders = []string{"Authorization", "X-Amz-Date", "X-Amz-Security-Token"}

func (v *Bedrock) ProxyScreenRequest(_ *models.LLM, _ *http.Request, _ bool) error {
	return nil
}

func (v *Bedrock) ProvidesEmbedder() bool {
	return false
}

func (v *Bedrock) ProvidesChat() bool {
	return true
}

func (v *Bedrock) DecisionEndpoint() string {
	return ""
}

// SigningRegion is the region a request to Bedrock is signed for. AWS accepts
// only a signature for the region of the endpoint it reached, so a request
// sent to an endpoint that names its region (bedrock-runtime.{region}.…,
// say a plugin's upstream_override into another region) is signed for that
// region. Any other host (a VPC endpoint, a proxy) takes the LLM's region:
// its endpoint's, else metadata.aws_region.
func SigningRegion(r *http.Request, llm *models.LLM) (string, error) {
	host := r.Host
	if host == "" && r.URL != nil {
		host = r.URL.Host
	}
	if host != "" {
		if region, err := ParseRegionFromEndpoint("https://" + host); err == nil {
			return region, nil
		}
	}
	return Region(llm)
}

// --- Internal helpers ---

func extractAWSCredentials(llm *models.LLM) (accessKeyID, secretAccessKey, sessionToken string, err error) {
	if llm.Metadata == nil {
		return "", "", "", fmt.Errorf("bedrock: metadata is required with aws_access_key_id and aws_secret_access_key")
	}

	accessKeyID = metadataString(llm.Metadata, "aws_access_key_id")
	secretAccessKey = metadataString(llm.Metadata, "aws_secret_access_key")
	sessionToken = metadataString(llm.Metadata, "aws_session_token") // optional


	if accessKeyID == "" {
		return "", "", "", fmt.Errorf("bedrock: AWS Access Key ID is required (set metadata.aws_access_key_id)")
	}
	if secretAccessKey == "" {
		return "", "", "", fmt.Errorf("bedrock: AWS Secret Access Key is required (set metadata.aws_secret_access_key)")
	}

	return accessKeyID, secretAccessKey, sessionToken, nil
}

func metadataString(m models.JSONMap, key string) string {
	if v, ok := m[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

func sha256Hex(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func convertToConverseRole(role string) types.ConversationRole {
	switch role {
	case "user", "human":
		return types.ConversationRoleUser
	case "assistant", "ai":
		return types.ConversationRoleAssistant
	default:
		return types.ConversationRoleUser
	}
}
