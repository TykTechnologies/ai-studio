package models

import (
	"encoding/json"
	"strings"
)

// Upstream identity modes: how a Tyk MCP proxy authenticates to the MCP
// server behind it.
const (
	// MCPUpstreamNone: the proxy sends no credential of its own.
	MCPUpstreamNone = "none"
	// MCPUpstreamStaticHeader: a fixed header (transformRequestHeaders).
	MCPUpstreamStaticHeader = "static_header"
	// MCPUpstreamTokenExchange: the gateway exchanges the caller's OAuth
	// token at an identity provider (RFC 8693, or RFC 7523 jwt-bearer) and
	// sends the result upstream. Without an actor token the upstream sees
	// the user (impersonation); with one it sees the user and the agent
	// (delegation).
	MCPUpstreamTokenExchange = "token_exchange"
)

// Token exchange grant types (X-Tyk-OAuth2-Provider.grantType).
const (
	MCPGrantTokenExchange = "token-exchange"
	MCPGrantJWTBearer     = "jwt-bearer"
)

// Actor token sources (X-Tyk-OAuth2-ActorToken.source, Tyk 5.17).
const (
	MCPActorSourceClientCredentials = "client_credentials"
	MCPActorSourceHeader            = "header"
	MCPActorSourceStatic            = "static"
)

// Actor token types (RFC 8693 token-type URNs).
const (
	MCPActorTokenTypeAccessToken = "urn:ietf:params:oauth:token-type:access_token"
	MCPActorTokenTypeJWT         = "urn:ietf:params:oauth:token-type:jwt"
)

// MCPUpstreamIdentity is how the proxy identifies itself (and its caller)
// to the upstream MCP server, parsed from the definition for display. It
// never holds a credential: client secrets, static tokens and header values
// stay on the Dashboard (or, for a Tyk Gateway connection, in the encrypted
// desired definition).
type MCPUpstreamIdentity struct {
	Mode string `json:"mode"`
	// HeaderName is the static header's name (static_header).
	HeaderName string `json:"header_name,omitempty"`
	// Scheme is the security scheme carrying the token exchange.
	Scheme    string                     `json:"scheme,omitempty"`
	Providers []MCPTokenExchangeProvider `json:"providers,omitempty"`
}

// MCPTokenExchangeProvider is one token exchange provider, secret-free.
type MCPTokenExchangeProvider struct {
	Name             string   `json:"name"`
	TokenEndpoint    string   `json:"token_endpoint,omitempty"`
	Issuers          []string `json:"issuers,omitempty"`
	GrantType        string   `json:"grant_type"`
	ClientAuthMethod string   `json:"client_auth_method,omitempty"`
	ClientID         string   `json:"client_id,omitempty"`
	Audience         string   `json:"audience,omitempty"`
	Scopes           []string `json:"scopes,omitempty"`
	Timeout          string   `json:"timeout,omitempty"`
	// Delegation is set when an actor token is configured: the upstream
	// receives a token naming both the user and the agent.
	Delegation bool           `json:"delegation"`
	Actor      *MCPActorToken `json:"actor,omitempty"`
}

// MCPActorToken describes the actor token, secret-free.
type MCPActorToken struct {
	Source         string `json:"source"`
	ActorTokenType string `json:"actor_token_type,omitempty"`
	RequireMayAct  bool   `json:"require_may_act"`
	// client_credentials
	TokenEndpoint string   `json:"token_endpoint,omitempty"`
	ClientID      string   `json:"client_id,omitempty"`
	Scopes        []string `json:"scopes,omitempty"`
	// header
	HeaderName string `json:"header_name,omitempty"`
	Strip      *bool  `json:"strip,omitempty"`
	Required   *bool  `json:"required,omitempty"`
}

// UpstreamIdentity decodes the upstream identity; nil when none was parsed
// (or it has no mode).
func (m *MCPServer) UpstreamIdentity() *MCPUpstreamIdentity {
	if strings.TrimSpace(m.UpstreamIdentityJSON) == "" {
		return nil
	}
	var out MCPUpstreamIdentity
	if json.Unmarshal([]byte(m.UpstreamIdentityJSON), &out) != nil || out.Mode == "" {
		return nil
	}
	return &out
}

// SetUpstreamIdentity encodes the upstream identity; nil or one without a
// mode clears it.
func (m *MCPServer) SetUpstreamIdentity(u *MCPUpstreamIdentity) {
	if u == nil || u.Mode == "" {
		m.UpstreamIdentityJSON = ""
		return
	}
	b, _ := json.Marshal(u)
	m.UpstreamIdentityJSON = string(b)
}
