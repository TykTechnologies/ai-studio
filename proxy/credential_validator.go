package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/pkg/warnlimit"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/rs/zerolog/log"
)

type CredentialExtractor func(r *http.Request) (string, error)

type PostAuthCallback func(w http.ResponseWriter, r *http.Request, appID uint) bool

type CredentialValidator struct {
	service    services.ServiceInterface
	p          *Proxy
	validators map[string]CredentialExtractor
	authHooks  *AuthHooks // Hooks for authentication lifecycle

	// signInTokensOnLLMRoutes serves sign-in tokens (scope llm, with a
	// sign-in binding; znqr.32) and WAG tokens (TAS-154) on LLM routes
	// (Config.SignInTokensOnLLMRoutes). Only the Microgateway sets it
	// (znqr.33).
	signInTokensOnLLMRoutes bool
}

func NewCredentialValidator(service services.ServiceInterface, proxy *Proxy) *CredentialValidator {
	return &CredentialValidator{
		service:    service,
		p:          proxy,
		validators: make(map[string]CredentialExtractor),
	}
}

// SetAuthHooks sets authentication lifecycle hooks
func (cv *CredentialValidator) SetAuthHooks(hooks *AuthHooks) {
	cv.authHooks = hooks
}

// SetPostAuthCallback is deprecated, use SetAuthHooks instead
// Kept for backward compatibility
func (cv *CredentialValidator) SetPostAuthCallback(callback PostAuthCallback) {
	cv.authHooks = &AuthHooks{
		PostAuth: callback,
	}
}

func (cv *CredentialValidator) RegisterValidator(vendor string, validator CredentialExtractor) {
	cv.validators[strings.ToLower(vendor)] = validator
}

// toolSlugFromPath returns the slug named by a /tools/{slug}/... path, or "" when
// the path is not a tool path. It covers the REST endpoint and all three MCP
// transports (/mcp, /mcp/sse, /mcp/message) alike.
//
// The middleware wraps the router, so mux route vars are not populated yet and
// the path has to be split by hand. fixDoubleSlash runs ahead of auth, so
// "//tools/x" cannot dodge this.
func toolSlugFromPath(path string) string {
	pathParts := strings.Split(path, "/")
	if len(pathParts) >= 3 && pathParts[1] == "tools" {
		return pathParts[2]
	}
	return ""
}

// mcpToolSlugFromPath returns the tool slug of an MCP transport path
// (/tools/{slug}/mcp, /tools/{slug}/mcp/sse, /tools/{slug}/mcp/message),
// or "" for any other path, the REST tool route /tools/{slug} included.
func mcpToolSlugFromPath(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) < 4 || parts[1] != "tools" || parts[2] == "" || parts[3] != "mcp" {
		return ""
	}
	switch rest := parts[4:]; {
	case len(rest) == 0,
		len(rest) == 1 && (rest[0] == "sse" || rest[0] == "message"):
		return parts[2]
	}
	return ""
}

// appHasTool reports whether the app is entitled to the tool.
func appHasTool(app *models.App, toolID uint) bool {
	if app == nil {
		return false
	}
	for _, t := range app.Tools {
		if t.ID == toolID {
			return true
		}
	}
	return false
}

// authorizeToolAccess resolves the tool named by a tool path and checks the app
// is entitled to it, returning a context carrying the tool for the handlers.
//
// This is the single implementation of the tool ACL. Every authentication branch
// calls it, because the branches had drifted: the OAuth branch performed no check
// at all, which let any valid token reach any tool's MCP server.
//
// Failures answer 401 "invalid credential" whether the tool is missing or merely
// not granted - the caller must not learn which.
func (cv *CredentialValidator) authorizeToolAccess(w http.ResponseWriter, r *http.Request, app *models.App, toolSlug string) (context.Context, bool) {
	tool, err := cv.service.GetToolBySlug(toolSlug)
	if err != nil {
		respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
		return nil, false
	}

	if !appHasTool(app, tool.ID) {
		log.Debug().Ctx(r.Context()).
			Uint("app_id", app.GetID()).
			Uint("tool_id", tool.ID).
			Str("tool_slug", toolSlug).
			Msg("Tool authorization denied: app is not entitled to this tool")
		respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
		return nil, false
	}

	ctx := context.WithValue(r.Context(), "tool", tool)
	ctx = context.WithValue(ctx, "toolSlug", toolSlug)
	return ctx, true
}

// Kinds of resource a request path can name, besides a tool.
const (
	targetLLM        = "llm"        // /llm/{rest|stream|call}/{slug}/...
	targetDatasource = "datasource" // /datasource/{slug}[/...]
	targetRoute      = "route"      // /ai/{slug}/... and /anthropic/{slug}/... (the unified /v1 rewrites to /ai/ before auth)
)

// gatewayTarget is the LLM, datasource or bridge route a request path names.
// A zero value means the path names none of them (tool paths, /v1/models, and
// paths the router does not serve), and there is nothing to authorise here.
type gatewayTarget struct {
	kind string
	slug string
}

// targetFromPath splits the path by hand for the same reason toolSlugFromPath
// does: the middleware wraps the router. It parses exactly as the API-key branch
// always has, so both see the same slug. A recognised prefix with no slug keeps
// its kind with an empty slug, which resolves to nothing and is refused.
func targetFromPath(path string) gatewayTarget {
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return gatewayTarget{}
	}
	var t gatewayTarget
	switch parts[1] {
	case "llm":
		t.kind = targetLLM
		if len(parts) > 3 {
			t.slug = parts[3]
		} else if len(parts) > 2 {
			t.slug = parts[2]
		}
	case "datasource":
		t.kind = targetDatasource
	case "ai", "anthropic":
		t.kind = targetRoute
	default:
		return gatewayTarget{}
	}
	if t.kind != targetLLM && len(parts) > 2 {
		t.slug = parts[2]
	}
	return t
}

// isLLMRoute reports whether t is an LLM or a bridge route (/llm/, /ai/,
// /anthropic/ and so the unified /v1): the routes a sign-in token is served
// on. A datasource is not one.
func isLLMRoute(t gatewayTarget) bool {
	return t.kind == targetLLM || t.kind == targetRoute
}

// isLLMRequest reports whether r is for an LLM route (isLLMRoute), the
// unified ingress's model list (GET {base}/models), which lists the
// authenticated App's LLMs, or a sign-in client's own path (signInIngress,
// which answers there only with the App's models or a routing refusal):
// what a sign-in token is served on.
func (cv *CredentialValidator) isLLMRequest(r *http.Request) bool {
	if isLLMRoute(targetFromPath(r.URL.Path)) {
		return true
	}
	if isSignInIngressPath(r.URL.Path) {
		return true
	}
	if r.Method != http.MethodGet || cv.p == nil {
		return false
	}
	base := cv.p.config.unifiedRouterBasePath()
	return base != "" && r.URL.Path == base+"/models"
}

// refuseOnAuthPluginEndpoint refuses a sign-in token, or a WAG's, on an
// endpoint with auth plugins (AuthHooks.AuthPluginsAttached), which
// authenticate it alone and never see the token, and reports whether it
// answered the request.
// Fail closed: with CustomAuth but no way to ask, every endpoint refuses;
// a lookup that fails is a 503.
func (cv *CredentialValidator) refuseOnAuthPluginEndpoint(w http.ResponseWriter, r *http.Request) bool {
	if cv.authHooks == nil || cv.authHooks.CustomAuth == nil {
		return false
	}
	target, ok := cv.authTarget(r)
	if !ok {
		return false // nothing to attach plugins to (the unified model list)
	}
	attached, err := cv.pluginsAuthenticate(target)
	if err != nil {
		log.Warn().Ctx(r.Context()).Err(err).Str("target_kind", target.Kind).Str("target_slug", target.Slug).
			Msg("Auth plugins of the endpoint could not be read; refusing the access token")
		respondWithError(w, http.StatusServiceUnavailable, "authentication is unavailable, retry shortly", nil, false)
		return true
	}
	if attached {
		log.Debug().Ctx(r.Context()).Str("target_kind", target.Kind).Str("target_slug", target.Slug).
			Msg("Access token refused: the endpoint is authenticated by its auth plugins")
		respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
		return true
	}
	return false
}

// pluginsAuthenticate reports whether auth plugins alone authenticate target.
// Fail closed: with CustomAuth but no way to ask, they do on every endpoint.
func (cv *CredentialValidator) pluginsAuthenticate(target AuthTarget) (bool, error) {
	if cv.authHooks == nil || cv.authHooks.CustomAuth == nil {
		return false, nil
	}
	if cv.authHooks.AuthPluginsAttached == nil {
		return true, nil
	}
	return cv.authHooks.AuthPluginsAttached(target)
}

// refusesSignInTokens reports whether target's endpoint refuses every sign-in
// token, whoever's it is: auth plugins authenticate it, or token auth does and
// it takes no App keys. r carries a sign-in token. An error means it could not
// be read; such an endpoint answers 503.
func (cv *CredentialValidator) refusesSignInTokens(r *http.Request, target AuthTarget) (bool, error) {
	if refused, err := cv.pluginsAuthenticate(target); refused || err != nil {
		return refused, err
	}
	if cv.authHooks == nil || cv.authHooks.TokenAuth == nil {
		return false, nil
	}
	switch res := cv.authHooks.TokenAuth(r, target, r.Header.Get("Authorization")); res.Outcome {
	case TokenAuthOff, TokenAuthAppKeys:
		return false, nil
	case TokenAuthUnavailable:
		return false, fmt.Errorf("token auth unavailable: %w", res.Err)
	}
	return true, nil
}

// appHoldsLLM reports whether the app was granted the LLM directly.
func appHoldsLLM(app *models.App, llmID uint) bool {
	if app == nil {
		return false
	}
	for _, l := range app.LLMs {
		if l.ID == llmID {
			return true
		}
	}
	return false
}

// appHoldsDatasource reports whether the app was granted the datasource.
func appHoldsDatasource(app *models.App, dsID uint) bool {
	if app == nil {
		return false
	}
	for _, d := range app.Datasources {
		if d.ID == dsID {
			return true
		}
	}
	return false
}

// targetAllowed is the single implementation of the LLM, datasource and route
// ACL, as authorizeToolAccess is for tools. The API-key branch used to be the
// only one that applied it: the bearer app-secret, custom-auth and
// plugin-authenticated branches authenticated the caller and then let it name
// any LLM or datasource on the gateway.
//
//   - An LLM path passes when the app holds the LLM, inherits it through a
//     router it holds (routerGrantsAccess), or inherits it as a failover rung
//     of an LLM it holds or reached through a router (failoverGrantsAccess).
//     Both inheritances trust the loopback marker only with this process's
//     token.
//   - A route (/ai/, /anthropic/, and so the unified /v1) passes when the app
//     holds the LLM it names. The outer hop always names the primary, so
//     failover inheritance is not needed there; Bedrock is served from this
//     hop directly, so this is its only check. A route that names a router
//     rather than an LLM passes here: the router grant is checked where the
//     router is resolved (resolveRoute), and the LLM it picks is checked on
//     the inner hop (or, for Bedrock, is one the router can reach).
//   - A datasource passes when the app holds it.
//
// Unknown slugs are refused. A path that names none of these passes: tools
// have their own ACL, and anything else is for the router to serve or 404.
func (cv *CredentialValidator) targetAllowed(r *http.Request, app *models.App, t gatewayTarget) bool {
	return cv.targetAllowedTo(r, appHolder{app}, t)
}

// targetAllowedTo is targetAllowed for any holder of grants: an App, or
// the user an agent acts for (entitledHolder, the delegation policy), so
// both follow the same rules.
func (cv *CredentialValidator) targetAllowedTo(r *http.Request, h grantHolder, t gatewayTarget) bool {
	switch t.kind {
	case "":
		return true
	case targetLLM:
		llm, ok := cv.p.GetLLM(t.slug)
		if !ok {
			return false
		}
		return cv.p.allowedLLM(r, h, llm) || cv.p.failoverGrants(r, h, llm)
	case targetRoute:
		llm, ok := cv.p.GetLLM(t.slug)
		if !ok {
			_, isRouter := cv.p.lookupRouter(t.slug)
			return isRouter
		}
		return h.holdsLLM(llm.ID)
	case targetDatasource:
		ds, ok := cv.p.GetDatasource(t.slug)
		if !ok {
			return false
		}
		return h.holdsDatasource(ds.ID)
	}
	return false
}

// authorizeTarget applies targetAllowed to the request path for an app that has
// already been authenticated, answering 403 when the app may not use what the
// path names. Every authenticated branch other than the API-key one (which goes
// through CheckAPICredential) calls it before the post-auth hook and next.
//
// Unknown and ungranted get the same status and the same words - the wording
// the /ai/ translator already used for an unknown vendor - so a caller cannot
// use the difference to list the slugs configured on the gateway.
func (cv *CredentialValidator) authorizeTarget(w http.ResponseWriter, r *http.Request, app *models.App) bool {
	t := targetFromPath(r.URL.Path)
	if cv.targetAllowed(r, app, t) {
		return true
	}
	log.Debug().Ctx(r.Context()).
		Uint("app_id", app.GetID()).
		Str("target_kind", t.kind).
		Str("target_slug", t.slug).
		Msg("Authorization denied: app is not granted the requested resource")
	respondWithError(w, http.StatusForbidden, targetDeniedMessage(t), nil, false)
	return false
}

// targetDeniedMessage is the 403 message for an app that is not granted t.
func targetDeniedMessage(t gatewayTarget) string {
	noun := map[string]string{targetLLM: "LLM", targetRoute: "vendor", targetDatasource: "datasource"}[t.kind]
	return fmt.Sprintf("%s '%s' not found or not supported by your access rights", noun, t.slug)
}

// credentialCheckRetryAfter is the Retry-After, in seconds, on a 503 for a
// credential that could not be checked.
const credentialCheckRetryAfter = "5"

// credentialCheckWarnings limits the warning of that 503: while the check
// cannot run, every request and retry would log one.
var credentialCheckWarnings = &warnlimit.Limiter{}

// respondCredentialCheckUnavailable answers a request whose credential could
// not be checked (services.ErrCredentialCheckUnavailable) with a retryable 503
// in the OpenAI error shape, like the gateway's overload refusal. A 401 here
// would tell the client its key is wrong; SDKs do not retry those.
func respondCredentialCheckUnavailable(w http.ResponseWriter, err error) {
	if !errors.Is(err, services.ErrTokenUserUnavailable) && credentialCheckWarnings.Allow("unavailable") {
		log.Warn().Err(err).Msg("Credential could not be checked; answering 503")
	}
	WriteCredentialCheckUnavailable(w)
}

// WriteCredentialCheckUnavailable writes that 503 without logging it, for the
// Microgateway's plugin endpoints, which answer the same.
func WriteCredentialCheckUnavailable(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", credentialCheckRetryAfter)
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"error": map[string]string{
			"message": "The gateway cannot check credentials right now; retry shortly.",
			"type":    oaiErrorType(http.StatusServiceUnavailable),
			"code":    "credential_check_unavailable",
		},
	})
}

// respondCredentialLookupError answers a GetCredentialBySecret error that is
// not a plain rejection: a project refusal (a personal key this gateway
// cannot resolve: a Microgateway without full credential sync), a check that
// could not run (503), an inactive App (403) or an identity refusal (the key
// of a suspended or revoked agent App, TAS-84 znqr.135). It reports false,
// having written nothing, for a plain rejection, which each branch answers in
// its own words.
func (cv *CredentialValidator) respondCredentialLookupError(w http.ResponseWriter, r *http.Request, err error) bool {
	switch refusal := ClassifyRefusal(err); refusal.Kind {
	case RefusalProject:
		cv.refuseProject(w, r, refusal.Project)
	case RefusalCheckUnavailable:
		respondCredentialCheckUnavailable(w, err)
	case RefusalAppInactive:
		respondWithError(w, http.StatusForbidden, services.AppInactiveMessage, nil, true)
	case RefusalIdentity:
		ie := refusal.Identity
		log.Warn().Ctx(r.Context()).Str("code", ie.Code).Str("reason", ie.Detail).Msg("identity refusal")
		cv.refuseIdentity(w, r, ie, nil)
	default:
		return false
	}
	return true
}

// agentMatcher detects the coding agents, the custom ones included where the
// gateway knows them.
func (cv *CredentialValidator) agentMatcher() *agentident.Matcher {
	if cv.authHooks == nil || cv.authHooks.AgentMatcher == nil {
		return nil
	}
	return cv.authHooks.AgentMatcher()
}

// accessTokenInAPIKey is for clients that send whatever credential they have
// as X-Api-Key to an Anthropic endpoint (GitHub Copilot). If that is a valid
// access token, the request goes on as if it had come as a bearer token, so
// the same checks decide about it, on both hops of a bridge. In any other case
// r is unchanged and the value stays an App key, or a credential for the
// endpoint's auth plugins; err is why it is no access token, nil if it was not
// looked up.
//
// Only a value with the prefix of access tokens is looked up, so App keys cost
// nothing. Where sign-in tokens are not served on LLM routes (Studio's
// embedded gateway) none is.
func (cv *CredentialValidator) accessTokenInAPIKey(r *http.Request) (_ *http.Request, err error) {
	key := r.Header.Get("X-Api-Key")
	if !cv.signInTokensOnLLMRoutes || !strings.HasPrefix(key, services.AccessTokenPrefix) || r.Header.Get("Authorization") != "" || !cv.takesAnthropicKey(r) {
		return r, nil
	}
	token, err := cv.accessToken(r, key)
	if err != nil {
		return r, err
	}
	// The bearer branch need not look it up again.
	r = r.WithContext(context.WithValue(r.Context(), signInLookupKey{}, &signInLookup{bearer: key, token: token}))
	r.Header = r.Header.Clone()
	r.Header.Del("X-Api-Key")
	r.Header.Set("Authorization", "Bearer "+key)
	return r, nil
}

// takesAnthropicKey reports whether r is for an endpoint that reads an App key
// from X-Api-Key: /anthropic/{slug}/, or /llm/ with an Anthropic LLM.
func (cv *CredentialValidator) takesAnthropicKey(r *http.Request) bool {
	t := targetFromPath(r.URL.Path)
	if t.kind == targetLLM {
		llm, ok := cv.p.GetLLM(t.slug)
		return ok && llm.Vendor == models.ANTHROPIC
	}
	return t.kind == targetRoute && strings.HasPrefix(r.URL.Path, "/anthropic/")
}

// Middleware authenticates a request and hands it to next. With the hop span
// recording, the whole of it, from the pre-auth hooks on, is the hop's
// aistudio.auth span, and credential resolution runs with that span current.
func (cv *CredentialValidator) Middleware(next http.Handler) http.Handler {
	authenticate := cv.authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Every way in (App key, personal key, token client, auth plugin,
		// the loopback hand-off) has put the App in the context by now.
		match := cv.agentMatcher()
		agent := applyIdentitySources(r, match)
		r = withVCSReference(withAgentCall(r, agent, match), agent)
		r, refused := cv.resolveProject(w, r)
		if refused {
			return
		}
		if cv.requireProject(w, r) {
			return
		}
		if cv.resolveAgent(w, r) {
			return
		}
		if r, refused = cv.applyOnBehalfOfHint(w, r); refused {
			return
		}
		if cv.enforceIdentityRequirements(w, r) {
			return
		}
		if r, refused = cv.enforceAgentGrants(w, r); refused {
			return
		}
		if r, refused = cv.enforceDelegation(w, r); refused {
			return
		}
		if r, refused = cv.checkAgentType(w, r); refused {
			return
		}
		cv.reportedRepositoryOnSpan(r)
		r = cv.p.downgrade(w, r, agent, match) // without post-auth plugins
		next.ServeHTTP(leaveAuthPhase(w, r))
	}))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamTimingFrom(r.Context()).beginAuth(time.Now())
		w, r, ph := enterAuthPhase(w, r)
		authenticate.ServeHTTP(w, r)
		ph.end()
	})
}

func (cv *CredentialValidator) authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pathParts := strings.Split(r.URL.Path, "/")
		if len(pathParts) < 2 {
			respondWithError(w, http.StatusBadRequest, "invalid request path", nil, false)
			return
		}

		// Discovery metadata is public by definition - it is how a client learns
		// where to authenticate - so it is served before any credential handling.
		// It was previously exempted further down, which meant a client that did
		// present a credential had its metadata request run through authentication.
		if pathParts[1] == ".well-known" {
			next.ServeHTTP(w, r)
			return
		}

		// === HOOK POINT: PRE-AUTH ===
		// Execute pre-auth hooks BEFORE any authentication logic (for LLM proxy requests)
		if cv.authHooks != nil && cv.authHooks.PreAuth != nil {
			if blocked := runAuthHook(r, spanPreAuth, "pre_auth", func() bool { return cv.authHooks.PreAuth(w, r) }); blocked {
				return // Pre-auth hook blocked the request
			}
		}

		// The inner hop of the /ai/ loopback, for a caller an auth plugin
		// authenticated on the outer hop.
		if cv.handoffAuth(w, r, next) {
			return
		}

		// The endpoint is resolved once for token auth and auth plugins.
		r = withAuthTargetMemo(r)

		// Native token auth, on an endpoint that has it on, decides before
		// Studio OAuth tokens, auth plugins and app keys (TAS-51).
		if cv.tokenAuth(w, r, next) {
			return
		}

		// --- Bearer Token Authentication (includes OAuth for MCP servers) ---
		r, accessTokenErr := cv.accessTokenInAPIKey(r) // why the credential is not an access token
		authHeader := r.Header.Get("Authorization")
		if strings.HasPrefix(authHeader, "Bearer ") {
			tokenString := strings.TrimPrefix(authHeader, "Bearer ")

			// First try OAuth access token lookup using interface method
			accessToken, err := cv.accessToken(r, tokenString)
			if err == nil {
				// A valid OAuth access token authenticates a user - it does not, on its
				// own, authorise anything. Authorisation comes from the app the user
				// selected at consent, which the token carries as AppID, and from the
				// app's tool grants. This branch used to stop at "the token exists and
				// has not expired", which let any token reach any tool's MCP server.
				toolSlug := mcpToolSlugFromPath(r.URL.Path)
				llmRoute := toolSlug == "" && cv.signInTokensOnLLMRoutes && cv.isLLMRequest(r)
				if toolSlug == "" && !llmRoute {
					// OAuth access tokens are issued for MCP. They authorise a tool's
					// MCP transports, nothing else: the REST tool route /tools/{slug}
					// (midsommar-clean-vhgj.185), datasource traffic and, on the
					// embedded gateway, LLM and /ai/ traffic authenticate with an
					// app secret or API key. A Microgateway also serves sign-in
					// tokens (znqr.33) and WAG tokens (TAS-154) on LLM routes.
					log.Debug().Ctx(r.Context()).Str("path", r.URL.Path).
						Msg("OAuth token presented on a path other than a tool's MCP transport")
					respondWithError(w, http.StatusUnauthorized, invalidBearerMessage, nil, true)
					return
				}

				// A WAG's token is for LLM routes only, whatever its scope.
				wag := accessToken.Grant == models.AccessTokenGrantWAG
				if wag && !llmRoute {
					log.Debug().Ctx(r.Context()).Str("path", r.URL.Path).
						Msg("OAuth token rejected: a WAG token on a path other than an LLM route")
					respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
					return
				}

				required := oauthscope.MCP
				if llmRoute {
					required = oauthscope.LLM
				}
				if !oauthscope.Grants(accessToken.Scope, required) {
					log.Debug().Ctx(r.Context()).
						Str("scope", accessToken.Scope).
						Str("required", required).
						Msg("OAuth token rejected: scope does not grant access to this resource")
					respondWithError(w, http.StatusUnauthorized, "insufficient scope for this resource", nil, true)
					return
				}

				// Only a sign-in token or a WAG's is served on an LLM route. A
				// sign-in token's binding names the agent type the request is
				// recorded as. Any other token with the scope but no binding
				// was not issued by a sign-in client and grants nothing here.
				if llmRoute && !wag && !accessToken.SignInBinding.IsSet() {
					log.Warn().Ctx(r.Context()).
						Uint("token_id", accessToken.ID).
						Msg("OAuth token rejected on an LLM route: not a sign-in token")
					respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
					return
				}
				// An endpoint with auth plugins is authenticated by them alone,
				// and they never see an access token: refused there.
				if llmRoute && cv.refuseOnAuthPluginEndpoint(w, r) {
					return
				}

				// Fail closed: a token with no app binding was never authorised against
				// anything, so it grants nothing.
				if accessToken.AppID == nil {
					log.Warn().Ctx(r.Context()).
						Uint("token_id", accessToken.ID).
						Uint("user_id", accessToken.UserID).
						Msg("OAuth token rejected: no app binding")
					respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
					return
				}

				user, err := cv.service.GetUserByID(accessToken.UserID)
				if err != nil {
					respondWithError(w, http.StatusInternalServerError, "Could not retrieve user for token", err, false)
					return
				}
				if user.Disabled {
					log.Warn().Ctx(r.Context()).
						Uint("token_id", accessToken.ID).
						Uint("user_id", user.ID).
						Msg("OAuth token rejected: user account is disabled")
					respondWithError(w, http.StatusForbidden, "user account is disabled", nil, true)
					return
				}

				oauthClient, err := cv.service.GetOAuthClient(accessToken.ClientID)
				if err != nil {
					respondWithError(w, http.StatusInternalServerError, "Could not retrieve client for token", err, false)
					return
				}

				app, err := cv.tokenApp(r, accessToken)
				if err != nil {
					log.Debug().Ctx(r.Context()).Err(err).Uint("app_id", *accessToken.AppID).
						Msg("OAuth token references an app that could not be loaded")
					respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
					return
				}
				// Before the App's own state: a WAG's agent that is switched
				// off gets a 401, asks for a new token, and is told why there.
				if wag {
					reason, err := cv.wagTokenAppRefusal(accessToken, app)
					if err != nil {
						respondCredentialCheckUnavailable(w, err)
						return
					}
					if reason != "" {
						log.Warn().Ctx(r.Context()).
							Uint("token_id", accessToken.ID).
							Uint("app_id", app.ID).
							Msg("WAG token rejected: " + reason)
						respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
						return
					}
				}
				if !app.IsActive {
					respondWithError(w, http.StatusForbidden, "app is inactive", nil, true)
					return
				}
				if ie := agentAppRefusal(app); ie != nil {
					if id, err := oauthIdentity(app, user.ID, oauthClient.ClientID, accessToken); err == nil {
						r = r.WithContext(WithAuthIdentity(r.Context(), id))
					}
					cv.refuseIdentity(w, r, ie, app)
					return
				}

				// Re-check the ownership consent established. The consent screen and
				// the token endpoint both verify it, but this is the point where the
				// binding is actually trusted, and the whole reason this branch exists
				// is that a token must not be believed about its own authority. App
				// ownership is a single scalar (models.App.UserID), and the edge syncs
				// it, so the check is the same on both planes.
				//
				// An ID-JAG token (contract R5) has no consent: it is valid for
				// the Agent App its client is bound to, and only while that
				// binding holds. Its user is the subject, not the App's owner.
				//
				// A WAG's token was checked above (wagTokenAppRefusal).
				if reason := cv.oauthTokenAppRefusal(accessToken, app); !wag && reason != "" {
					log.Warn().Ctx(r.Context()).
						Uint("token_id", accessToken.ID).
						Uint("token_user_id", accessToken.UserID).
						Str("grant", accessToken.Grant).
						Uint("app_id", app.ID).
						Uint("app_user_id", app.UserID).
						Msg("OAuth token rejected: " + reason)
					msg := "invalid credential"
					if accessToken.SignInBinding.IsSet() {
						// A sign-in token refused for its App (znqr.171,
						// zcgh) gets the answer it gets when the hub
						// refuses it and this gateway never holds it: the
						// client signs in again, for an App it may use.
						msg = invalidBearerMessage
					}
					respondWithError(w, http.StatusUnauthorized, msg, nil, true)
					return
				}

				// The same tool, LLM and route ACL every other branch applies.
				var ctx context.Context
				if llmRoute {
					if !cv.authorizeTarget(w, r, app) {
						return
					}
					ctx = r.Context()
				} else {
					var ok bool
					if ctx, ok = cv.authorizeToolAccess(w, r, app, toolSlug); !ok {
						return
					}
				}

				if !wag { // a WAG's token acts for no user: its user is the App's owner
					ctx = context.WithValue(ctx, "user", user)
				}
				ctx = context.WithValue(ctx, "oauthClient", oauthClient)
				ctx = context.WithValue(ctx, "scope", accessToken.Scope)
				// The app is what budget, analytics, filters and the plugin hooks read.
				ctx = context.WithValue(ctx, "app", app)
				captureApp(ctx, app)
				oauthID, err := oauthIdentity(app, user.ID, oauthClient.ClientID, accessToken)
				if err != nil {
					log.Warn().Ctx(r.Context()).Err(err).Uint("token_id", accessToken.ID).Msg("OAuth token rejected")
					respondWithError(w, http.StatusUnauthorized, "invalid credential", nil, true)
					return
				}
				ctx = WithAuthIdentity(ctx, oauthID)
				ctx = withSignInBinding(ctx, accessToken.SignInBinding)
				r = r.WithContext(ctx)

				// Tool requests do not fire the post-auth hook, matching the app-secret
				// branch below, which returns before reaching it. LLM requests do,
				// as on that branch.
				if llmRoute {
					var blocked bool
					if r, blocked = cv.postAuth(w, r, app.ID); blocked {
						return
					}
				}
				next.ServeHTTP(w, r)
				return
			}

			// OAuth token lookup failed - continue to check app secret or API key below
			accessTokenErr = err
		}

		// If Bearer token but not OAuth, try app secret lookup
		if strings.HasPrefix(authHeader, "Bearer ") {
			tokenString := strings.TrimPrefix(authHeader, "Bearer ")

			// An endpoint with auth plugins is authenticated by them alone.
			if cv.pluginAuth(w, r, next, tokenString, CredTypeBearer) {
				return
			}

			// Standard Bearer token validation (app secret)
			cred, err := cv.credentialBySecret(r.Context(), tokenString)
			if err == nil && cred.Active {
				var app *models.App
				var err error
				if cred.Kind == models.CredentialKindPersonal {
					// A personal key continues as the user's member App in
					// the project it resolves to (DESIGN section 7).
					if app, r, err = cv.resolvePersonalKey(r, cred); err != nil {
						cv.respondPersonalKeyError(w, r, err)
						return
					}
				} else {
					app, err = cv.service.GetAppByCredentialID(cred.ID)
				}
				if err == nil && !app.IsActive {
					respondWithError(w, http.StatusForbidden, "app is inactive", nil, true)
					return
				}
				if err == nil {
					if ie := agentAppRefusal(app); ie != nil {
						r = r.WithContext(WithAuthIdentity(r.Context(), appKeyIdentity(app, cred)))
						cv.refuseIdentity(w, r, ie, app)
						return
					}
				}
				if err == nil {
					// Valid app secret - add app to context like API key flow
					ctx := context.WithValue(r.Context(), "app", app)
					captureApp(ctx, app)
					ctx = WithAuthIdentity(ctx, appKeyIdentity(app, cred))

					// For tool requests, validate the app has access to the tool
					if toolSlug := toolSlugFromPath(r.URL.Path); toolSlug != "" {
						// On top of ctx: the checks after authentication need the
						// identity.
						toolCtx, ok := cv.authorizeToolAccess(w, r.WithContext(ctx), app, toolSlug)
						if !ok {
							return
						}
						next.ServeHTTP(w, r.WithContext(toolCtx))
						return
					}

					// Not a tool request - continue with LLM request. The app must hold
					// the LLM, datasource or route the path names; this is the same
					// check the API-key branch makes in CheckAPICredential. Both hops of
					// the /ai/ bridge land here, since the loopback forwards the caller's
					// bearer secret, and failover rungs pass on the inherited-access marker.
					if !cv.authorizeTarget(w, r, app) {
						return
					}

					// Update request with context BEFORE calling hook so hook modifications persist
					r = r.WithContext(ctx)

					// === HOOK POINT: POST-AUTH (Bearer Token with App Secret) ===
					if cv.authHooks != nil && cv.authHooks.PostAuth != nil {
						log.Debug().Ctx(r.Context()).Uint("app_id", app.ID).
							Msg("Bearer token auth: Calling post-auth hook")
						var blocked bool
						if r, blocked = cv.postAuth(w, r, app.ID); blocked {
							log.Debug().Ctx(r.Context()).
								Msg("Bearer token auth: Post-auth hook blocked the request")
							return // Post-auth hook blocked the request
						}
						log.Debug().Ctx(r.Context()).Msg("Bearer token auth: Post-auth hook completed")
					}

					next.ServeHTTP(w, r)
					return
				}
			}

			// The app secret could not be checked, or belongs to an inactive
			// App, or is a personal key refused as such: none is "invalid
			// token".
			if err != nil && cv.respondCredentialLookupError(w, r, err) {
				return
			}

			// Both OAuth token and app secret lookups failed. The bearer is
			// known to be bad only when both say so; a key that is on but
			// whose App could not be loaded is not.
			keyKnownBad := credentialKnownBad(err) || (err == nil && !cred.Active)
			cv.respondInvalidCredential(w, r, invalidBearerMessage, nil, keyKnownBad && credentialKnownBad(accessTokenErr))
			return
		}

		// --- API Key Authentication (Fallback) ---
		// (Existing logic from original middleware)
		if len(pathParts) < 3 && pathParts[1] != ".well-known" {
			respondWithError(w, http.StatusBadRequest, "invalid request path for API key auth", nil, false) // false for wwwAuth
			return
		}

		var llmSlug, dsSlug, routeID, toolSlug string
		if len(pathParts) >= 2 {
			switch pathParts[1] {
			case "llm":
				if len(pathParts) > 3 {
					llmSlug = pathParts[3]
				} else if len(pathParts) > 2 {
					llmSlug = pathParts[2]
				}
			case "datasource":
				if len(pathParts) > 2 {
					dsSlug = pathParts[2]
				}
			case "ai", "anthropic":
				if len(pathParts) > 2 {
					routeID = pathParts[2]
				}
			case "tools":
				if len(pathParts) > 2 {
					toolSlug = pathParts[2]
				}
			case ".well-known":
				next.ServeHTTP(w, r)
				return
			default:
				respondWithError(w, http.StatusBadRequest, "invalid request path", nil, false) // false for wwwAuth
				return
			}
		}

		if llmSlug == "" && dsSlug == "" && routeID == "" && toolSlug == "" {
			respondWithError(w, http.StatusUnauthorized, "Missing or invalid authentication method.", nil, true) // true for wwwAuth
			return
		}

		var apiKey string
		var err error // Keep original err for extractor

		if dsSlug != "" {
			apiKey = r.Header.Get("Authorization")
			if apiKey == "" {
				respondWithError(w, http.StatusUnauthorized, "Missing Authorization header for datasource", nil, true) // true for wwwAuth
				return
			}
		} else if llmSlug != "" {
			llm, ok := cv.p.GetLLM(llmSlug)
			if !ok {
				respondWithError(w, http.StatusNotFound, "[cred validator] LLM not found "+llmSlug, nil, false) // false for wwwAuth
				return
			}
			if !strings.HasPrefix(authHeader, "Bearer ") {
				extractor, ok := cv.validators[strings.ToLower(string(llm.Vendor))]
				if !ok {
					respondWithError(w, http.StatusBadRequest, "no validator for this llm vendor", nil, false) // false for wwwAuth
					return
				}
				apiKey, err = extractor(r)
				if err != nil {
					cv.respondInvalidCredential(w, r, "invalid API key for llm pass through", err, true) // no key in the request
					return
				}
			}
		} else if toolSlug != "" {
			apiKey = r.Header.Get("Authorization")
			if apiKey != "" {
				// No Bearer prefix for tool API keys typically
			} else {
				apiKey = r.URL.Query().Get("apiKey")
				if apiKey == "" {
					respondWithError(w, http.StatusUnauthorized, "missing Authorization header or apiKey query parameter for tool request", nil, true) // true for wwwAuth
					return
				}
			}
		} else if routeID != "" {
			if !strings.HasPrefix(authHeader, "Bearer ") && authHeader != "" {
				apiKey = authHeader
			} else if authHeader == "" {
				// The Anthropic Messages bridge (Claude Code) presents the app key via the
				// x-api-key header (ANTHROPIC_API_KEY). Bearer tokens are handled earlier.
				if pathParts[1] == "anthropic" {
					if k, xerr := AnthropicValidator(r); xerr == nil {
						apiKey = k
					}
				}
				if apiKey == "" {
					cv.respondInvalidCredential(w, r, "missing credentials for route", nil, true)
					return
				}
			}
		}

		if apiKey == "" {
			// This case is hit if it was a Bearer token attempt for an LLM, but it wasn't an OAuth token.
			// Or if other paths somehow didn't extract an apiKey.
			cv.respondInvalidCredential(w, r, "Missing or invalid API key.", nil, true)
			return
		}

		if toolSlug != "" {
			ctx := context.WithValue(r.Context(), "toolSlug", toolSlug)
			r = r.WithContext(ctx)
		}

		// === AUTH PLUGINS: an endpoint with any is authenticated by them alone ===
		if cv.pluginAuth(w, r, next, apiKey, CredTypeAPIKey) {
			return
		}

		// === STANDARD API KEY VALIDATION (only if no auth plugin) ===
		denial, reqWithCtx := cv.checkAPICredential(apiKey, dsSlug, llmSlug, routeID, toolSlug, r)
		if denial != nil {
			if denial.project != nil {
				cv.respondPersonalKeyError(w, reqWithCtx, denial.project)
				return
			}
			if denial.err != nil && cv.respondCredentialLookupError(w, reqWithCtx, denial.err) {
				return
			}
			if denial.identity != nil {
				cv.refuseIdentity(w, reqWithCtx, denial.identity, denial.app)
				return
			}
			if denial.status == http.StatusUnauthorized {
				cv.respondInvalidCredential(w, reqWithCtx, denial.message, nil, denial.knownBad && (accessTokenErr == nil || credentialKnownBad(accessTokenErr)))
				return
			}
			respondWithError(w, denial.status, denial.message, nil, false)
			return
		}
		r = reqWithCtx

		// === HOOK POINT: POST-AUTH (API Key Authentication) ===
		if cv.authHooks != nil && cv.authHooks.PostAuth != nil {
			if app := r.Context().Value("app"); app != nil {
				// Use interface to avoid circular import with models package
				if appWithID, ok := app.(interface{ GetID() uint }); ok {
					appID := appWithID.GetID()
					log.Debug().Ctx(r.Context()).Uint("app_id", appID).
						Msg("Calling post-auth hook with authenticated app_id")
					var blocked bool
					if r, blocked = cv.postAuth(w, r, appID); blocked {
						log.Debug().Ctx(r.Context()).Msg("Post-auth hook blocked the request")
						return // Post-auth hook blocked the request
					}
					log.Debug().Ctx(r.Context()).Msg("Post-auth hook completed successfully")
				} else {
					log.Warn().Ctx(r.Context()).
						Msg("App in context does not implement GetID() method - cannot extract app_id")
				}
			} else {
				log.Debug().Ctx(r.Context()).Msg("No app in context for post-auth hook")
			}
		} else {
			log.Debug().Ctx(r.Context()).Msg("No post-auth hook registered")
		}

		next.ServeHTTP(w, r)
	})
}

// Renamed from CheckCredential to CheckAPICredential to differentiate
func (cv *CredentialValidator) CheckAPICredential(apiKey, dsSlug, llmSlug, routeID, toolSlug string, r *http.Request) (bool, *http.Request) {
	denial, r := cv.checkAPICredential(apiKey, dsSlug, llmSlug, routeID, toolSlug, r)
	return denial == nil, r
}

// apiKeyDenial is why the API-key branch refused a request, as the response
// to give. err, when set, is the credential lookup error, which may call for a
// 503 or a 403 instead (respondCredentialLookupError).
type apiKeyDenial struct {
	status  int
	message string
	err     error
	// project, when set, is why a personal key could not be resolved: a
	// project refusal, or a lookup that failed (respondPersonalKeyError).
	project error
	// identity, when set, is an identity refusal (refuseIdentity).
	identity *authidentity.Error
	// app is the App identity was refused for.
	app *models.App
	// knownBad: the key itself is bad (respondInvalidCredential).
	knownBad bool
}

// agentAppRefusal refuses a request authenticated as an agent App that is
// suspended or revoked (obku), as a Microgateway does (403
// agent_suspended): its status is written before its key is switched off
// (and its tokens revoked), so a key-off that failed must not leave the
// App usable here. Every branch that authenticates an App calls it: the
// app-secret bearer, the API key, the OAuth token and the auth plugins
// (pluginAuth). The App row carries agent_status, so this
// costs no query. A Microgateway's App has no agent fields (its agent
// registry, AuthHooks.ResolveAgent, refuses instead), so this passes there.
func agentAppRefusal(app *models.App) *authidentity.Error {
	if app.AgentUsable() {
		return nil
	}
	return authidentity.NewError(authidentity.ErrAgentSuspended, fmt.Sprintf("agent_suspended: app %d", app.ID)).ForApp(app.ID)
}

// invalidBearerMessage is the answer for a bearer token this gateway does
// not accept: one it does not hold (the hub refused it, or it never
// existed), or a sign-in token refused for its App.
const invalidBearerMessage = "Invalid or expired bearer token"

// apiKeyInvalid is the answer for a key that does not authenticate.
var apiKeyInvalid = &apiKeyDenial{status: http.StatusUnauthorized, message: "Invalid API key or insufficient permissions."}

// apiKeyTargetDenied is the answer for a valid key whose App is not granted t:
// a 403, the same as every other authentication branch gives (authorizeTarget).
// This branch used to answer 401, telling the caller to fix a key that works.
func apiKeyTargetDenied(t gatewayTarget) *apiKeyDenial {
	return &apiKeyDenial{status: http.StatusForbidden, message: targetDeniedMessage(t)}
}

// errEmptyCredential is the answer for a request that presents no secret.
var errEmptyCredential = errors.New("empty credential")

// credentialBySecret looks up the credential for secret, passing ctx (the
// request's) when the service takes it (services.CredentialBySecretContext).
// A bearer header with no token names no credential, so it is refused without
// a lookup, which on a Microgateway asks the control plane. It arrives as ""
// or, with the header's trailing space trimmed, as the word Bearer itself.
// Claude Code sends several when its key helper fails.
func (cv *CredentialValidator) credentialBySecret(ctx context.Context, secret string) (*models.Credential, error) {
	if s := strings.TrimSpace(secret); s == "" || strings.EqualFold(s, "Bearer") {
		return nil, errEmptyCredential
	}
	if s, ok := cv.service.(services.CredentialBySecretContext); ok {
		return s.GetCredentialBySecretContext(ctx, secret)
	}
	return cv.service.GetCredentialBySecret(secret)
}

// checkAPICredential is CheckAPICredential reporting why a request is refused;
// a nil denial means it is allowed.
func (cv *CredentialValidator) checkAPICredential(apiKey, dsSlug, llmSlug, routeID, toolSlug string, r *http.Request) (*apiKeyDenial, *http.Request) {
	cred, err := cv.credentialBySecret(r.Context(), apiKey) // API Key is the 'secret'
	if err != nil {
		log.Debug().Ctx(reqLogCtx(r)).Err(err).Str("api_key_prefix", apiKey[:min(len(apiKey), 8)]).
			Msg("CheckAPICredential: GetCredentialBySecret failed")
		// A personal key this gateway cannot resolve (a Microgateway
		// without full credential sync) is refused as such, not as a bad key.
		if _, ok := projects.AsError(err); ok {
			return &apiKeyDenial{project: err}, r
		}
		return &apiKeyDenial{status: apiKeyInvalid.status, message: apiKeyInvalid.message, err: err, knownBad: credentialKnownBad(err)}, r
	}
	if !cred.Active {
		log.Debug().Ctx(reqLogCtx(r)).Uint("cred_id", cred.ID).
			Msg("CheckAPICredential: Credential is inactive")
		// Log inactive credential usage for compliance tracking
		if app, appErr := cv.service.GetAppByCredentialID(cred.ID); appErr == nil {
			analytics.RecordProxyLog(r.Context(), &models.ProxyLog{
				AppID:          app.ID,
				UserID:         app.UserID,
				ResponseCode:   http.StatusUnauthorized,
				TimeStamp:      time.Now(),
				Vendor:         "auth",
				ResponseBody:   `{"error":"credential_inactive","detail":"API credential is inactive"}`,
				GatewayRefused: refusedByGateway(),
			})
		}
		return &apiKeyDenial{status: apiKeyInvalid.status, message: apiKeyInvalid.message, knownBad: true}, r
	}

	log.Debug().Ctx(reqLogCtx(r)).
		Uint("cred_id", cred.ID).
		Int("cred_id_signed", int(cred.ID)).
		Str("key_id", cred.KeyID).
		Msg("CheckAPICredential: Credential found and active")

	var app *models.App
	if cred.Kind == models.CredentialKindPersonal {
		// A personal key continues as the user's member App in the project
		// it resolves to (DESIGN section 7).
		app, r, err = cv.resolvePersonalKey(r, cred)
		if err != nil {
			return &apiKeyDenial{project: err}, r
		}
	} else {
		app, err = cv.service.GetAppByCredentialID(cred.ID)
		if err != nil {
			log.Debug().Ctx(reqLogCtx(r)).Err(err).Uint("cred_id", cred.ID).Int("cred_id_signed", int(cred.ID)).
				Msg("CheckAPICredential: GetAppByCredentialID failed")
			return &apiKeyDenial{status: apiKeyInvalid.status, message: apiKeyInvalid.message, err: err}, r
		}
	}

	if !app.IsActive {
		// The app's live switch (apps:publish) is off. The microgateway already
		// refuses these; the embedded gateway has to agree or "deactivate" only
		// takes effect at the edge.
		log.Debug().Ctx(reqLogCtx(r)).Uint("app_id", app.ID).Msg("CheckAPICredential: App is inactive")
		analytics.RecordProxyLog(r.Context(), &models.ProxyLog{
			AppID:          app.ID,
			UserID:         app.UserID,
			ResponseCode:   http.StatusForbidden,
			TimeStamp:      time.Now(),
			Vendor:         "auth",
			ResponseBody:   `{"error":"app_inactive","detail":"app is inactive"}`,
			GatewayRefused: refusedByGateway(),
		})
		return &apiKeyDenial{status: http.StatusForbidden, message: services.AppInactiveMessage}, r
	}
	if ie := agentAppRefusal(app); ie != nil {
		log.Debug().Ctx(reqLogCtx(r)).Uint("app_id", app.ID).Str("agent_status", app.AgentStatus).
			Msg("CheckAPICredential: agent is not active")
		return &apiKeyDenial{status: ie.Status(), message: ie.Code, identity: ie, app: app},
			r.WithContext(WithAuthIdentity(r.Context(), appKeyIdentity(app, cred)))
	}

	log.Debug().Ctx(reqLogCtx(r)).
		Uint("app_id", app.ID).
		Str("app_name", app.Name).
		Int("llm_count", len(app.LLMs)).
		Msg("CheckAPICredential: Retrieved app for credential")

	ctx := context.WithValue(r.Context(), "app", app)

	captureApp(ctx, app)
	ctx = WithAuthIdentity(ctx, appKeyIdentity(app, cred))
	// Note: toolSlug might be already in r.Context() if set before calling this func
	// but setting it again here from param ensures it's the one CheckAPICredential is using.
	if toolSlug != "" {
		ctx = context.WithValue(ctx, "toolSlug", toolSlug)
	}
	r = r.WithContext(ctx)

	// The resource half of the check is shared with every other authentication
	// branch (see targetAllowed), so the rules cannot drift between them again.
	// A key that authenticates but is not granted the target is a 403.
	check := func(t gatewayTarget) (*apiKeyDenial, *http.Request) {
		if cv.targetAllowed(r, app, t) {
			return nil, r
		}
		return apiKeyTargetDenied(t), r
	}

	if dsSlug != "" {
		return check(gatewayTarget{kind: targetDatasource, slug: dsSlug})
	}

	if llmSlug != "" {
		// A failover rung is allowed through the inherited-access marker.
		allowed := cv.targetAllowed(r, app, gatewayTarget{kind: targetLLM, slug: llmSlug})
		log.Debug().Ctx(reqLogCtx(r)).
			Uint("app_id", app.ID).
			Str("llm_slug", llmSlug).
			Int("app_llm_count", len(app.LLMs)).
			Bool("allowed", allowed).
			Msg("CheckAPICredential: LLM access check")
		if !allowed {
			return apiKeyTargetDenied(gatewayTarget{kind: targetLLM, slug: llmSlug}), r
		}
		return nil, r
	}

	if routeID != "" { // /ai/{routeID} and /anthropic/{routeID}: routeID is an LLM slug
		return check(gatewayTarget{kind: targetRoute, slug: routeID})
	}

	if toolSlugContext := r.Context().Value("toolSlug"); toolSlugContext != nil {
		if ts, ok := toolSlugContext.(string); ok && ts != "" {
			// Tools answer 401 whether missing or not granted, as in
			// authorizeToolAccess: the caller must not learn which.
			tool, err := cv.service.GetToolBySlug(ts)
			if err != nil {
				return apiKeyInvalid, r
			}
			if appHasTool(app, tool.ID) {
				ctx := context.WithValue(r.Context(), "tool", tool) // Add full tool to context
				return nil, r.WithContext(ctx)
			}
			return apiKeyInvalid, r
		}
	}

	return apiKeyInvalid, r // Default to no access if no specific resource type matches
}

// oauthTokenAppRefusal says why an OAuth access token may not be used as
// app, or "". A consented token is valid for an App its user owns; an
// ID-JAG token for the Agent App its client is bound to
// (AuthHooks.OAuthClientAgent). A grant this gateway does not know is
// refused.
func (cv *CredentialValidator) oauthTokenAppRefusal(token *models.AccessToken, app *models.App) string {
	switch token.Grant {
	case "":
		if !app.OwnedBy(token.UserID) {
			return "bound app is not owned by the token's user"
		}
		// A sign-in token is valid only for the App its binding's project
		// gives it (znqr.171), never an agent's (zcgh): the hub checks the
		// same. A Microgateway's App carries no kind: its agent registry
		// says whether it is an agent's.
		if reason := models.SignInAppRefusal(token, app); reason != "" {
			return reason
		}
		if token.SignInBinding.IsSet() && cv.authHooks != nil && cv.authHooks.AgentApp != nil && cv.authHooks.AgentApp(app.ID) {
			return models.SignInAgentAppRefusal
		}
		return ""
	case models.AccessTokenGrantIDJAG:
		if cv.authHooks == nil || cv.authHooks.OAuthClientAgent == nil {
			return "ID-JAG tokens are accepted on Microgateways only"
		}
		agentApp, ok := cv.authHooks.OAuthClientAgent(token.ClientID)
		if !ok || agentApp != app.ID {
			return "the token's client is not bound to its Agent App"
		}
		return ""
	}
	return "unknown grant " + token.Grant
}

// wagTokenAppRefusal says why the token of a Workload Authorization Grant
// (TAS-154) may not be used as app, or "": the binding it was issued through
// must lead to app now (AuthHooks.TokenClientApp). An error means that this
// cannot be told, and is no refusal.
func (cv *CredentialValidator) wagTokenAppRefusal(token *models.AccessToken, app *models.App) (string, error) {
	if cv.authHooks == nil || cv.authHooks.TokenClientApp == nil {
		return "WAG tokens are accepted on Microgateways only", nil
	}
	// A sign-in path (/x/{agent-type}/) takes any token with a sign-in
	// binding; Studio issues no WAG token with one.
	if token.SignInBinding.IsSet() {
		return "it has a sign-in binding", nil
	}
	binding, err := token.WAGBinding()
	if err != nil {
		return err.Error(), nil
	}
	appID, ok, err := cv.authHooks.TokenClientApp(binding.IssuerID, binding.TenantID, binding.ClientID)
	if err != nil {
		return "", err
	}
	if !ok || appID != app.ID {
		return "its client is not bound to its App, or the App is switched off", nil
	}
	return "", nil
}
