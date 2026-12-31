// internal/database/models.go
package database

import (
	"encoding/json"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// APIToken represents an API token for gateway access. The token itself is
// not stored (api_token_hash.go).
type APIToken struct {
	ID         uint           `gorm:"primaryKey"`
	// Token is a redacted reference to the token (RedactedAPIToken), not
	// the token: the column held the token before tokens were hashed and
	// keeps its name, NOT NULL and unique index.
	Token      string         `gorm:"uniqueIndex;not null"`
	// TokenHash is the token's credential hash, by which it is looked up.
	// NULL only in a row an older version wrote, until HashStoredAPITokens
	// converts it at the next start.
	TokenHash  string         `gorm:"size:67;uniqueIndex:idx_api_tokens_token_hash;default:null"`
	Name       string         `gorm:"not null"`
	AppID      uint           `gorm:"not null"`
	App        *App           `gorm:"foreignKey:AppID"`
	Scopes     JSON `gorm:"type:json"`
	IsActive   bool           `gorm:"default:true;index:idx_token_active"`
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
	CreatedAt  time.Time
	UpdatedAt  time.Time
	DeletedAt  gorm.DeletedAt `gorm:"index"`
	
	// Hub-and-Spoke Configuration
	Namespace  string         `gorm:"default:'';index:idx_token_namespace"` // Empty = global, specific = filtered to edge
}

// LLM represents an LLM configuration
type LLM struct {
	gorm.Model
	Name            string         `gorm:"not null" json:"name"`
	Slug            string         `gorm:"uniqueIndex;not null" json:"slug"`
	Vendor          string         `gorm:"not null" json:"vendor"`
	Endpoint        string         `json:"endpoint"`
	APIKeyEncrypted string         `json:"api_key_encrypted"`
	DefaultModel    string         `json:"default_model"`
	MaxTokens       int            `gorm:"default:4096" json:"max_tokens"`
	TimeoutSeconds  int            `gorm:"default:30" json:"timeout_seconds"`
	RetryCount      int            `gorm:"default:3" json:"retry_count"`
	IsActive        bool           `gorm:"default:true;index:idx_llm_active" json:"is_active"`
	MonthlyBudget   float64        `json:"monthly_budget"`
	// BudgetPeriod ("monthly", "weekly", "daily"; "" is monthly) and
	// BudgetStartDate, its anchor, give the LLM's budget period before the
	// first budget sync names it (TAS-46).
	BudgetPeriod    string         `gorm:"size:16;not null;default:''" json:"budget_period"`
	BudgetStartDate *time.Time     `json:"budget_start_date"`
	RateLimitRPM    int            `json:"rate_limit_rpm"`
	Metadata        JSON `gorm:"type:json" json:"metadata"`
	// MetadataSecretsEncrypted holds the values of Metadata's credential keys
	// (models.IsCredentialMetadataKey: Bedrock's AWS keys), encrypted like
	// APIKeyEncrypted, as a JSON object by key. Metadata holds the
	// refused-credential placeholder for those keys; the gateway lays these
	// values over it (overlayLLMMetadataSecrets). NULL when there are none.
	MetadataSecretsEncrypted JSON `gorm:"type:json" json:"-"`
	// GovernedMetadata holds gateway-visible governed metadata from the control plane (Enterprise).
	GovernedMetadata JSON `gorm:"type:json" json:"governed_metadata"`
	AllowedModels   JSON `gorm:"type:json" json:"allowed_models"` // JSON array of regex patterns for allowed models
	// Failover is the LLM's failover waterfall as synced from the hub
	// (models.LLMFailover JSON); NULL when the LLM has none.
	Failover        JSON `gorm:"type:json" json:"failover"`
	
	// Authentication configuration for pluggable auth mechanisms
	AuthMechanism   string         `gorm:"default:'token'" json:"auth_mechanism"` // "token", "oauth", "api-key", "custom"
	AuthConfig      JSON `gorm:"type:json" json:"auth_config"`          // Provider-specific configuration
	
	// Hub-and-Spoke Configuration
	Namespace       string         `gorm:"default:'';index:idx_llm_namespace" json:"namespace"` // Empty = global, specific = filtered to edge
	// Body logging control - when true, request/response bodies are NOT stored in proxy logs
	DontLogBodies   bool           `gorm:"default:false" json:"dont_log_bodies"`

	// Native API resource signing keys as synced from the hub, encrypted like
	// APIKeyEncrypted (see models.LLM). Empty when the hub sent none: the
	// edge then signs with the vendor-credential key.
	ResourceSigningSecretEncrypted     string     `json:"-"`
	ResourceSigningSecretPrevEncrypted string     `json:"-"`
	ResourceSigningPrevExpiresAt       *time.Time `json:"-"`
	// VendorWorkspaceID is the hub LLM's pinned vendor workspace.
	VendorWorkspaceID string `json:"vendor_workspace_id"`
	// PriceMultipliers is the hub LLM's per-tier price multiplier overrides
	// (models.LLMPriceMultipliers JSON); NULL when it has none.
	PriceMultipliers JSON `gorm:"type:json" json:"price_multipliers"`
	// SelectableModels is the hub LLM's selectable Bedrock model ids for the
	// Anthropic Messages bridge (JSON array); NULL when it has none.
	SelectableModels JSON `gorm:"type:json" json:"selectable_models"`
	// Agent tracing (Enterprise): the hub LLM's content mode cap ("" is no
	// cap) and whether traceparent propagation to its upstream is off.
	TracingContentModeMax    string `json:"tracing_content_mode_max"`
	TracingPropagationOptOut bool   `gorm:"not null;default:false" json:"tracing_propagation_opt_out"`
	// VendorEndUserID is the hub LLM's switch for the vendor end-user field
	// (models.LLM.VendorEndUserID).
	VendorEndUserID bool `gorm:"not null;default:false" json:"vendor_end_user_id"`
	// IdentityRequirements are the hub LLM's identity requirements
	// (TAS-123), enforced by the proxy.
	IdentityRequirements
	// RateLimitRules is the hub LLM's built-in rate-limit rules (TAS-50) as
	// a JSON array of pkg/ratelimit.Rule in evaluation order; NULL when it
	// has none. Read with RateLimitRuleSet.
	RateLimitRules JSON `gorm:"type:json" json:"-"`

	// Relationships
	Apps    []App           `gorm:"many2many:app_llms;"`
	// AllowInternalHost is the hub's "Allow internal host" switch for this
	// LLM: its own host(s) are exempt from internal-address blocking here
	// (netguard.ExemptionFor); this edge's own environment still applies.
	AllowInternalHost bool `gorm:"not null;default:false" json:"allow_internal_host"`

	Filters []Filter        `gorm:"many2many:llm_filters;"`
	Plugins []Plugin        `gorm:"many2many:llm_plugins;"`
	Usage   []BudgetUsage   `gorm:"foreignKey:LLMID"`
	Events  []AnalyticsEvent `gorm:"foreignKey:LLMID"`
}

// App represents an application
type App struct {
	gorm.Model
	Name            string         `gorm:"not null" json:"name"`
	Description     string         `json:"description"`
	OwnerEmail      string         `gorm:"index" json:"owner_email"`
	UserID          uint           `json:"user_id"` // Owner user ID (synced from control plane for analytics)
	IsActive        bool           `gorm:"default:true;index" json:"is_active"`
	MonthlyBudget   float64        `json:"monthly_budget"`
	BudgetStartDate *time.Time     `json:"budget_start_date"`
	// BudgetPeriod is how often the budget renews: "monthly", "weekly" or
	// "daily"; "" (or an unknown value) is monthly (TAS-46).
	BudgetPeriod    string         `gorm:"size:16;not null;default:''" json:"budget_period"`
	BudgetResetDay  int            `gorm:"default:1" json:"budget_reset_day"`
	RateLimitRPM    int            `json:"rate_limit_rpm"`
	AllowedIPs           JSON `gorm:"type:json" json:"allowed_ips"`
	Metadata             JSON `gorm:"type:json" json:"metadata"`
	PluginResourcesJSON  JSON `gorm:"type:json" json:"plugin_resources_json"` // Synced from config snapshot PluginResources
	// Tracing is the hub App's agent tracing overrides (Enterprise;
	// models.AppTracingSettings JSON without owner_may_view_content); NULL
	// when the App inherits every global setting.
	Tracing JSON `gorm:"type:json" json:"tracing"`

	// Hub-and-Spoke Configuration
	Namespace       string         `gorm:"default:'';index:idx_app_namespace" json:"namespace"` // Empty = global, specific = filtered to edge

	// ProjectID and ProjectCode are the project the App is charged to and
	// its budget code (TAS-78/79); 0 and "" when none. A personal key
	// resolves X-Tyk-Project to its user's App with that code.
	ProjectID   uint   `gorm:"not null;default:0;index" json:"project_id"`
	ProjectCode string `gorm:"size:64;not null;default:''" json:"project_code"`
	// ProjectArchived: the project is archived; a personal key naming it
	// is refused (project_archived).
	ProjectArchived bool `gorm:"not null;default:false" json:"project_archived"`

	// ManagedByProject: a project's member App, refused while its project
	// is archived (project_archived); other pinned Apps are not.
	ManagedByProject bool `gorm:"not null;default:false" json:"managed_by_project"`

	// ExpectedAgentTypes (a JSON list of ids; NULL: none) and
	// AgentTypeMismatchAction are the project's rule for the agent types of
	// its requests (projects.AgentTypeRule).
	ExpectedAgentTypes      JSON   `gorm:"type:json" json:"expected_agent_types"`
	AgentTypeMismatchAction string `gorm:"size:16;not null;default:''" json:"agent_type_mismatch_action"`

	// Agent: the App is an agent (an App of kind agent on the control
	// plane). Only the fact is stored, so that an edge restarted without its
	// control plane refuses an agent whose registry entry it does not have,
	// rather than serve it as an ordinary App (services.agentState).
	Agent bool `gorm:"not null;default:false" json:"-"`

	// Kind is the App's kind on the control plane (models.AppKind*); "" is
	// unknown (an App stored before this column), and one an older control
	// plane sends without a kind keeps what is stored. Only project_member is
	// acted on (MemberKey).
	Kind string `gorm:"size:32;not null;default:''" json:"-"`

	// CurrentGuardrailCapability is the App's guardrail capability as the
	// control plane had it with the grants stored here (read_only, read_tools
	// or acting), written in the same transaction as they are. The guardrails
	// apply the stricter of it and the pushed one (services.
	// strictestCapability). "" is not known: an App stored before this
	// column, or by an older control plane, whose Apps leave a known value as
	// it is, except in a snapshot, which always replaces it.
	CurrentGuardrailCapability string `gorm:"size:16;not null;default:''" json:"-"`

	// Relationships
	Credentials []Credential     `gorm:"foreignKey:AppID"`
	Tokens      []APIToken       `gorm:"foreignKey:AppID"`
	LLMs        []LLM            `gorm:"many2many:app_llms;"`
	Tools       []Tool           `gorm:"many2many:app_tools;"`
	Datasources []Datasource     `gorm:"many2many:app_datasources;"`
	// ModelRouters the App was granted (Enterprise); a grant lets the App
	// reach the router's LLMs through the router.
	ModelRouters []ModelRouter   `gorm:"many2many:app_model_routers;"`
	// SemanticRouters the App was granted (Enterprise).
	SemanticRouters []SemanticRouter `gorm:"many2many:app_semantic_routers;"`
	BudgetUsage []BudgetUsage    `gorm:"foreignKey:AppID"`
	Events      []AnalyticsEvent `gorm:"foreignKey:AppID"`
}

// MemberKey reports whether the App's own key is its user's: a project
// member's App (identity contract rule R7), and not one known to be an agent.
func (a *App) MemberKey() bool { return a.Kind == models.AppKindProjectMember && !a.Agent }

// Credential represents app credentials
type Credential struct {
	gorm.Model
	AppID      uint       `gorm:"not null"`
	App        *App       `gorm:"foreignKey:AppID"`
	KeyID      string     `gorm:"uniqueIndex;not null"`
	SecretHash string     `gorm:"not null"`
	Name       string
	IsActive   bool       `gorm:"default:true"`
	ExpiresAt  *time.Time
	LastUsedAt *time.Time
}

// AppLLM represents the many-to-many relationship between apps and LLMs
type AppLLM struct {
	AppID        uint      `gorm:"primaryKey"`
	LLMID        uint      `gorm:"primaryKey"`
	IsActive     bool      `gorm:"default:true"`
	CustomBudget float64
	CreatedAt    time.Time
}

// ModelPrice represents LLM model pricing information (full AI Gateway interface)
type ModelPrice struct {
	gorm.Model
	ModelName    string  `gorm:"not null;uniqueIndex:idx_model_vendor"` // Model name with composite unique index
	Vendor       string  `gorm:"not null;uniqueIndex:idx_model_vendor"` // Vendor with composite unique index
	CPT          float64 `gorm:"not null"`     // Cost per token (completion/output)
	CPIT         float64 `gorm:"not null"`     // Cost per input token (prompt)
	CacheWritePT float64 `gorm:"default:0"`   // Cost per cache write token
	CacheReadPT  float64 `gorm:"default:0"`   // Cost per cache read token
	// CacheWrite1hPT is the cost per 1 hour cache write token
	// (models.ModelPrice.CacheWrite1hPT); 0 bills those writes at CacheWritePT.
	CacheWrite1hPT float64 `gorm:"column:cache_write_1h_pt;default:0"`
	Currency     string  `gorm:"default:USD"`

	// Hub-and-Spoke Configuration
	Namespace    string  `gorm:"default:'';index:idx_model_price_namespace"` // Empty = global, specific = filtered to edge
}

// BudgetUsage tracks budget consumption per app per period.
// Note: Budgets are enforced at the APP level, not per-LLM.
// The unique index is on (AppID, PeriodStart, PeriodEnd) only.
// LLMID is kept for analytics/reporting purposes but is NOT part of the unique constraint.
type BudgetUsage struct {
	ID               uint      `gorm:"primaryKey"`
	AppID            uint      `gorm:"not null;uniqueIndex:idx_budget_app_period"`
	App              *App      `gorm:"foreignKey:AppID"`
	LLMID            *uint     `gorm:"index"` // For analytics only, not part of unique constraint
	LLM              *LLM      `gorm:"foreignKey:LLMID"`
	PeriodStart      time.Time `gorm:"not null;uniqueIndex:idx_budget_app_period"`
	PeriodEnd        time.Time `gorm:"not null;uniqueIndex:idx_budget_app_period"`
	TokensUsed       int64     `gorm:"default:0"`
	RequestsCount    int       `gorm:"default:0"`
	TotalCost        float64   `gorm:"default:0"`
	PromptTokens     int64     `gorm:"default:0"`
	CompletionTokens int64     `gorm:"default:0"`
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// AnalyticsEvent for request/response tracking
// Aligned with LLMChatRecord from main AI Studio for analytics parity
type AnalyticsEvent struct {
	ID             uint           `gorm:"primaryKey"`
	RequestID      string         `gorm:"uniqueIndex;not null"`
	AppID          uint           `gorm:"not null;index:idx_analytics_app"`
	App            *App           `gorm:"foreignKey:AppID"`
	LLMID          *uint
	LLM            *LLM           `gorm:"foreignKey:LLMID"`
	CredentialID   *uint
	Credential     *Credential    `gorm:"foreignKey:CredentialID"`

	// Fields matching LLMChatRecord for parity
	UserID              uint   `gorm:"index:idx_analytics_user"`      // User who made the request
	Name                string                                        // Model name (e.g., "gpt-4", "claude-3-opus")
	Vendor              string                                        // LLM vendor (e.g., "openai", "anthropic")
	InteractionType     string `gorm:"type:text;default:'proxy'"`    // "chat" or "proxy"
	Choices             int                                           // Number of choices in response
	ToolCalls           int                                           // Number of tool calls made
	ChatID              string                                        // Chat session identifier
	Currency            string `gorm:"default:USD"`                  // Currency for cost

	// Request/Response details
	Endpoint       string
	Method         string
	StatusCode     int

	// Token tracking (matching LLMChatRecord naming)
	PromptTokens           int     // Input tokens (matches LLMChatRecord)
	ResponseTokens         int     // Output tokens (matches LLMChatRecord)
	TotalTokens            int
	CacheWritePromptTokens int     // Cache creation/write tokens (e.g., Anthropic prompt caching)
	CacheReadPromptTokens  int     // Cache read tokens (e.g., Anthropic prompt caching)
	// CacheWrite1hPromptTokens is how many of CacheWritePromptTokens were
	// written with the 1 hour cache TTL.
	CacheWrite1hPromptTokens int `gorm:"column:cache_write_1h_prompt_tokens"`

	// Cost and timing
	Cost                   float64
	TotalTimeMS            int     // Request latency in milliseconds (matches LLMChatRecord)

	// Error tracking
	ErrorMessage           string
	Metadata               JSON `gorm:"type:json"`

	// Detailed payload storage (configurable)
	RequestBody    string         `gorm:"type:text"` // Store request payload
	ResponseBody   string         `gorm:"type:text"` // Store response payload

	// Router metadata (Enterprise), set when the request was addressed to a
	// router: its kind ("model_router"), slug, the pool or route chosen, and
	// why (RouteReason).
	RouterKind          string
	RouterSlug          string // Router slug
	RouterPoolName      string // Pool name that matched the model pattern
	Route               string // Named route chosen, for routers that have them
	RouteReason         string
	RouterSourceModel   string // Original model name before mapping
	RouterTargetModel   string // Model name after mapping (may be same as source)
	RouterSelectionAlgo string // Selection algorithm used: "round_robin" or "weighted"
	RouteScore          float64 // Semantic Router: similarity that decided an embedding match
	ShadowRoute         string  // Semantic Router shadow mode: the route the classifier picked

	// Who the call was for and the agent that made it, when an auth plugin
	// said (a delegated token's sub, and its act or azp). Audit only.
	OnBehalfOf  string `gorm:"size:255"`
	ActingAgent string `gorm:"size:255"`
	// AnalyticsIdentity is the rest of the request's identity (contract
	// section 9), as on the hub's records.
	models.AnalyticsIdentity

	// LLM failover: set when this attempt was a rung of FailoverFromLLMID's
	// waterfall; nil / 0 for a primary attempt.
	FailoverFromLLMID *uint `gorm:"index:idx_analytics_failover_from"`
	FailoverAttempt   int   `gorm:"default:0"`

	// Model class ("" generative, "decision") and, for a decision call, the
	// questions asked and the ones the model declined (answered = Choices).
	RequestKind       string `gorm:"size:16;default:'';index:idx_analytics_request_kind"`
	DecisionQuestions int
	DecisionRefusals  int

	// ServiceTier is the vendor service tier the usage was billed at
	// ("batch", "priority"...), as on the hub's LLMChatRecord.
	ServiceTier string `gorm:"size:32"`

	// GatewayRequestID is the gateway's request id (pkg/requestid, the
	// X-Tyk-AI-Request-ID the edge answered with); RequestID is this row's
	// key, unique per attempt. ClientRequestID is the caller's X-Request-ID.
	GatewayRequestID string `gorm:"size:64;index:idx_analytics_gateway_request"`
	ClientRequestID  string `gorm:"size:128"`

	// Timestamps
	TimeStamp      time.Time      `gorm:"index:idx_analytics_timestamp"` // Match LLMChatRecord field name
	CreatedAt      time.Time      `gorm:"index:idx_analytics_app"`
}

// Filter represents a filter script
type Filter struct {
	ID             uint      `gorm:"primaryKey" json:"id"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `gorm:"index" json:"deleted_at,omitempty"`
	Name           string    `gorm:"not null" json:"name"`
	Description    string    `json:"description"`
	Script         string    `gorm:"not null;type:text" json:"script"`
	ResponseFilter bool      `gorm:"default:false" json:"response_filter"` // true = response filter, false = request filter
	IsActive       bool      `gorm:"default:true" json:"is_active"`
	OrderIndex     int       `gorm:"default:0" json:"order_index"`
	// Kind is "script" (default) or "guardrail"; Config is the guardrail
	// configuration JSON as the hub rendered it for the edge.
	Kind   string `gorm:"default:'script'" json:"kind"`
	Config string `gorm:"type:text" json:"config"`
	// Mode is "enforce" or "log_only", as models.Filter.Mode on the hub.
	Mode string `gorm:"size:16;not null;default:'enforce'" json:"mode"`

	// Hub-and-Spoke Configuration
	Namespace      string    `gorm:"default:'';index:idx_filter_namespace" json:"namespace"` // Empty = global, specific = filtered to edge

	// Relationships
	LLMs []LLM `gorm:"many2many:llm_filters;" json:"llms,omitempty"`
}

// LLMFilter represents the many-to-many relationship between LLMs and filters
type LLMFilter struct {
	LLMID      uint      `gorm:"primaryKey" json:"llm_id"`
	FilterID   uint      `gorm:"primaryKey" json:"filter_id"`
	IsActive   bool      `gorm:"default:true" json:"is_active"`
	OrderIndex int       `gorm:"default:0" json:"order_index"`
	CreatedAt  time.Time `json:"created_at"`
}

// Plugin represents a plugin configuration
type Plugin struct {
	ID                  uint           `gorm:"primaryKey" json:"id"`
	Name                string         `gorm:"not null" json:"name"`
	Description         string         `json:"description"`
	Command             string         `gorm:"not null;size:500" json:"command"`
	Checksum            string         `gorm:"size:255" json:"checksum"`
	Config              JSON `gorm:"type:json" json:"config"`
	HookType            string         `gorm:"not null;size:50;index:idx_plugins_hook_type" json:"hook_type"`
	HookTypes           JSON `gorm:"type:json" json:"hook_types"`                         // All hook types this plugin supports
	HookTypesCustomized bool           `gorm:"default:false" json:"hook_types_customized"`          // True if user overrode manifest hooks
	IsActive            bool           `gorm:"index:idx_plugins_is_active" json:"is_active"`
	ServiceScopes       JSON `gorm:"type:json" json:"service_scopes"`                     // Service API scopes (e.g., ["llms.read", "apps.read"])
	// ConfigSecretsEncrypted holds the values of Config's top-level $SECRET/
	// references, by key, encrypted as the hub sent them; they are decrypted
	// only for the plugin's Initialize config, never echoed.
	ConfigSecretsEncrypted JSON `gorm:"type:json" json:"-"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
	DeletedAt           gorm.DeletedAt `gorm:"index" json:"deleted_at,omitempty"`

	// Hub-and-Spoke Configuration
	Namespace string `gorm:"default:'';index:idx_plugin_namespace" json:"namespace"` // Empty = global, specific = filtered to edge

	// AllowInternalHost is the hub's "Allow internal host" switch for this
	// plugin: its own host(s) are exempt from internal-address blocking here
	// (netguard.ExemptionFor); this edge's own environment still applies.
	AllowInternalHost bool `gorm:"not null;default:false" json:"allow_internal_host"`

	// Relationships
	LLMs []LLM `gorm:"many2many:llm_plugins;" json:"llms,omitempty"`
}

// HasServiceAccess checks if the plugin has been authorized for service API access
func (p *Plugin) HasServiceAccess() bool {
	// Plugin has service access if it has any service scopes defined
	if p.ServiceScopes == nil || len(p.ServiceScopes) == 0 {
		return false
	}

	var scopes []string
	if err := json.Unmarshal(p.ServiceScopes, &scopes); err != nil {
		return false
	}

	return len(scopes) > 0
}

// HasServiceScope checks if the plugin has a specific service scope
func (p *Plugin) HasServiceScope(requiredScope string) bool {
	if p.ServiceScopes == nil || len(p.ServiceScopes) == 0 {
		return false
	}

	var scopes []string
	if err := json.Unmarshal(p.ServiceScopes, &scopes); err != nil {
		return false
	}

	for _, scope := range scopes {
		if scope == requiredScope {
			return true
		}
	}

	return false
}

// GetServiceScopes returns the list of service scopes for this plugin
func (p *Plugin) GetServiceScopes() []string {
	if p.ServiceScopes == nil || len(p.ServiceScopes) == 0 {
		return []string{}
	}

	var scopes []string
	if err := json.Unmarshal(p.ServiceScopes, &scopes); err != nil {
		return []string{}
	}

	return scopes
}

// LLMPlugin represents the many-to-many relationship between LLMs and plugins
type LLMPlugin struct {
	LLMID          uint           `gorm:"primaryKey;index:idx_llm_plugins_llm_id" json:"llm_id"`
	PluginID       uint           `gorm:"primaryKey" json:"plugin_id"`
	OrderIndex     int            `gorm:"default:0;index:idx_llm_plugins_order" json:"order_index"`
	IsActive       bool           `gorm:"default:true" json:"is_active"`
	ConfigOverride JSON `gorm:"type:json" json:"config_override"`
	CreatedAt      time.Time      `json:"created_at"`
}

// EndpointAuthPlugin attaches an auth plugin to a gateway endpoint other than
// an LLM (ObjectType: datasource, tool, model_router, semantic_router or
// plugin, for a custom_endpoint plugin's /plugins/{slug}/ routes). When an
// endpoint has any, they alone authenticate its requests, in OrderIndex order.
// The hub owns the lists; the config sync rewrites them.
type EndpointAuthPlugin struct {
	ObjectType string    `gorm:"primaryKey;size:32;index:idx_endpoint_auth_plugins_order,priority:1" json:"object_type"`
	ObjectID   uint      `gorm:"primaryKey;autoIncrement:false;index:idx_endpoint_auth_plugins_order,priority:2" json:"object_id"`
	PluginID   uint      `gorm:"primaryKey;autoIncrement:false;index:idx_endpoint_auth_plugins_plugin" json:"plugin_id"`
	OrderIndex int       `gorm:"default:0;index:idx_endpoint_auth_plugins_order,priority:3" json:"order_index"`
	CreatedAt  time.Time `json:"created_at"`
}

func (EndpointAuthPlugin) TableName() string { return "endpoint_auth_plugins" }

// Endpoint kinds carrying an auth plugin list (EndpointAuthPlugin.ObjectType).
const (
	EndpointTypeDatasource     = "datasource"
	EndpointTypeTool           = "tool"
	EndpointTypeModelRouter    = "model_router"
	EndpointTypeSemanticRouter = "semantic_router"
	EndpointTypePlugin         = "plugin"
)

// TableName methods to ensure consistent table naming
func (APIToken) TableName() string     { return "api_tokens" }
func (LLM) TableName() string          { return "llms" }
func (App) TableName() string          { return "apps" }
func (Credential) TableName() string   { return "credentials" }
func (AppLLM) TableName() string       { return "app_llms" }
func (ModelPrice) TableName() string   { return "model_prices" }
func (BudgetUsage) TableName() string  { return "budget_usage" }
func (AnalyticsEvent) TableName() string { return "analytics_events" }
func (Filter) TableName() string       { return "filters" }
func (LLMFilter) TableName() string    { return "llm_filters" }
func (Plugin) TableName() string       { return "plugins" }
func (LLMPlugin) TableName() string    { return "llm_plugins" }

// EdgeInstance represents a registered edge instance (for control mode)
type EdgeInstance struct {
	ID            uint           `gorm:"primaryKey"`
	EdgeID        string         `gorm:"uniqueIndex;not null"`
	Namespace     string         `gorm:"index:idx_edge_namespace;not null;default:''"`
	Version       string         `gorm:"size:100"`
	BuildHash     string         `gorm:"size:64"`
	Metadata      JSON `gorm:"type:json"`
	LastHeartbeat *time.Time     `gorm:"index:idx_edge_heartbeat"`
	Status        string         `gorm:"size:50;default:'registered';index:idx_edge_namespace"`
	SessionID     string         `gorm:"size:255"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// PluginKV represents plugin key-value storage
type PluginKV struct {
	ID        uint       `gorm:"primaryKey"`
	Key       string     `gorm:"uniqueIndex;not null"`
	Value     []byte     `gorm:"type:bytea;not null"`
	PluginID  uint       `gorm:"not null;index"`
	Plugin    *Plugin    `gorm:"foreignKey:PluginID"`
	ExpireAt  *time.Time `gorm:"index:idx_plugin_kv_expire_at"` // Optional expiration timestamp
	CreatedAt time.Time
	UpdatedAt time.Time
}

// IsExpired checks if the plugin KV entry has expired
func (pkv *PluginKV) IsExpired() bool {
	if pkv.ExpireAt == nil {
		return false // No expiration set
	}
	return pkv.ExpireAt.Before(time.Now())
}

// ControlPayload represents a queued payload to be sent to the control plane
// This enables plugins on edge instances to send data back to their control-plane counterpart
type ControlPayload struct {
	ID            uint           `gorm:"primaryKey"`
	PluginID      uint           `gorm:"not null;index:idx_control_payload_plugin"`
	Payload       []byte         `gorm:"not null"`
	CorrelationID string         `gorm:"size:255;index:idx_control_payload_correlation"`
	Metadata      JSON `gorm:"type:json"`
	Sent          bool           `gorm:"default:false;index:idx_control_payload_sent"`
	SentAt        *time.Time
	CreatedAt     time.Time      `gorm:"index:idx_control_payload_created"`
}

// SyncState stores synchronization state for various sync mechanisms (e.g., budget sync)
// This ensures sequence numbers survive edge restarts and prevent reprocessing events
type SyncState struct {
	ID             uint      `gorm:"primaryKey"`
	Topic          string    `gorm:"uniqueIndex;not null"` // e.g., "budget.sync"
	// For the topic "control.contact" (the edge's last contact with a
	// control plane) this is not a sequence: it holds the MAC that
	// authenticates LastSyncAt (services.RecordControlContact).
	SequenceNumber uint64    `gorm:"default:0"`
	LastSyncAt     time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// AppliedSnapshotID is the ID of the one row of applied_snapshots.
const AppliedSnapshotID = 1

// AppliedSnapshot is the configuration snapshot an edge last applied: the
// snapshot itself, not only the tables it produced, because part of an
// edge's configuration lives in memory only (prompt templates, guardrail
// exceptions and capabilities, tracing keys) and is rebuilt by applying a
// snapshot. The table holds one row (AppliedSnapshotID), replaced in the
// transaction that applies a snapshot, so it always matches the tables.
// See features/ActiveActive.md, Phase 3.
type AppliedSnapshot struct {
	ID uint `gorm:"primaryKey;autoIncrement:false"`
	// Checksum is what the edge reports to the hub in heartbeats for this
	// configuration: the hub's checksum, or one of its own when entries
	// were left out.
	Checksum  string `gorm:"size:64"`
	Version   string `gorm:"size:255"`
	Namespace string `gorm:"size:255"`
	AppliedAt time.Time
	// Snapshot is the ConfigurationSnapshot protobuf as received, encrypted
	// with a key derived from ENCRYPTION_KEY (AES-256-GCM, random nonce
	// prepended). Up to GRPC_MAX_MESSAGE_SIZE (16 MB by default): a BLOB on
	// SQLite, bytea on Postgres.
	Snapshot []byte
}

// HubList is the last list of one kind the control plane sent outside the
// configuration snapshot (agent Apps with their status, suspended agents),
// stored whole so that an edge restarted without its control plane still
// goes by it, over the older snapshot it has (services.hubLists).
type HubList struct {
	Kind string `gorm:"primaryKey;size:64"`
	// Hash is the SHA-256 of the list, in hex.
	Hash string `gorm:"size:64"`
	// Namespace is the edge's. A list of another namespace is not used.
	Namespace string `gorm:"size:255"`
	StoredAt  time.Time
	// Data is the list's protobuf message, encrypted as
	// AppliedSnapshot.Snapshot is.
	Data []byte
}

// SyncedCredential is one App key as an edge with full credential sync
// (EDGE_CREDENTIAL_SYNC=full) knows it: the key's credential hash
// (pkg/credhash), never the key, and whether it may be used. The control
// plane sends the list and its changes; the edge validates from it. See
// features/ActiveActive.md, Phase 4.
type SyncedCredential struct {
	// SecretHash is the key's credential hash: what a request's key is
	// hashed to and looked up by.
	SecretHash   string `gorm:"primaryKey;size:67"`
	CredentialID uint   `gorm:"index"`
	AppID        uint   `gorm:"index"`
	Active       bool
	Deleted      bool
	// Kind is "personal" for a personal project key (TAS-79), which has no
	// App (AppID 0): UserID is its user and DefaultProjectID the project
	// it charges without X-Tyk-Project (0: none). "" for an App key.
	Kind             string `gorm:"size:16;not null;default:''"`
	UserID           uint   `gorm:"not null;default:0"`
	DefaultProjectID uint   `gorm:"not null;default:0"`
	// UpdatedAt is when the credential last changed on the control plane.
	UpdatedAt time.Time `gorm:"autoUpdateTime:false"`
	// SyncedAt is when the edge last received the row. A full sync removes
	// the rows it did not bring.
	SyncedAt time.Time `gorm:"index"`
}

// SyncedAppFingerprint is what the credential sync last stored for an App:
// a hash of the App as the control plane sent it (its deterministic
// protobuf encoding), and the updated_at the sync wrote on the App's row. A
// later sync skips an App whose fingerprint is unchanged and whose row still
// has that updated_at; any other write of the row (the configuration
// snapshot, a key validated on demand, a plugin) changes updated_at, so the
// App is stored again. A field added to the App later changes the
// fingerprint and is never silently skipped.
type SyncedAppFingerprint struct {
	AppID        uint      `gorm:"primaryKey;autoIncrement:false"`
	Fingerprint  string    `gorm:"size:64;not null"`
	AppUpdatedAt time.Time `gorm:"not null"`
}

// BudgetBlock is an App the control plane says this gateway must refuse on
// budget grounds (Enterprise): its Studio budget is 0, or its team has spent
// a hard-blocking team budget. The budget sync replaces the whole table each
// interval; it is persisted so a restarted edge keeps refusing until the
// next sync.
type BudgetBlock struct {
	AppID     uint   `gorm:"primaryKey;autoIncrement:false"`
	Reason    string `gorm:"size:255"`
	UpdatedAt time.Time
}

// LLMBudgetBlock is an LLM the control plane says this gateway must refuse
// on budget grounds (Enterprise): its Studio budget is 0 or spent. Kept and
// replaced like BudgetBlock.
type LLMBudgetBlock struct {
	LLMID     uint   `gorm:"primaryKey;autoIncrement:false"`
	Reason    string `gorm:"size:255"`
	UpdatedAt time.Time
}

// IdentityBudget is the budget of a signed-in user or an agent type as the
// last budget sync gave it (Enterprise): its limit, its period, and why it
// must be refused until PeriodEnd, if it must. Written only when one of these
// changes, never for spend alone (BudgetSpend has that), so a restarted edge
// keeps enforcing until the next sync.
type IdentityBudget struct {
	Scope       string  `gorm:"primaryKey;size:16"`
	IdentityKey string  `gorm:"primaryKey;size:255"`
	LimitAmount float64 `gorm:"not null"`
	Period      string  `gorm:"size:16"`
	StartDate   *time.Time
	PeriodStart time.Time
	PeriodEnd   time.Time
	Block       string `gorm:"size:255"`
	// BudgetID is the budget's id on the control plane, 0 from an older one.
	BudgetID uint `gorm:"not null;default:0"`
	// MixedCurrency: the spend is in several currencies.
	MixedCurrency bool `gorm:"not null;default:false"`
	UpdatedAt     time.Time
}

// BudgetDetails is what the last budget syncs said of the budgets behind
// blocks and of the settings of budgets (Enterprise), as JSON in one row with
// the ID 1. Written only when it changes.
type BudgetDetails struct {
	ID        uint   `gorm:"primaryKey;autoIncrement:false"`
	Data      string `gorm:"type:text;not null"`
	UpdatedAt time.Time
}

// TableName pins the table name.
func (BudgetDetails) TableName() string { return "budget_details" }

// BudgetSpend is the spend, in dollars, of an LLM's budget (Scope "llm", the
// key its id) or of an IdentityBudget in one budget period, given in unix
// seconds. The analytics writer stores it with its batches, so a restarted
// edge counts on from it until the next sync. Each period has its own row: of
// edges that share the database, one can be a sync behind and still write the
// period before a budget reset.
type BudgetSpend struct {
	Scope       string  `gorm:"primaryKey;size:16"`
	SpendKey    string  `gorm:"primaryKey;size:255"`
	PeriodStart int64   `gorm:"primaryKey;autoIncrement:false"`
	PeriodEnd   int64   `gorm:"primaryKey;autoIncrement:false"`
	Spent       float64 `gorm:"not null"`
	// UpdatedAt is when the spend was taken from memory.
	UpdatedAt time.Time
}

// SessionSpend is what a coding session has spent, in the unit of its caps
// (Enterprise, models.SessionCap), the sessions it started included. The client names
// the session, so it counts only within its App and resolved user. A row idle for long
// enough is removed.
//
// ParentID and AgentType are empty until the session spends with one. Rows from before
// there were these columns stay that way until then: they count as sessions that no
// other one started, and only for the caps of projects and of the agent type that a
// request of the session itself names.
type SessionSpend struct {
	AppID     uint      `gorm:"primaryKey;autoIncrement:false"`
	UserID    uint      `gorm:"primaryKey;autoIncrement:false"`
	SessionID string    `gorm:"primaryKey;size:255"`
	ParentID  string    `gorm:"size:255;not null;default:''"`
	AgentType string    `gorm:"size:64;not null;default:''"`
	Spent     float64   `gorm:"not null"`
	UpdatedAt time.Time `gorm:"index"`
}

// ModelRouter represents a model router configuration (Enterprise)
// Routes incoming requests to LLM vendors based on model name patterns
type ModelRouter struct {
	ID          uint           `gorm:"primaryKey" json:"id"`
	Name        string         `gorm:"not null" json:"name"`
	Slug        string         `gorm:"uniqueIndex:idx_router_slug_namespace;not null" json:"slug"`
	Description string         `json:"description"`
	APICompat   string         `gorm:"default:'openai'" json:"api_compat"` // Currently only 'openai' supported
	IsActive    bool           `gorm:"default:false;index:idx_router_active" json:"is_active"`
	Namespace   string         `gorm:"default:'';uniqueIndex:idx_router_slug_namespace;index:idx_router_namespace" json:"namespace"`
	Pools       []ModelPool    `gorm:"foreignKey:RouterID;constraint:OnDelete:CASCADE" json:"pools"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `gorm:"index" json:"deleted_at,omitempty"`
}

// ModelPool groups vendors that handle specific model patterns
type ModelPool struct {
	ID                 uint           `gorm:"primaryKey" json:"id"`
	RouterID           uint           `gorm:"not null;index:idx_pool_router" json:"router_id"`
	Name               string         `gorm:"not null" json:"name"`
	ModelPattern       string         `gorm:"not null" json:"model_pattern"` // Glob pattern, e.g., "claude-*"
	SelectionAlgorithm string         `gorm:"default:'round_robin'" json:"selection_algorithm"` // "round_robin" or "weighted"
	Priority           int            `gorm:"default:0" json:"priority"` // Higher priority pools are checked first
	Vendors            []PoolVendor   `gorm:"foreignKey:PoolID;constraint:OnDelete:CASCADE" json:"vendors"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `gorm:"index" json:"deleted_at,omitempty"`
}

// PoolVendor represents an LLM vendor within a pool
type PoolVendor struct {
	ID        uint           `gorm:"primaryKey" json:"id"`
	PoolID    uint           `gorm:"not null;index:idx_vendor_pool" json:"pool_id"`
	LLMID     uint           `gorm:"not null;index:idx_vendor_llm" json:"llm_id"`
	LLMSlug   string         `gorm:"not null" json:"llm_slug"` // Denormalized for quick lookup
	Weight    int            `gorm:"default:1" json:"weight"`  // Used for weighted selection
	IsActive  bool           `gorm:"default:true" json:"is_active"`
	LLM       *LLM           `gorm:"foreignKey:LLMID" json:"llm,omitempty"`
	Mappings  []ModelMapping `gorm:"foreignKey:VendorID;constraint:OnDelete:CASCADE" json:"mappings"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `gorm:"index" json:"deleted_at,omitempty"`
}

// ModelMapping allows renaming models for a specific vendor
type ModelMapping struct {
	ID          uint           `gorm:"primaryKey" json:"id"`
	VendorID    uint           `gorm:"not null;index:idx_mapping_vendor" json:"vendor_id"`
	SourceModel string         `gorm:"not null" json:"source_model"` // Model name from request
	TargetModel string         `gorm:"not null" json:"target_model"` // Model name to send to this vendor
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `gorm:"index" json:"deleted_at,omitempty"`
}

// Tool represents a tool configuration (synced from control plane)
type Tool struct {
	gorm.Model
	Name                string `gorm:"not null" json:"name"`
	Slug                string `gorm:"uniqueIndex;not null" json:"slug"`
	Description         string `json:"description"`
	ToolType            string `json:"tool_type"`
	OASSpec             string `gorm:"type:text" json:"oas_spec"`
	AvailableOperations string `json:"available_operations"`
	PrivacyScore        int    `json:"privacy_score"`
	AuthKeyEncrypted    string `json:"auth_key_encrypted"`
	AuthSchemaName      string `json:"auth_schema_name"`
	Active              bool   `gorm:"default:true" json:"active"`
	Namespace           string `gorm:"default:'';index:idx_tool_namespace" json:"namespace"`
	// Access methods, stored inverted as on the control plane (models.Tool):
	// the zero value leaves a method on, so a hub that does not send the
	// switches keeps today's behaviour.
	RESTAccessDisabled bool `gorm:"not null;default:false" json:"rest_access_disabled"`
	MCPAccessDisabled  bool `gorm:"not null;default:false" json:"mcp_access_disabled"`
	// GovernedMetadata holds gateway-visible governed metadata from the control plane (Enterprise).
	GovernedMetadata JSON `gorm:"type:json" json:"governed_metadata"`
	// TracingContentModeMax is the hub tool's agent tracing content mode cap
	// (Enterprise); "" is no cap.
	TracingContentModeMax string `json:"tracing_content_mode_max"`

	// AllowInternalHost is the hub's "Allow internal host" switch for this
	// tool: its own host(s) are exempt from internal-address blocking here
	// (netguard.ExemptionFor); this edge's own environment still applies.
	AllowInternalHost bool `gorm:"not null;default:false" json:"allow_internal_host"`

	// Relationships
	Filters []Filter `gorm:"many2many:tool_filters;" json:"filters,omitempty"`
	Apps    []App    `gorm:"many2many:app_tools;" json:"apps,omitempty"`
}

// Datasource represents a datasource configuration (synced from control plane)
type Datasource struct {
	gorm.Model
	Name                  string `gorm:"not null" json:"name"`
	ShortDescription      string `json:"short_description"`
	LongDescription       string `json:"long_description"`
	Icon                  string `json:"icon"`
	Url                   string `json:"url"`
	PrivacyScore          int    `json:"privacy_score"`
	DBSourceType          string `json:"db_source_type"`
	DBConnStringEncrypted string `json:"db_conn_string_encrypted"`
	DBConnAPIKeyEncrypted string `json:"db_conn_api_key_encrypted"`
	DBName                string `json:"db_name"`
	EmbedVendor           string `json:"embed_vendor"`
	EmbedUrl              string `json:"embed_url"`
	EmbedAPIKeyEncrypted  string `json:"embed_api_key_encrypted"`
	EmbedModel            string `json:"embed_model"`
	Active                bool   `gorm:"default:true" json:"active"`
	Namespace             string `gorm:"default:'';index:idx_ds_namespace" json:"namespace"`
	// GovernedMetadata holds gateway-visible governed metadata from the control plane (Enterprise).
	GovernedMetadata JSON `gorm:"type:json" json:"governed_metadata"`
	// TracingContentModeMax is the hub datasource's agent tracing content
	// mode cap (Enterprise); "" is no cap.
	TracingContentModeMax string `json:"tracing_content_mode_max"`
	// IdentityRequirements are the hub datasource's identity requirements
	// (TAS-123), enforced by the proxy.
	IdentityRequirements

	// AllowInternalHost is the hub's "Allow internal host" switch for this
	// datasource (vector store): its own host(s) are exempt from internal-address blocking here
	// (netguard.ExemptionFor); this edge's own environment still applies.
	AllowInternalHost bool `gorm:"not null;default:false" json:"allow_internal_host"`
	// EmbedAllowInternalHost is the switch of the datasource's embedder.
	EmbedAllowInternalHost bool `gorm:"not null;default:false" json:"embed_allow_internal_host"`

	// Relationships
	Apps []App `gorm:"many2many:app_datasources;" json:"apps,omitempty"`
}

// OAuthClientEdge represents an OAuth 2.0 client (synced from control plane for MCP auth)
type OAuthClientEdge struct {
	gorm.Model
	ClientID     string `gorm:"type:varchar(255);uniqueIndex;not null" json:"client_id"`
	ClientSecret string `gorm:"type:varchar(255);not null" json:"client_secret"` // bcrypt hash
	ClientName   string `gorm:"type:varchar(255);not null" json:"client_name"`
	RedirectURIs string `gorm:"type:text" json:"redirect_uris"`
	UserID       uint   `gorm:"index" json:"user_id"`
	Scope        string `gorm:"type:varchar(255)" json:"scope"`
}

// AccessTokenEdge represents an OAuth 2.0 access token (synced from control plane for MCP auth)
type AccessTokenEdge struct {
	gorm.Model
	TokenHash      string    `gorm:"type:varchar(64);uniqueIndex;not null" json:"token_hash"` // SHA-256 hash for O(1) lookup
	TokenEncrypted string    `gorm:"type:varchar(255);not null" json:"token_encrypted"`       // Encrypted token (for returning to caller)
	ClientID       string    `gorm:"type:varchar(255);not null" json:"client_id"`
	UserID         uint      `gorm:"not null" json:"user_id"`
	AppID          uint      `gorm:"index" json:"app_id"` // App selected at consent; 0 means unbound and authorises nothing
	Scope          string    `gorm:"type:varchar(255)" json:"scope"`
	ExpiresAt      time.Time `gorm:"not null" json:"expires_at"`
	// Grant and Identity are the hub's AccessToken.Grant and Identity: an
	// ID-JAG token ("id_jag") is valid for the Agent App bound to its
	// client, and Identity holds the subject and actors it carried.
	Grant    string `gorm:"column:grant_type;type:varchar(32);not null;default:''" json:"grant"`
	Identity string `gorm:"type:text;not null;default:''" json:"identity"`
	// SignIn is the hub's AccessToken.SignInBinding (TAS-84 znqr.33, R13):
	// set on a token a sign-in client was issued, the only tokens served
	// on LLM routes.
	SignIn SignInBindingEdge `gorm:"embedded;embeddedPrefix:sign_in_" json:"sign_in"`
}

// SignInBindingEdge is a sign-in token's binding (pb.SignInBinding).
type SignInBindingEdge struct {
	AgentType      string `gorm:"type:varchar(64);not null;default:''" json:"agent_type,omitempty"`
	ProjectID      uint   `gorm:"not null;default:0" json:"project_id,omitempty"`
	PolicyID       string `gorm:"type:varchar(255);not null;default:''" json:"policy_id,omitempty"`
	PolicyVersion  string `gorm:"type:varchar(64);not null;default:''" json:"policy_version,omitempty"`
	PolicyChecksum string `gorm:"type:varchar(128);not null;default:''" json:"policy_checksum,omitempty"`
}

// AppTool represents the many-to-many relationship between apps and tools
type AppTool struct {
	AppID     uint      `gorm:"primaryKey"`
	ToolID    uint      `gorm:"primaryKey"`
	CreatedAt time.Time
}

// AppModelRouter is a Model Router grant: the App may call the router.
type AppModelRouter struct {
	AppID         uint `gorm:"primaryKey"`
	ModelRouterID uint `gorm:"primaryKey"`
	CreatedAt     time.Time
}

// SemanticRouter is a Semantic Router (Enterprise). ConfigJSON is the
// pkg/semanticrouting.Config the hub sent; SemanticRouterService compiles it.
type SemanticRouter struct {
	ID         uint      `gorm:"primaryKey" json:"id"`
	Name       string    `gorm:"not null" json:"name"`
	Slug       string    `gorm:"uniqueIndex:idx_semantic_router_slug_namespace;not null" json:"slug"`
	Namespace  string    `gorm:"default:'';uniqueIndex:idx_semantic_router_slug_namespace" json:"namespace"`
	IsActive   bool      `gorm:"default:false" json:"is_active"`
	ConfigJSON string    `gorm:"type:text" json:"config_json"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// AppSemanticRouter is a Semantic Router grant: the App may call the router.
type AppSemanticRouter struct {
	AppID            uint `gorm:"primaryKey"`
	SemanticRouterID uint `gorm:"primaryKey"`
	CreatedAt        time.Time
}

// AppDatasource represents the many-to-many relationship between apps and datasources
type AppDatasource struct {
	AppID        uint      `gorm:"primaryKey"`
	DatasourceID uint      `gorm:"primaryKey"`
	CreatedAt    time.Time
}

// ToolFilter represents the many-to-many relationship between tools and filters
type ToolFilter struct {
	ToolID    uint      `gorm:"primaryKey"`
	FilterID  uint      `gorm:"primaryKey"`
	CreatedAt time.Time
}

// TableName methods for new models
func (EdgeInstance) TableName() string      { return "edge_instances" }
func (PluginKV) TableName() string          { return "plugin_kv" }
func (ControlPayload) TableName() string    { return "control_payloads" }
func (SyncState) TableName() string         { return "sync_states" }
func (AppliedSnapshot) TableName() string   { return "applied_snapshots" }
func (SyncedCredential) TableName() string  { return "synced_credentials" }
func (ModelRouter) TableName() string       { return "model_routers" }
func (ModelPool) TableName() string         { return "model_pools" }
func (PoolVendor) TableName() string        { return "pool_vendors" }
func (ModelMapping) TableName() string      { return "model_mappings" }
func (Tool) TableName() string              { return "tools" }
func (Datasource) TableName() string        { return "datasources" }
func (OAuthClientEdge) TableName() string   { return "oauth_clients" }
func (AccessTokenEdge) TableName() string   { return "access_tokens" }
func (AppTool) TableName() string           { return "app_tools" }
func (AppModelRouter) TableName() string    { return "app_model_routers" }
func (SemanticRouter) TableName() string    { return "semantic_routers" }
func (AppSemanticRouter) TableName() string { return "app_semantic_routers" }
func (AppDatasource) TableName() string     { return "app_datasources" }
func (ToolFilter) TableName() string        { return "tool_filters" }
