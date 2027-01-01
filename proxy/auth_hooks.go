package proxy

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

// AuthHooks provides extension points in the authentication lifecycle.
// These hooks are for LLM proxy requests, NOT for OAuth/MCP flows; the one
// exception is a coding agent's sign-in token (znqr.33) or a WAG's token
// (TAS-154) on a Microgateway's LLM route, which runs PostAuth (see there).
// All hooks are optional (nil checks are performed before calling).
type AuthHooks struct {
	// PreAuth runs BEFORE credential extraction and validation.
	// Only called for non-OAuth requests (LLM proxy requests).
	// Has NO access to authenticated user/app data.
	// Return true to block the request.
	PreAuth func(w http.ResponseWriter, r *http.Request) bool

	// CustomAuth lets auth plugins authenticate a request in place of app
	// keys. It is called with the endpoint the request addresses (an LLM,
	// datasource, tool, router or plugin endpoint) and the credential the
	// request presented, for every request that is not a Studio OAuth access
	// token.
	//
	// An endpoint with auth plugins attached is authenticated by them alone:
	// the hook answers AuthAccepted or AuthRejected, and app keys are not
	// tried. An endpoint without any gets AuthNotHandled, and app keys apply
	// as usual. An error means the plugins could not be asked (none could be
	// loaded, say); the request is refused with a 503.
	CustomAuth func(r *http.Request, target AuthTarget, credential, credType string) (AuthResult, error)

	// TokenAuth runs native token auth (TAS-51) for the endpoint a request
	// addresses, before CustomAuth and app keys, with the request's
	// Authorization value; it never reads the body. An endpoint without
	// token auth answers TokenAuthOff. Only the Microgateway sets it; where
	// it is nil, an endpoint with token auth on is refused with a 503
	// (services.TokenAuthEndpoints).
	TokenAuth func(r *http.Request, target AuthTarget, authorization string) TokenAuthResult

	// PostAuth runs AFTER successful authentication (standard or custom).
	// It is called for LLM proxy requests authenticated by an app key or
	// an auth plugin and, on a Microgateway, by a coding agent's sign-in
	// token (an OAuth token, znqr.33). For a sign-in token the request's
	// context also carries "user", "oauthClient" and "scope", and its
	// AuthIdentity is authidentity.MethodOAuth with the token's agent type and
	// policy. A WAG's token (TAS-154) is the same without "user", agent type
	// and policy. Not called for tool (MCP) requests.
	// The AuthIdentity has the request's Agent and agent type
	// (ResolveAgent). The project of an App key, the assurance an Agent
	// needs, its own grants and the user's entitlements are checked after it.
	// Like PreAuth, it runs before the request's place in a coding agent's
	// session (agentident.CallFrom) is on the context, on the inner hop of
	// the /ai/ loopback too.
	// Receives the authenticated app ID.
	// Return true to block the request.
	PostAuth func(w http.ResponseWriter, r *http.Request, appID uint) bool

	// AuthPluginsAttached reports whether the endpoint has auth plugins
	// attached. An endpoint with any is authenticated by them alone
	// (CustomAuth), so a sign-in token, which they never see, is refused
	// there (znqr.33). Only the Microgateway sets it; where CustomAuth is
	// set and it is not, sign-in tokens are refused on every endpoint.
	AuthPluginsAttached func(target AuthTarget) (bool, error)

	// ResolveAgent resolves the Agent of an authenticated request (TAS-84
	// znqr.12): it records agent_id and agent_type on id, or returns the
	// refusal to answer with (an *authidentity.Error; any other error is a
	// 503). It runs on every way in, once the App and the identity are on the
	// request. Where PostAuth runs, it runs twice: before it, on a copy of the
	// identity, and once the project is on the request. Only the Microgateway
	// sets it: its agent registry comes with the snapshot.
	ResolveAgent func(r *http.Request, id *AuthIdentity) error

	// OAuthClientAgent returns the Agent App a client of Studio's OAuth
	// server is bound to (an oauth_client binding), and whether it has one.
	// An ID-JAG access token (contract R5) is valid only for that App. Only
	// the Microgateway sets it, from its agent registry; where it is nil,
	// ID-JAG tokens are refused.
	OAuthClientAgent func(clientID string) (appID uint, ok bool)

	// TokenClientApp returns the App a token issuer's client is bound to. ok
	// is false when it has no binding or its App is switched off; an error
	// means the gateway cannot tell now, which is a retryable 503. An access
	// token issued for a Workload Authorization Grant (TAS-154) is valid only
	// for that App. Only the Microgateway sets it, from its token binding
	// table; where it is nil, those tokens are refused.
	TokenClientApp func(issuerID uint, tenantID, clientID string) (appID uint, ok bool, err error)

	// AgentApp reports whether the App is an agent's, for a gateway whose
	// Apps carry no kind: a sign-in token is refused on an agent's App
	// (models.SignInAppRefusal; zcgh). Only the Microgateway sets it, from
	// its agent registry; where it is nil, the App's own kind answers.
	AgentApp func(appID uint) bool

	// AgentMatcher returns the current matcher of coding agents, with the
	// custom agent types of the catalog. It runs on every request. Only the
	// Microgateway sets it: its custom types come with the snapshot. Where
	// it is nil, the built-in agents are detected.
	AgentMatcher func() *agentident.Matcher

	// OnBehalfOfHint is what happens to an on-behalf-of hint
	// (X-Tyk-User-Id, contract rule R9) the caller may not give. Only the
	// Microgateway sets it; where it is empty, hints are left to agent
	// tracing and never reach the identity.
	OnBehalfOfHint authidentity.HintMode

	// IdentityDenied is told of a request refused by an assurance or
	// delegation depth requirement or for its on-behalf-of hint, and of one
	// served without that hint (Denial.Ignored; contract section 9), for
	// the audit trail, after it was decided and before it is answered. It
	// must not block and cannot change the outcome.
	IdentityDenied func(identityaudit.Denial)

	// ReportedRepository calls use with the repository that was reported for a
	// session, for the span of a call that does not name one (TAS-114). It must
	// not block: it can call use later, from another goroutine, or never. Only
	// the Microgateway sets it.
	ReportedRepository func(session models.SessionKey, use func(vcsref.Reference))
}

// Kinds of endpoint an auth plugin can be attached to (AuthTarget.Kind).
const (
	AuthTargetLLM            = "llm"
	AuthTargetDatasource     = "datasource"
	AuthTargetTool           = "tool"
	AuthTargetModelRouter    = "model_router"
	AuthTargetSemanticRouter = "semantic_router"
	AuthTargetPlugin         = "plugin" // a custom_endpoint plugin's /plugins/{slug}/ routes
)

// AuthTarget is the endpoint a request addresses, resolved from its path.
type AuthTarget struct {
	Kind string // AuthTarget*
	ID   uint
	Slug string
}

// Credential types passed to CustomAuth.
const (
	CredTypeBearer = "bearer"  // Authorization: Bearer ...
	CredTypeAPIKey = "api_key" // a vendor key header, x-api-key, a bare Authorization value or ?apiKey=
)

// AuthOutcome is what the auth plugins decided.
type AuthOutcome int

const (
	// AuthNotHandled: the endpoint has no auth plugins; app keys apply.
	AuthNotHandled AuthOutcome = iota
	// AuthAccepted: a plugin authenticated the request as AuthResult.AppID.
	AuthAccepted
	// AuthRejected: the endpoint's plugins all refused the credential.
	AuthRejected
)

// AuthResult is the outcome of CustomAuth.
type AuthResult struct {
	Outcome AuthOutcome
	AppID   uint
	// Subject is who the call is for, when the credential says (the auth
	// response's user id: a delegated token's sub, say). For audit only.
	Subject string
	// SubjectPrincipal and Actor are the subject and acting agent the
	// plugin returned as typed values, with the verification it claims.
	// The identity keeps "verified" only when the plugin was given a
	// credential to validate (authidentity.FromPlugin); a typed subject
	// takes precedence over Subject.
	SubjectPrincipal *authidentity.Principal
	Actor            *authidentity.Principal
	// Claims the plugin returned alongside, for audit and post-auth plugins.
	Claims     map[string]string
	PluginID   uint
	PluginName string
	// Reason is why the plugins refused, for the log. It is not sent to the
	// caller.
	Reason string
}
