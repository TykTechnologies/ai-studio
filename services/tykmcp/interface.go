// Package tykmcp defines the Tyk Dashboard MCP integration: MCP proxies
// defined in a Tyk Dashboard are discovered and published to the AI Portal as
// an asset class, registered from Studio into the Dashboard, proposed by
// portal users through the submission workflow, and access keys are brokered
// against Tyk security policies.
//
// The Tyk Gateway is the only MCP data plane; Studio is the catalogue, the
// approval workflow, the credential broker and the audit ledger.
//
// Community Edition ships a no-op implementation that answers every query
// with ErrEnterpriseFeature. Enterprise Edition registers the real one via
// the factory in this package.
package tykmcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/mcpintrospect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrEnterpriseFeature is returned by Community Edition for every operation.
var ErrEnterpriseFeature = errors.New("the Tyk Dashboard MCP integration is an Enterprise Edition feature - visit https://tyk.io/ai-studio/pricing for more information")

// Errors shared by both editions. Handlers map them onto HTTP statuses.
var (
	ErrDisabled              = errors.New("the Tyk Dashboard MCP integration is disabled")
	ErrNotFound              = errors.New("tyk mcp resource not found")
	ErrConflict              = errors.New("the record was modified by someone else; reload and retry")
	ErrInvalidState          = errors.New("operation not allowed in the current state")
	ErrURLPolicy             = errors.New("url is not allowed by the Tyk Dashboard URL policy")
	ErrValidation            = errors.New("invalid input")
	ErrCapabilityUnavailable = errors.New("the Tyk Dashboard connection does not permit this operation")
	ErrSameActivator         = errors.New("a connection must be activated by a different administrator than the one who created it (set TYK_MCP_REQUIRE_DIFFERENT_ACTIVATOR=false to let one administrator activate their own connections)")
	ErrDashboard             = errors.New("tyk dashboard request failed")
	ErrDashboardConflict     = errors.New("the definition changed on the Tyk Dashboard since it was loaded; reload and retry")
	ErrInvalidBundle         = errors.New("the policy bundle is invalid")
	ErrNotBrokerable         = errors.New("no access key can be minted for this MCP server")
	ErrNotVisible            = errors.New("MCP server is not available to you")
	ErrInUse                 = errors.New("the connection still has live credentials")
	ErrUpstreamDiscovery     = errors.New("could not list the MCP server's tools")
)

// ErrSubmissionExchangesTokens refuses a submission, in its check and on
// approval, if the API template of its connection turns token exchange on,
// whatever the sign-in method (RegisterPreview.ExchangesTokens): a submission
// has no way to accept the audiences.
func ErrSubmissionExchangesTokens(connection string) error {
	return fmt.Errorf("%w: the API template of connection %q turns token exchange on, and a submission cannot accept the audiences that come with it. Register the server on the MCP servers page instead, or use a template without token exchange", ErrValidation, connection)
}

// Actor is the administrator or portal user performing an operation.
type Actor struct {
	UserID uint
	Email  string
	Name   string
	// CanExecute reports whether the actor holds the execute permission that
	// lets widening credential changes apply without a review. For an
	// action on one server it is checked in that server's Workspace.
	CanExecute bool
	// WorkspaceID is the Workspace an object the call creates lands in (the
	// API's landing rule, D5); 0 for the Default.
	WorkspaceID uint
}

// ConnectionInput creates a connection. Kind gateway connects a Tyk OSS
// Gateway cluster: DashboardURL is then a node's Gateway API URL and
// DashboardAccessToken the gateway secret, and the Dashboard-only fields
// (template, MDCB, gateway tags) must be empty.
type ConnectionInput struct {
	Name                  string                 `json:"name"`
	Description           string                 `json:"description"`
	Kind                  string                 `json:"kind"` // dashboard (default) | gateway
	DashboardURL          string                 `json:"dashboard_url"`
	GatewayBaseURL        string                 `json:"gateway_base_url"`
	TemplateID            string                 `json:"template_id"`
	DashboardAccessToken  string                 `json:"dashboard_access_token"`
	OrgID                 string                 `json:"org_id"`
	DeclaredMode          string                 `json:"declared_mode"`
	SyncIntervalSeconds   int                    `json:"sync_interval_seconds"`
	AutoPublish           bool                   `json:"auto_publish"`
	DefaultPrivacyScore   *int                   `json:"default_privacy_score"`
	AcceptHandoffs        *bool                  `json:"accept_handoffs"`
	KeyDefaults           *models.TykKeyDefaults `json:"key_defaults"`
	AllowInternalHost     bool                   `json:"allow_internal_host"`
	MDCBURL               string                 `json:"mdcb_url"`
	MDCBAccessToken       string                 `json:"mdcb_access_token"`
	MDCBAllowInternalHost bool                   `json:"mdcb_allow_internal_host"`
	KnownGatewayTags      []models.TykGatewayTag `json:"known_gateway_tags"`
	GatewayBaseURLs       map[string]string      `json:"gateway_base_urls"`
	// Tyk Gateway connections only.
	GatewayDiscovery     string   `json:"gateway_discovery"` // single (default) | static | dns
	GatewayNodeURLs      []string `json:"gateway_node_urls"`
	GatewaySharedStorage bool     `json:"gateway_shared_storage"`
}

// ConnectionPatch updates a connection. Nil fields are left unchanged. An
// empty token string leaves the stored token alone; a new value replaces it.
type ConnectionPatch struct {
	Name                  *string                 `json:"name"`
	Description           *string                 `json:"description"`
	DashboardURL          *string                 `json:"dashboard_url"`
	GatewayBaseURL        *string                 `json:"gateway_base_url"`
	TemplateID            *string                 `json:"template_id"`
	DashboardAccessToken  *string                 `json:"dashboard_access_token"`
	OrgID                 *string                 `json:"org_id"`
	DeclaredMode          *string                 `json:"declared_mode"`
	SyncIntervalSeconds   *int                    `json:"sync_interval_seconds"`
	AutoPublish           *bool                   `json:"auto_publish"`
	DefaultPrivacyScore   *int                    `json:"default_privacy_score"`
	ClearPrivacyScore     bool                    `json:"clear_default_privacy_score"`
	AcceptHandoffs        *bool                   `json:"accept_handoffs"`
	KeyDefaults           *models.TykKeyDefaults  `json:"key_defaults"`
	AllowInternalHost     *bool                   `json:"allow_internal_host"`
	MDCBURL               *string                 `json:"mdcb_url"`
	MDCBAccessToken       *string                 `json:"mdcb_access_token"`
	MDCBAllowInternalHost *bool                   `json:"mdcb_allow_internal_host"`
	KnownGatewayTags      *[]models.TykGatewayTag `json:"known_gateway_tags"`
	GatewayBaseURLs       *map[string]string      `json:"gateway_base_urls"`
	GatewayDiscovery      *string                 `json:"gateway_discovery"`
	GatewayNodeURLs       *[]string               `json:"gateway_node_urls"`
	GatewaySharedStorage  *bool                   `json:"gateway_shared_storage"`
	LockVersion           int                     `json:"lock_version"`
}

// ProbeResult is what the capability probe learned about a Dashboard.
type ProbeResult struct {
	Capabilities  map[string]models.TykCapability `json:"capabilities"`
	EffectiveMode string                          `json:"effective_mode"`
	DeclaredMode  string                          `json:"declared_mode"`
	OrgID         string                          `json:"org_id,omitempty"`
	DataPlanes    []models.TykDataPlane           `json:"data_planes"`
	Warnings      []string                        `json:"warnings"`
	Reachable     bool                            `json:"reachable"`
	ProbedAt      time.Time                       `json:"probed_at"`
}

// AppMCPServerView is one MCP server as seen from an App.
type AppMCPServerView struct {
	ID             uint                                 `json:"id"`
	ConnectionID   *uint                                `json:"connection_id"`
	ConnectionName string                               `json:"connection_name,omitempty"`
	Name           string                               `json:"name"`
	Slug           string                               `json:"slug"`
	Kind           string                               `json:"kind"`
	AuthMode       string                               `json:"auth_mode"`
	EndpointURL    string                               `json:"endpoint_url"`
	EndpointURLs   map[string]string                    `json:"endpoint_urls"`
	PRM            *models.MCPProtectedResourceMetadata `json:"prm,omitempty"`
	HeaderName     string                               `json:"header_name,omitempty"`
	Brokerable     bool                                 `json:"brokerable"`
	GrantKind      string                               `json:"grant_kind"`
	GrantOpen      bool                                 `json:"grant_open"`
	// Governance says who governs access to the server (studio, idp or
	// external), from models.MCPGovernanceMode.
	Governance models.MCPGovernance `json:"governance"`
}

// AppMCPSummary is the App page's MCP section: the servers the App reaches
// and the credentials minted for it, one per connection.
type AppMCPSummary struct {
	Servers     []AppMCPServerView             `json:"servers"`
	Credentials []models.MCPCredentialResponse `json:"credentials"`
	// Connections lists, per connection the App touches, whether a key can
	// be minted now and why not otherwise.
	Connections []AppMCPConnectionState `json:"connections"`
}

// AppMCPConnectionState summarises one connection for the App page.
type AppMCPConnectionState struct {
	ConnectionID   uint   `json:"connection_id"`
	ConnectionName string `json:"connection_name"`
	CanMint        bool   `json:"can_mint"`
	Reason         string `json:"reason,omitempty"`
	CredentialID   string `json:"credential_id,omitempty"`
	// AggregatorSupported says the connection's gateways run Tyk MCP
	// aggregators (the probe found mcp_aggregator, Tyk 5.17+).
	AggregatorSupported bool `json:"aggregator_supported"`
	// Aggregator is the App's MCP aggregator on the connection, when on.
	Aggregator *AppAggregatorView `json:"aggregator,omitempty"`
}

// AppAggregatorView is an App's Tyk MCP aggregator on one connection: one
// MCP endpoint for the App's servers there. Removals apply immediately (a
// server or tool the App's key no longer reaches leaves the aggregator);
// new servers join on the next save.
type AppAggregatorView struct {
	ConnectionID uint                         `json:"connection_id"`
	TykAPIID     string                       `json:"tyk_api_id"`
	EndpointURL  string                       `json:"endpoint_url"`
	Members      []models.MCPAggregatorMember `json:"members"`
	// LeftOut lists the App's servers the aggregator does not include, and why.
	LeftOut   []SkippedServer `json:"left_out"`
	Warnings  []string        `json:"warnings,omitempty"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// MintInput names the App and connection to mint for.
type MintInput struct {
	AppID        uint `json:"app_id"`
	ConnectionID uint `json:"connection_id"`
}

// KeyLimitsNote starts the part of a credential's last_error that says which
// servers do not have their own limit on the key. The key itself works.
const KeyLimitsNote = "Limits: "

// SkippedForLimits is the reason of a SkippedServer that could not have its own
// limit on the key. App owners read it; last_error has the details.
const SkippedForLimits = "it cannot have its own limit on this key; an administrator can see why"

// SkippedServer is a bound server the key could not cover.
type SkippedServer struct {
	ID     uint   `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// LeftoverPolicy is a policy AI Studio made that stays at Tyk.
type LeftoverPolicy struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// MintedCredential is the mint result. Key is returned exactly once.
type MintedCredential struct {
	Credential models.MCPCredentialResponse `json:"credential"`
	Key        string                       `json:"key"`
	Servers    []AppMCPServerView           `json:"servers"`
	Skipped    []SkippedServer              `json:"skipped"`
}

// CredentialFilter narrows ListCredentials.
type CredentialFilter struct {
	AppID        uint
	ConnectionID uint
	ServerID     uint // credentials of Apps bound to this server
	UserID       uint // credentials of Apps owned by this user
	Status       string
	Drift        string
	Page         int
	PageSize     int
	// AppScopes are conditions on the apps table from the API layer
	// (Enterprise Workspaces): only credentials of the Apps they select are
	// listed. Empty: no limit.
	AppScopes []func(*gorm.DB) *gorm.DB
}

// CredentialList is one page of credentials.
type CredentialList struct {
	Credentials []models.MCPCredentialResponse `json:"credentials"`
	Total       int64                          `json:"total"`
	Page        int                            `json:"page"`
	PageSize    int                            `json:"page_size"`
}

// AccessReportRow answers "who has access to what": one row per open (or,
// when IncludeRevoked, any) grant with the credential that backs it.
type AccessReportRow struct {
	GrantID          uint       `json:"grant_id"`
	AppID            uint       `json:"app_id"`
	AppName          string     `json:"app_name"`
	UserID           uint       `json:"user_id"`
	UserEmail        string     `json:"user_email"`
	ServerID         uint       `json:"server_id"`
	ServerName       string     `json:"server_name"`
	ConnectionID     *uint      `json:"connection_id"`
	ConnectionName   string     `json:"connection_name,omitempty"`
	GrantKind        string     `json:"grant_kind"`
	GrantedAt        time.Time  `json:"granted_at"`
	RevokedAt        *time.Time `json:"revoked_at,omitempty"`
	RevokeReason     string     `json:"revoke_reason,omitempty"`
	CredentialID     string     `json:"credential_id,omitempty"`
	CredentialHash   string     `json:"credential_hash,omitempty"`
	CredentialStatus string     `json:"credential_status,omitempty"`
}

// ReportFilter narrows AccessReport.
type ReportFilter struct {
	ConnectionID   uint
	ServerID       uint
	UserID         uint
	AppID          uint
	IncludeRevoked bool
	// AppScopes limit the report to the Apps they select (as in
	// CredentialFilter).
	AppScopes []func(*gorm.DB) *gorm.DB
}

// Status describes the running feature so the UI can explain itself.
type Status struct {
	Available bool `json:"available"`
	Enabled   bool `json:"enabled"`
	// DisabledReason explains why Enabled is false when the operator did not
	// switch the feature off (e.g. the secrets encryption key is missing).
	DisabledReason      string `json:"disabled_reason,omitempty"`
	NodeID              string `json:"node_id,omitempty"`
	Connections         int64  `json:"connections"`
	ActiveConnections   int64  `json:"active_connections"`
	DegradedConnections int64  `json:"degraded_connections"`
}

// ServerFilter narrows ListServers. Zero values mean "no filter".
type ServerFilter struct {
	ConnectionID uint
	State        string // dashboard_state
	Origin       string
	Kind         string
	Published    *bool
	Search       string // case-insensitive substring over name, slug, description, listen path
	Page         int    // 1-based
	PageSize     int
	// Scopes are extra conditions from the API layer (the ?workspace_id=
	// filter of Enterprise Workspaces), applied to the server query.
	Scopes []func(*gorm.DB) *gorm.DB
}

// ServerList is one page of servers.
type ServerList struct {
	Servers  []models.MCPServerResponse `json:"servers"`
	Total    int64                      `json:"total"`
	Page     int                        `json:"page"`
	PageSize int                        `json:"page_size"`
}

// ServerPatch edits the Studio-owned presentation and governance fields of
// a server. Definition-derived fields cannot be edited here.
type ServerPatch struct {
	Name              *string   `json:"name"`
	NameOverridden    *bool     `json:"name_overridden"`
	Description       *string   `json:"description"`
	LongDescription   *string   `json:"long_description"`
	LogoURL           *string   `json:"logo_url"`
	Tags              *[]string `json:"tags"`
	PrivacyScore      *int      `json:"privacy_score"`
	ClearPrivacyScore bool      `json:"clear_privacy_score"`
	// AllowInternalHost sets the server's "Allow internal host" switch;
	// nil keeps it. Administrators only (checked by the API, w4e).
	AllowInternalHost *bool `json:"allow_internal_host,omitempty"`
	LockVersion       int   `json:"lock_version"`
}

// PinInput names one policy in a bundle by its Tyk policy id.
type PinInput struct {
	TykPolicyID string `json:"tyk_policy_id"`
	Role        string `json:"role"`
}

// PolicyFilter narrows ListPolicies.
type PolicyFilter struct {
	MCPOnly bool   // only policies whose access rights name an MCP proxy
	APIID   string // only policies granting this api id
	Search  string
}

// Paging bounds.
const (
	DefaultPageSize = 25
	MaxPageSize     = 200
)

// --- Registration (full mode) ---

// Consumer authentication shapes the registration wizard can produce.
const (
	ConsumerAuthToken   = "auth_token"
	ConsumerAuthOAuth21 = "oauth21"
	ConsumerAuthKeyless = "keyless"
)

// RegisterPrimitive is one REST operation exposed as an MCP tool by a
// REST-to-MCP proxy. Either OperationID or Method+Path names the source.
type RegisterPrimitive struct {
	OperationID string                 `json:"operation_id"`
	Method      string                 `json:"method"`
	Path        string                 `json:"path"`
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	Annotations map[string]interface{} `json:"annotations"`
}

// RegisterInput describes an MCP proxy to create on a Tyk Dashboard.
// UpstreamAuthToken is sent to the Dashboard and never persisted in Studio.
// On a Tyk Gateway connection it is part of the desired definition Studio
// keeps (encrypted) to reconcile the nodes.
type RegisterInput struct {
	ConnectionID    uint   `json:"connection_id"`
	Kind            string `json:"kind"` // remote | rest_to_mcp
	Name            string `json:"name"`
	ListenPath      string `json:"listen_path"`
	StripListenPath *bool  `json:"strip_listen_path"` // default true

	// Remote MCP server
	UpstreamURL            string   `json:"upstream_url"`
	UpstreamAuthHeaderName string   `json:"upstream_auth_header_name"`
	UpstreamAuthToken      string   `json:"upstream_auth_token"`
	AllowedTools           []string `json:"allowed_tools"`
	// AllowInternalHost is the wizard's "Allow internal host" switch,
	// stored on the server (AI Studio's tool discovery may then reach the
	// upstream's host on an internal address). Administrators only
	// (checked by the API); never taken from a submission (w4e).
	AllowInternalHost *bool `json:"allow_internal_host,omitempty"`
	// DiscoveredTools is what the wizard's tool discovery listed (the
	// upstream's tools/list). A remote proxy's definition names no tools
	// when every tool is allowed, so Studio keeps this list as the server's
	// known tools (MCPPrimitive.Discovered) for the server page and the key
	// access editor. With an allow-list only the allowed tools are kept, with
	// their descriptions. Administrators only; never taken from a submission.
	DiscoveredTools []mcpintrospect.Tool `json:"discovered_tools,omitempty"`

	// REST API to MCP
	SourceAPIID string              `json:"source_api_id"`
	Primitives  []RegisterPrimitive `json:"primitives"`

	// Consumer authentication
	ConsumerAuth         string   `json:"consumer_auth"` // auth_token | oauth21 | keyless
	AuthorizationServers []string `json:"authorization_servers"`
	ScopesSupported      []string `json:"scopes_supported"`
	// TokenAudience is the audience an OAuth 2.1 client's token must carry.
	// Empty means the proxy's endpoint URL. The protected resource that
	// Studio publishes (RFC 9728 resource, RFC 8707) is the endpoint URL,
	// whatever the audience. Tyk validates the token against the
	// authorization servers' JWKS (their RFC 8414 metadata); one that issues
	// opaque tokens is refused.
	TokenAudience string `json:"token_audience,omitempty"`
	// JWTPolicyID is an existing Tyk access policy that sessions of
	// validated OAuth 2.1 tokens get (X-Tyk-JWT defaultPolicies). Empty: AI
	// Studio creates and owns one that grants only this proxy, and deletes it
	// with the proxy. Administrators only (the API answers anyone else
	// 403); never taken from a submission.
	JWTPolicyID    string `json:"jwt_policy_id,omitempty"`
	ConfirmKeyless bool   `json:"confirm_keyless"`

	// Deployment target (segmented gateways)
	GatewayTags          []string `json:"gateway_tags"`
	ConfirmNoGatewayTags bool     `json:"confirm_no_gateway_tags"`

	// Studio presentation and governance
	Description      string   `json:"description"`
	LongDescription  string   `json:"long_description"`
	Tags             []string `json:"tags"`
	PrivacyScore     *int     `json:"privacy_score"`
	Publish          bool     `json:"publish"`
	ToolCatalogueIDs []uint   `json:"tool_catalogue_ids"`

	// UpstreamIdentity is how a remote proxy authenticates to its upstream
	// MCP server. Nil keeps the plain form: a static header when
	// UpstreamAuthToken is set, else none.
	UpstreamIdentity *UpstreamIdentityInput `json:"upstream_identity,omitempty"`
	// ToolOverrides rename or describe a remote server's tools (Tyk 5.17
	// x-tyk-mcp-server primitives with source.toolName); the connection must
	// support remote_tool_overrides.
	ToolOverrides []RemoteToolOverride `json:"tool_overrides,omitempty"`

	// GatewayOverrides is the wizard's "Advanced: x-tyk-api-gateway
	// overrides": a JSON merge-patch (RFC 7396) applied to the
	// x-tyk-api-gateway object Studio renders, for settings the wizard does
	// not model. It may not change what the wizard owns (identity, listen
	// path, consumer authentication settings, gateway tags, or where
	// requests go: under upstream only rateLimit, certificatePinning,
	// mutualTLS, tlsTransport, preserveHostHeader and preserveTrailingSlash
	// may be set). A Tyk Gateway
	// validates it in the dry run; a Dashboard validates it on create.
	GatewayOverrides json.RawMessage `json:"gateway_overrides,omitempty" swaggertype:"object"`

	// AcceptedUpstreamAudiences are the audiences of the upstream that the
	// administrator accepts: the names that the preview returned as
	// RegisterPreview.UpstreamAudiences. The server is not registered with
	// other names than those its token exchange needs. Administrators only
	// (the API answers anyone else 403); never taken from a submission.
	AcceptedUpstreamAudiences []string `json:"accepted_upstream_audiences,omitempty"`
}

// UpstreamIdentityInput chooses how the proxy authenticates to the
// upstream: none, static_header (UpstreamAuthHeaderName and
// UpstreamAuthToken) or token_exchange (TokenExchange; consumer
// authentication must be oauth21, whose token is the subject token).
type UpstreamIdentityInput struct {
	Mode          string              `json:"mode"`
	TokenExchange *TokenExchangeInput `json:"token_exchange,omitempty"`
}

// TokenExchangeInput is one token exchange provider
// (x-tyk-api-gateway ... securitySchemes.<oauth2>.tokenExchange.providers[]).
// Without Actor the upstream receives a token for the user
// (impersonation); with Actor, one naming the user and the agent
// (delegation, Tyk 5.17). GrantType jwt-bearer is RFC 7523 delegation at the
// identity provider, not Tyk's own upstream jwtBearer assertion.
//
// ClientSecret is write-only: sent to the Tyk Dashboard and never stored in
// AI Studio (a Tyk Gateway connection keeps it in the encrypted desired
// definition). env://, secrets://, vault:// and consul:// references are
// passed through for Tyk to resolve.
type TokenExchangeInput struct {
	ProviderName     string   `json:"provider_name"`
	TokenEndpoint    string   `json:"token_endpoint"`
	Issuers          []string `json:"issuers"`
	GrantType        string   `json:"grant_type"`         // token-exchange (default) | jwt-bearer
	ClientAuthMethod string   `json:"client_auth_method"` // client_secret_basic (default) | client_secret_post | private_key_jwt
	ClientID         string   `json:"client_id"`
	ClientSecret     string   `json:"client_secret"`
	CertID           string   `json:"cert_id"` // private_key_jwt
	Audience         string   `json:"audience"`
	Scopes           []string `json:"scopes"`
	Timeout          string   `json:"timeout"`
	// Actor turns impersonation into delegation (Tyk 5.17,
	// token_exchange_actor).
	Actor *ActorTokenInput `json:"actor,omitempty"`
}

// ActorTokenInput is the RFC 8693 actor token. Source client_credentials:
// the gateway fetches it (TokenEndpoint, ClientID, ClientSecret, Scopes);
// header: the caller sends it (HeaderName, default X-Actor-Token; Strip and
// Required default true); static: a fixed StaticToken (testing only).
// ClientSecret and StaticToken are write-only, like TokenExchangeInput's.
type ActorTokenInput struct {
	Source         string   `json:"source"`
	ActorTokenType string   `json:"actor_token_type"` // access_token (default) | jwt URN
	RequireMayAct  bool     `json:"require_may_act"`
	TokenEndpoint  string   `json:"token_endpoint"`
	ClientID       string   `json:"client_id"`
	ClientSecret   string   `json:"client_secret"`
	Scopes         []string `json:"scopes"`
	HeaderName     string   `json:"header_name"`
	Strip          *bool    `json:"strip,omitempty"`
	Required       *bool    `json:"required,omitempty"`
	StaticToken    string   `json:"static_token"`
}

// RemoteToolOverride exposes an upstream tool under a name and description
// of the administrator's choosing.
type RemoteToolOverride struct {
	ToolName    string `json:"tool_name"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// DiscoverToolsInput names a remote MCP server whose tools the registration
// wizard lists. UpstreamAuthToken is used for this one call and never stored.
type DiscoverToolsInput struct {
	UpstreamURL            string `json:"upstream_url"`
	UpstreamAuthHeaderName string `json:"upstream_auth_header_name"`
	UpstreamAuthToken      string `json:"upstream_auth_token"`
	// AllowInternalHost lets this call reach the upstream on an internal
	// address (its host only), as the server's "Allow internal host"
	// switch does. Administrators only (w4e).
	AllowInternalHost bool `json:"allow_internal_host"`
}

// DiscoverToolsResult is what the upstream server reported in tools/list.
type DiscoverToolsResult struct {
	// Endpoint is the URL Studio called: the upstream base plus /mcp, the
	// same path the Tyk Gateway will call.
	Endpoint string `json:"endpoint"`
	mcpintrospect.Result
}

// RegisterPreview is a dry-run result: the definition Studio would send
// (secrets masked), the Dashboard's expanded rendering when it returned one,
// and warnings the administrator should read before confirming.
type RegisterPreview struct {
	Definition  json.RawMessage `json:"definition"`
	Rendered    json.RawMessage `json:"rendered,omitempty"`
	Warnings    []string        `json:"warnings"`
	EndpointURL string          `json:"endpoint_url,omitempty"`
	// UpstreamAudiences are the audiences that the administrator has to
	// accept by name (AcceptedUpstreamAudiences) for this definition, as
	// Tyk checks the exchanged token once more: after it the proxy also
	// accepts tokens that were issued for them. Two limits come with it: a
	// client that has a token for the upstream can call the proxy with it,
	// and analytics do not name the calling agent. Set in a dry run only;
	// empty if there is nothing to accept. In a push they are those that
	// the proxy does not accept yet.
	UpstreamAudiences []string `json:"upstream_audiences,omitempty"`
	// ExchangesTokens: the definition has token exchange on, for any sign-in
	// method. For the check of a submission, not part of the API.
	ExchangesTokens bool `json:"-"`
	// DashboardValidated is true only on a Tyk Gateway connection, whose
	// nodes validate dry runs. Dashboard 5.14 persists dry runs instead of
	// validating them, so a Dashboard preview is Studio's own render and
	// checks, and the Dashboard validates on create or push.
	DashboardValidated bool `json:"dashboard_validated"`
}

// PushInput changes a server's definition on the Dashboard. Definition is
// the edited document. The push is read-modify-write: the difference between
// the definition Studio last loaded and Definition is applied to the live
// document, so fields Studio does not show or that changed on the Dashboard
// meanwhile are kept; where both changed a field, the edit wins. Masked
// values ("***") are restored from the live document before sending.
// ExpectedHash is the hash the editor loaded; a different live hash is a
// conflict.
type PushInput struct {
	Definition             json.RawMessage `json:"definition"`
	ExpectedHash           string          `json:"expected_hash"`
	ConfirmDashboardOrigin bool            `json:"confirm_dashboard_origin"`
	// AcceptedUpstreamAudiences are the names that the dry run returned as
	// RegisterPreview.UpstreamAudiences, for a push that turns token
	// exchange on or changes its audiences. Without them, or with others, a
	// push that needs an audience accepted is refused; audiences that token
	// exchange no longer asks for are withdrawn without a choice.
	// Administrators only (the API answers anyone else 403).
	AcceptedUpstreamAudiences []string `json:"accepted_upstream_audiences,omitempty"`
}

// SourceAPI is a Tyk OAS API that can back a REST-to-MCP proxy.
type SourceAPI struct {
	APIID      string `json:"api_id"`
	Name       string `json:"name"`
	ListenPath string `json:"listen_path"`
	Active     bool   `json:"active"`
}

// SourceOperation is one operation of a source API.
type SourceOperation struct {
	OperationID string `json:"operation_id"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Summary     string `json:"summary"`
}

// SourceAPIDocument is a Tyk OAS API's definition as the Tools import
// stores it: the OAS document with the vendor extension kept and every
// credential under x-tyk-api-gateway masked.
type SourceAPIDocument struct {
	APIID      string          `json:"api_id"`
	Name       string          `json:"name"`
	ListenPath string          `json:"listen_path"`
	Active     bool            `json:"active"`
	Definition json.RawMessage `json:"definition"`
}

// GatewayTagOption is one deployment target the wizard can offer.
type GatewayTagOption struct {
	Tag         string                `json:"tag"`
	Label       string                `json:"label,omitempty"`
	Description string                `json:"description,omitempty"`
	Sources     []string              `json:"sources"` // mdcb | known | proxies
	DataPlanes  []models.TykDataPlane `json:"data_planes"`
	// Verified is true when MDCB currently reports a data plane with this tag.
	Verified bool `json:"verified"`
}

// PolicyInput is the minimal policy creator's input. An access policy
// grants one MCP server; a consumption policy carries rate and quota limits.
type PolicyInput struct {
	Kind             string `json:"kind"` // access | consumption
	Name             string `json:"name"`
	ServerID         uint   `json:"server_id"`
	Rate             int64  `json:"rate"`
	Per              int64  `json:"per"`
	QuotaMax         int64  `json:"quota_max"`
	QuotaRenewalRate int64  `json:"quota_renewal_rate"`
	KeyExpiresIn     int64  `json:"key_expires_in"`
	// Pin adds the new policy to ServerID's bundle straight away.
	Pin bool `json:"pin"`
	// Present is, on update, the JSON keys the body held: an omitted name
	// or limit keeps the policy's current one. nil means all were sent.
	Present map[string]bool `json:"-"`
}

const (
	PolicyKindAccess      = "access"
	PolicyKindConsumption = "consumption"
)

// Service is the Tyk Dashboard MCP integration contract shared by both editions.
type Service interface {
	// MCP servers (discovery)
	ListServers(ctx context.Context, f ServerFilter) (*ServerList, error)
	GetServer(ctx context.Context, id uint) (*models.MCPServerResponse, error)
	UpdateServer(ctx context.Context, actor Actor, id uint, p ServerPatch) (*models.MCPServerResponse, error)
	// DeleteServer removes a record the Dashboard no longer has (missing) or
	// that never reached it (pending_platform), or, on a full connection,
	// deletes a Studio-registered proxy from the Dashboard. force revokes the
	// keys that would otherwise block the delete.
	DeleteServer(ctx context.Context, actor Actor, id uint, force bool) error

	// Registration (full mode)
	// RegisterServer creates an MCP proxy on the Dashboard from the wizard's
	// input. With dryRun the Dashboard only validates and the preview is
	// returned; otherwise the catalogued server is returned.
	RegisterServer(ctx context.Context, actor Actor, in RegisterInput, dryRun bool) (*RegisterPreview, *models.MCPServerResponse, error)
	// PushServer replaces a server's definition on the Dashboard after
	// checking the live hash and restoring masked secrets.
	PushServer(ctx context.Context, actor Actor, id uint, in PushInput, dryRun bool) (*RegisterPreview, *models.MCPServerResponse, error)
	// DiscoverUpstreamTools calls a remote MCP server's tools/list so the
	// wizard can offer its tools for the allow-list. Studio makes the call,
	// under the Tyk MCP outbound URL policy.
	DiscoverUpstreamTools(ctx context.Context, in DiscoverToolsInput) (*DiscoverToolsResult, error)
	ListSourceAPIs(ctx context.Context, connectionID uint, search string) ([]SourceAPI, error)
	ListSourceOperations(ctx context.Context, connectionID uint, apiID string) ([]SourceOperation, error)
	// GetSourceAPIDocument fetches one Tyk OAS API for the Tools import,
	// masking upstream credentials before it leaves the service.
	GetSourceAPIDocument(ctx context.Context, connectionID uint, apiID string) (*SourceAPIDocument, error)
	// GatewayTagOptions lists the deployment targets known for a connection:
	// MDCB-discovered, administrator-known and seen on synced proxies. Empty
	// means the control should not render.
	GatewayTagOptions(ctx context.Context, connectionID uint) ([]GatewayTagOption, error)
	// CreatePolicy creates a partitioned Studio-managed policy on the
	// Dashboard, caches it and optionally pins it.
	CreatePolicy(ctx context.Context, actor Actor, connectionID uint, in PolicyInput) (*models.TykPolicyResponse, error)
	// UpdatePolicy edits a Studio-managed policy (name and limits only).
	UpdatePolicy(ctx context.Context, actor Actor, connectionID uint, tykPolicyID string, in PolicyInput) (*models.TykPolicyResponse, error)

	// Community registration
	// SubmissionConnections lists the connections a portal user may submit an
	// MCP server to, with what each one knows about deployment targets.
	SubmissionConnections(ctx context.Context) ([]SubmissionConnection, error)
	// ValidateSubmissionInput checks a submission payload against its
	// connection without contacting the Dashboard.
	ValidateSubmissionInput(ctx context.Context, in RegisterInput) error
	// RegisterFromSubmission is phase one of an approval: on a full-mode
	// connection it creates the proxy (idempotently: an existing catalogue
	// row for the submission, or a proxy on the same listen path, is adopted);
	// otherwise it records a pending_platform server and emits the handoff.
	RegisterFromSubmission(ctx context.Context, actor Actor, reg SubmissionRegistration) (*models.MCPServerResponse, error)
	// HandoffPackage renders what the platform team needs for a
	// pending_platform server. Secrets are included only for an actor who may
	// execute, and the download is audited.
	HandoffPackage(ctx context.Context, actor Actor, serverID uint, includeSecrets bool) (*HandoffPackage, error)
	// LinkServer joins a pending_platform server to the proxy the platform
	// team created (imported by sync under tykAPIID).
	LinkServer(ctx context.Context, actor Actor, pendingID uint, tykAPIID string) (*models.MCPServerResponse, error)
	PublishServer(ctx context.Context, actor Actor, id uint) (*models.MCPServerResponse, error)
	UnpublishServer(ctx context.Context, actor Actor, id uint) (*models.MCPServerResponse, error)
	// SetServerCatalogues replaces the tool catalogues the server belongs to;
	// teams see it through the catalogues they are granted.
	SetServerCatalogues(ctx context.Context, actor Actor, id uint, catalogueIDs []uint) (*models.MCPServerResponse, error)
	SetServerBundle(ctx context.Context, actor Actor, id uint, pins []PinInput) (*models.MCPServerResponse, error)
	// SetServerKeyAccess sets what keys minted on a Tyk Gateway connection
	// grant for the server (tool allow-list, rate limit, quota). Gateway
	// connections carry no policies; live keys are rewritten to match.
	SetServerKeyAccess(ctx context.Context, actor Actor, id uint, access models.MCPKeyAccess) (*models.MCPServerResponse, error)

	// Policies and sync
	ListPolicies(ctx context.Context, connectionID uint, f PolicyFilter) ([]models.TykPolicyResponse, error)
	ListSyncRuns(ctx context.Context, connectionID uint, limit int) ([]models.MCPSyncRun, error)
	// RunSync performs a discovery sync of one connection on this node and
	// returns the run record.
	RunSync(ctx context.Context, actor Actor, connectionID uint) (*models.MCPSyncRun, error)

	// Connections
	ListConnections(ctx context.Context) ([]models.TykConnectionResponse, error)
	GetConnection(ctx context.Context, id uint) (*models.TykConnectionResponse, error)
	CreateConnection(ctx context.Context, actor Actor, in ConnectionInput) (*models.TykConnectionResponse, error)
	UpdateConnection(ctx context.Context, actor Actor, id uint, p ConnectionPatch) (*models.TykConnectionResponse, error)
	// DeleteConnection refuses while live credentials exist unless force is set,
	// in which case every key is revoked first. It returns the policies AI
	// Studio made at Tyk for the connection that it could not delete there.
	DeleteConnection(ctx context.Context, actor Actor, id uint, force bool) ([]LeftoverPolicy, error)
	// ActivateConnection probes the Dashboard and, when it is reachable, makes
	// the connection usable.
	ActivateConnection(ctx context.Context, actor Actor, id uint) (*models.TykConnectionResponse, error)
	DisableConnection(ctx context.Context, actor Actor, id uint, reason string) (*models.TykConnectionResponse, error)
	// ProbeConnection re-runs the capability probe on a stored connection.
	ProbeConnection(ctx context.Context, actor Actor, id uint) (*ProbeResult, error)
	// ProbeInput runs the capability probe against unsaved form values so an
	// administrator can test before saving. Nothing is persisted.
	ProbeInput(ctx context.Context, in ConnectionInput) (*ProbeResult, error)
	// TriggerSync asks for the next sync to run as soon as a node polls.
	TriggerSync(ctx context.Context, actor Actor, id uint) error
	// ListGatewayNodes lists the nodes of a Tyk Gateway connection and
	// whether each holds the MCP proxies Studio owns.
	ListGatewayNodes(ctx context.Context, connectionID uint) ([]models.TykGatewayNodeResponse, error)

	// Apps
	// SyncAppGrants reconciles the access-grant ledger of an App with its
	// bound MCP servers and its credential state. Called by the App service
	// after binding changes, activation, deactivation and deletion.
	SyncAppGrants(ctx context.Context, appID uint) error
	// AppMCPSummary describes, for the portal App page, the servers an App
	// reaches and (in later milestones) its minted credentials.
	AppMCPSummary(ctx context.Context, appID uint) (*AppMCPSummary, error)
	// SetAppAggregator turns the App's Tyk MCP aggregator on a connection
	// on (create, or re-push with the App's current servers) or off
	// (remove). The App's keys on the connection are updated to match. The
	// caller has checked ownership.
	SetAppAggregator(ctx context.Context, actor Actor, appID, connectionID uint, enabled bool) (*AppAggregatorView, error)

	// Credentials (broker)
	// MintCredential mints a Tyk key for an App on one connection and
	// returns the plaintext exactly once. The caller has checked ownership.
	MintCredential(ctx context.Context, actor Actor, in MintInput) (*MintedCredential, error)
	ListCredentials(ctx context.Context, f CredentialFilter) (*CredentialList, error)
	GetCredential(ctx context.Context, id string) (*models.MCPCredentialResponse, error)
	RotateCredential(ctx context.Context, actor Actor, id string) (*MintedCredential, error)
	SuspendCredential(ctx context.Context, actor Actor, id string, reason string) (*models.MCPCredentialResponse, error)
	ResumeCredential(ctx context.Context, actor Actor, id string) (*models.MCPCredentialResponse, error)
	RevokeCredential(ctx context.Context, actor Actor, id string, reason string) (*models.MCPCredentialResponse, error)
	// CloseCredential marks a credential revoked whose stored key id cannot be
	// decrypted, without asking Tyk: actor confirms that the key was deleted
	// there. Any other credential is ErrInvalidState.
	CloseCredential(ctx context.Context, actor Actor, id string, reason string) (*models.MCPCredentialResponse, error)
	// ApplyDrift applies a pending widening change.
	ApplyDrift(ctx context.Context, actor Actor, id string) (*models.MCPCredentialResponse, error)
	AccessReport(ctx context.Context, f ReportFilter) ([]AccessReportRow, error)

	// Analytics ingest (Tyk Pump delivers the Gateway's analytics records)
	// AuthenticateIngest resolves an ingest token to its connection, in
	// constant time against the stored hash. A missing, unknown or revoked
	// token, or one whose connection is disabled, is ErrIngestUnauthorized.
	AuthenticateIngest(ctx context.Context, token string) (connectionID uint, err error)
	// IngestAnalytics records the MCP calls in a batch for an authenticated
	// connection. Records are resolved against that connection's servers
	// only, so a token can never write rows for another connection.
	IngestAnalytics(ctx context.Context, connectionID uint, records []TykAnalyticsRecord) (*IngestResult, error)
	// RotateIngestToken generates a connection's ingest token, replacing any
	// previous one, and returns the plaintext exactly once.
	RotateIngestToken(ctx context.Context, actor Actor, connectionID uint) (*RotatedIngestToken, error)
	// RevokeIngestToken removes a connection's ingest token.
	RevokeIngestToken(ctx context.Context, actor Actor, connectionID uint) (*IngestStatus, error)
	// GetIngestStatus reports what a connection's ingest has seen.
	GetIngestStatus(ctx context.Context, connectionID uint) (*IngestStatus, error)

	// Lifecycle
	Status() Status
	Stop()
}
