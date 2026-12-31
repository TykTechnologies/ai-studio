// plugins/interfaces/data_collection.go
package interfaces

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// Data collection plugins use HookTypeDataCollection from base.go

// DataCollectionPlugin handles storage/processing of collected data
// This plugin type allows users to intercept and redirect data that would
// normally be stored in the database to external systems like Elasticsearch,
// ClickHouse, data lakes, or custom analytics platforms.
type DataCollectionPlugin interface {
	BasePlugin
	
	// HandleProxyLog processes proxy request/response logs
	// This is called for every LLM request/response that goes through the gateway
	HandleProxyLog(ctx context.Context, req *ProxyLogData, pluginCtx *PluginContext) (*DataCollectionResponse, error)
	
	// HandleAnalytics processes token usage and cost data
	// This is called when recording LLM usage for billing and analytics
	HandleAnalytics(ctx context.Context, req *AnalyticsData, pluginCtx *PluginContext) (*DataCollectionResponse, error)
	
	// HandleBudgetUsage processes budget usage tracking data
	// This is called when updating budget usage for apps and LLMs
	HandleBudgetUsage(ctx context.Context, req *BudgetUsageData, pluginCtx *PluginContext) (*DataCollectionResponse, error)
}

// ProxyLogData contains the request/response data for LLM proxy calls
type ProxyLogData struct {
	AppID        uint      `json:"app_id"`
	UserID       uint      `json:"user_id"`
	Vendor       string    `json:"vendor"`        // e.g., "openai", "anthropic"
	RequestBody  []byte    `json:"request_body"`  // Full request JSON
	ResponseBody []byte    `json:"response_body"` // Full response JSON
	ResponseCode int       `json:"response_code"` // HTTP status code
	Timestamp    time.Time `json:"timestamp"`
	RequestID    string    `json:"request_id"`    // Unique request identifier
}

// AnalyticsData contains token usage and cost information
type AnalyticsData struct {
	LLMID                   uint      `json:"llm_id"`
	ModelName              string    `json:"model_name"`              // e.g., "gpt-4", "claude-3-sonnet"
	Vendor                 string    `json:"vendor"`                 // e.g., "openai", "anthropic"
	PromptTokens           int       `json:"prompt_tokens"`
	ResponseTokens         int       `json:"response_tokens"`
	CacheWritePromptTokens int       `json:"cache_write_prompt_tokens"` // Anthropic cache writes
	CacheReadPromptTokens  int       `json:"cache_read_prompt_tokens"`  // Anthropic cache reads
	TotalTokens            int       `json:"total_tokens"`
	Cost                   float64   `json:"cost"`                   // Cost in USD
	Currency               string    `json:"currency"`               // Usually "USD"
	AppID                  uint      `json:"app_id"`
	UserID                 uint      `json:"user_id"`
	Timestamp              time.Time `json:"timestamp"`
	ToolCalls              int       `json:"tool_calls"`             // Number of tool calls in request
	Choices                int       `json:"choices"`                // Number of response choices
	TotalTimeMS            int       `json:"total_time_ms"`          // Request latency in milliseconds
	RequestID              string    `json:"request_id"`             // Unique request identifier
	StatusCode             int       `json:"status_code"`            // HTTP status code (e.g., 200, 403 for budget exceeded)

	// Request/response data (optional - for pulse transmission)
	RequestBody            string    `json:"request_body,omitempty"`  // Request body (optional)
	ResponseBody           string    `json:"response_body,omitempty"` // Response body (optional)

	// Failover marker: the primary LLM this attempt was failing over from and
	// the 1-based rung index. nil / 0 for a primary attempt. Carried so the
	// pulse can report the marker to the hub's ProxyLog.
	FailoverFromLLMID      *uint     `json:"failover_from_llm_id,omitempty"`
	FailoverAttempt        int       `json:"failover_attempt,omitempty"`

	// Routing decision, when the request was addressed to a router: its kind
	// and slug, the pool or route chosen, and why.
	RouterKind             string    `json:"router_kind,omitempty"`
	RouterSlug             string    `json:"router_slug,omitempty"`
	RouterPool             string    `json:"router_pool,omitempty"`
	Route                  string    `json:"route,omitempty"`
	RouteReason            string    `json:"route_reason,omitempty"`
	RouterSourceModel      string    `json:"router_source_model,omitempty"`
	RouterTargetModel      string    `json:"router_target_model,omitempty"`
	RouterSelectionAlgo    string    `json:"router_selection_algo,omitempty"`
	RouteScore             float64   `json:"route_score,omitempty"`  // Semantic Router: similarity that decided an embedding match
	ShadowRoute            string    `json:"shadow_route,omitempty"` // Semantic Router shadow mode: the route the classifier picked
	OnBehalfOf             string    `json:"on_behalf_of,omitempty"` // who the call was for, when an auth plugin said (audit only)
	ActingAgent            string    `json:"acting_agent,omitempty"` // the agent that made it, when an auth plugin said (audit only)
	// Identity is the request's identity context (identity contract
	// section 3); nil when nothing authenticated the request.
	Identity *authidentity.IdentityContext `json:"identity,omitempty"`
	TraceSpanID            string    `json:"trace_span_id,omitempty"` // agent tracing gateway span id (16 hex); empty while tracing is off
	TraceID                string    `json:"trace_id,omitempty"`      // agent trace id (32 hex) the client declared; empty when it did not
	// InteractionType is where the usage came from: "" or "proxy" for App
	// traffic, "guardrail_judge" for a guardrail's call to its judge LLM
	// and "context_classifier" for the context ledger's to its classifier LLM
	// (both recorded with no App).
	InteractionType string `json:"interaction_type,omitempty"`

	// Model class ("" generative, "decision") and, for a decision call, the
	// questions asked and the ones the model declined (answered = Choices).
	RequestKind       string `json:"request_kind,omitempty"`
	DecisionQuestions int    `json:"decision_questions,omitempty"`
	DecisionRefusals  int    `json:"decision_refusals,omitempty"`

	// ServiceTier is the vendor service tier the usage was billed at
	// ("batch", "priority"...); empty for list-price traffic.
	ServiceTier string `json:"service_tier,omitempty"`

	// GatewayRequestID is the gateway's id for the request (the
	// X-Tyk-AI-Request-ID it answered with; RequestID is the analytics
	// row's key). ClientRequestID is the caller's own X-Request-ID.
	GatewayRequestID string `json:"gateway_request_id,omitempty"`
	ClientRequestID  string `json:"client_request_id,omitempty"`
	// NoUsage marks a request that produced no usage: a policy block, a
	// vendor or gateway error. Its token and cost fields are zero.
	NoUsage bool `json:"no_usage,omitempty"`
	// Blocked is whether the request was refused by policy, and BlockType
	// the kind of violation, as the gateway classified them from the body
	// the client was sent (models.ClassifyBlock); nil when unknown.
	Blocked   *bool  `json:"blocked,omitempty"`
	BlockType string `json:"block_type,omitempty"`

	// RequestedModel is the model the caller asked for (ModelName is the one
	// the vendor reported). PriceMultiplier is the multiple of the list
	// price Cost was billed at (1 at list price, 0.5 for batch); nil when
	// unknown. Both let a hub price recalculation reach and reprice the row.
	RequestedModel  string   `json:"requested_model,omitempty"`
	PriceMultiplier *float64 `json:"price_multiplier,omitempty"`

	// CacheWrite1hPromptTokens is how many of CacheWritePromptTokens were
	// written with the 1 hour cache TTL (Anthropic and Bedrock; 12 hours for OpenAI), billed at the
	// model's 1 hour cache write price.
	CacheWrite1hPromptTokens int `json:"cache_write_1h_prompt_tokens,omitempty"`

	// Performance is the request's performance analytics record (TAS-135);
	// nil when the gateway recorded none.
	Performance *RequestPerformance `json:"performance,omitempty"`

	// AgentCall is where the call sits in a coding agent's session, and
	// ReasoningTokens how many of ResponseTokens were spent on reasoning;
	// each is nil when unknown. Like Identity and Performance, only built-in
	// collectors get them, not plugins in a process of their own.
	AgentCall       *AgentCall `json:"agent_call,omitempty"`
	ReasoningTokens *int       `json:"reasoning_tokens,omitempty"`

	// VCS is the repository the client says it works on; nil when it did not
	// say. Only built-in collectors get it, as AgentCall.
	VCS *VCSReference `json:"vcs,omitempty"`
}

// VCSReference is a repository and a revision of it (pkg/vcsref).
type VCSReference struct {
	Type       string `json:"type"`       // git, jj, hg, svn or unknown
	Repository string `json:"repository"` // its address, without credentials, query or fragment
	Revision   string `json:"revision,omitempty"`
}

// AgentCall is the coding-agent part of a call, as in the llm_chat_records
// columns of the same names (models.AgentCall). The agent type and session id
// are in AnalyticsData.Identity; SessionBinding is where the session id came
// from ("inferred": the agent's own headers, "asserted": X-Tyk-Session-Id).
type AgentCall struct {
	TurnID            string `json:"turn_id,omitempty"`
	ParentSessionID   string `json:"parent_session_id,omitempty"`
	RequestClass      string `json:"request_class,omitempty"`
	Autonomy          string `json:"autonomy,omitempty"`
	AgentTypeMismatch string `json:"agent_type_mismatch,omitempty"`
	SessionBinding    string `json:"session_binding,omitempty"`
	// Client is the client that sent the call when no agent type is known:
	// the product name in its User-Agent, with its version ("product/1.2.3").
	Client string `json:"client,omitempty"`
}

// RequestPerformance is what a gateway recorded about a request for
// performance analytics (TAS-135), as in the llm_chat_records and proxy_logs
// columns of the same names. Each field is nil when it was not measured.
type RequestPerformance struct {
	// Streaming is whether the response was streamed to the caller; the
	// times are in ms (models.LLMChatRecord documents each).
	Streaming           *bool  `json:"streaming,omitempty"`
	TTFTMS              *int64 `json:"ttft_ms,omitempty"`
	FirstAnswerMS       *int64 `json:"first_answer_ms,omitempty"`
	ProviderTTFTMS      *int64 `json:"provider_ttft_ms,omitempty"`
	ProviderMS          *int64 `json:"provider_ms,omitempty"`
	GenerationMS        *int64 `json:"generation_ms,omitempty"`
	OverheadAuthMS      *int64 `json:"overhead_auth_ms,omitempty"`
	OverheadFiltersMS   *int64 `json:"overhead_filters_ms,omitempty"`
	OverheadTranslateMS *int64 `json:"overhead_translate_ms,omitempty"`
	OverheadResponseMS  *int64 `json:"overhead_response_ms,omitempty"`
	// AttemptRequestedModel is the model this attempt asked its LLM for,
	// after any router mapping (proxy_logs.requested_model; RequestedModel
	// above is the caller's). GatewayRefused is whether the gateway itself
	// refused the request. RouterID is the id of the router it was
	// addressed to.
	AttemptRequestedModel *string `json:"attempt_requested_model,omitempty"`
	GatewayRefused        *bool   `json:"gateway_refused,omitempty"`
	RouterID              *uint   `json:"router_id,omitempty"`
}

// BudgetUsageData contains budget tracking information
type BudgetUsageData struct {
	AppID            uint      `json:"app_id"`
	LLMID            uint      `json:"llm_id"`
	TokensUsed       int64     `json:"tokens_used"`        // Total tokens consumed
	Cost             float64   `json:"cost"`               // Cost in USD
	RequestsCount    int       `json:"requests_count"`     // Number of requests
	PromptTokens     int64     `json:"prompt_tokens"`      // Input tokens
	CompletionTokens int64     `json:"completion_tokens"`  // Output tokens  
	PeriodStart      time.Time `json:"period_start"`       // Budget period start
	PeriodEnd        time.Time `json:"period_end"`         // Budget period end
	Timestamp        time.Time `json:"timestamp"`          // When this usage occurred
	RequestID        string    `json:"request_id"`         // Unique request identifier
}

// DataCollectionResponse indicates how the plugin handled the data
type DataCollectionResponse struct {
	// Success indicates if the plugin processed the data successfully
	Success bool `json:"success"`
	
	// Handled indicates if the plugin processed the data
	// If true and ReplaceDatabase is configured, database storage may be skipped
	Handled bool `json:"handled"`
	
	// ErrorMessage provides details if Success is false
	ErrorMessage string `json:"error_message"`
	
	// Metadata can contain plugin-specific response data
	Metadata map[string]interface{} `json:"metadata,omitempty"`
}

// DataCollectionHookType represents the type of data collection hook
type DataCollectionHookType string

const (
	// ProxyLogHook for proxy request/response data
	ProxyLogHook DataCollectionHookType = "proxy_log"
	
	// AnalyticsHook for token usage and cost data
	AnalyticsHook DataCollectionHookType = "analytics"
	
	// BudgetHook for budget usage tracking data
	BudgetHook DataCollectionHookType = "budget"
)

// IsValidDataCollectionHookType checks if the hook type is valid
func IsValidDataCollectionHookType(hookType string) bool {
	switch DataCollectionHookType(hookType) {
	case ProxyLogHook, AnalyticsHook, BudgetHook:
		return true
	default:
		return false
	}
}