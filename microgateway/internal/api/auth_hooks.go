package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/clientip"
	"github.com/TykTechnologies/midsommar/v2/pkg/decisions"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	"github.com/TykTechnologies/midsommar/v2/pkg/pluginlimits"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestformat"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
	"github.com/rs/zerolog/log"
)

// CreateAuthHooks creates authentication lifecycle hooks for microgateway plugins
func CreateAuthHooks(serviceContainer *services.ServiceContainer, pluginManager *plugins.PluginManager) *proxy.AuthHooks {
	llms := newHookLLMLookup(serviceContainer)
	tokens := services.NewTokenAuthenticator(serviceContainer.DB, tokenAuthDecrypter(serviceContainer.Crypto), serviceContainer.TokenBindings)
	if serviceContainer.TokenClients != nil {
		tokens.SetTokenClientResolver(serviceContainer.TokenClients)
	}
	if serviceContainer.UserProvision != nil {
		tokens.SetUserProvisionRequester(serviceContainer.UserProvision)
	}
	// Full credential sync: tokens that act as their user need the list.
	if hybrid, ok := serviceContainer.GatewayService.(*services.HybridGatewayService); ok && hybrid != nil {
		tokens.SetCredentialSync(hybrid.CredentialSync())
	}
	if serviceContainer.TokenUsers != nil {
		tokens.SetTokenUserSyncer(serviceContainer.TokenUsers)
	}
	pluginAuth := newPluginAuthenticator(serviceContainer, pluginManager, llms)
	hooks := &proxy.AuthHooks{
		PreAuth:    createPreAuthHook(serviceContainer, pluginManager, llms),
		TokenAuth:  newTokenAuthHook(tokens),
		CustomAuth: pluginAuth.authenticate,
		// A sign-in token is refused on an endpoint with auth plugins
		// (znqr.33): they alone authenticate it.
		AuthPluginsAttached: pluginAuth.attached,
		PostAuth:            createPostAuthHook(serviceContainer, pluginManager, llms),
		// Agent Apps (TAS-84 znqr.12): the snapshot's agent registry.
		ResolveAgent: newResolveAgentHook(services.InstalledAgents, services.TokenIssuer),
		// ID-JAG tokens (TAS-84 znqr.39): the Agent App their client is
		// bound to, from the same registry.
		OAuthClientAgent: newOAuthClientAgentHook(services.InstalledAgents),
		// WAG tokens (TAS-154): the App their client is bound to, from the
		// token binding table.
		TokenClientApp: newTokenClientAppHook(serviceContainer.TokenBindings),
		// A sign-in token on an agent's App (zcgh): the same registry
		// says which Apps are agents', as the gateway's carry no kind.
		AgentApp: newAgentAppHook(services.InstalledAgents),
		// The custom agent types of the hub's catalog (TAS-83).
		AgentMatcher: services.InstalledAgentMatcher,
		// Identity refusals go to the control plane's audit trail (TAS-119).
		IdentityDenied: serviceContainer.IdentityDenied,
	}
	if reported := serviceContainer.ReportedRepositories; reported != nil {
		hooks.ReportedRepository = reported.Find
	}
	return hooks
}

// ===================================
// PRE-AUTH HOOK
// ===================================
// Executes BEFORE authentication, NO access to user/app data

func createPreAuthHook(serviceContainer *services.ServiceContainer, pluginManager pluginChain, llms *hookLLMLookup) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		// Only process LLM requests
		if !strings.HasPrefix(r.URL.Path, "/llm/") {
			return false
		}

		// Extract LLM slug: /llm/rest/{slug}/... or /llm/stream/{slug}/...
		llmSlug := extractLLMSlugFromPath(r.URL.Path)
		if llmSlug == "" {
			return false
		}

		// Get LLM by slug
		llmInterface, err := llms.get(llmSlug)
		if err != nil {
			return false // Let normal flow handle 404
		}

		var llmID uint
		var vendor string
		var dbLLM *database.LLM
		if llm, ok := llmInterface.(*database.LLM); ok {
			llmID = llm.ID
			vendor = llm.Vendor
			dbLLM = llm
		} else {
			return false
		}

		// Check for pre-auth plugins
		pluginList, err := pluginManager.GetPluginsForLLM(llmID, "pre_auth")
		if err != nil {
			// Not "no plugins": the request is refused (see below).
			respondPluginsUnavailable(w, r, llmSlug, vendor, "pre_auth", err)
			return true
		}
		if isEmptySlice(pluginList) {
			return false // No plugins, continue
		}

		// Get canonical request ID from context (set by RequestIDMiddleware)
		requestID := ""
		if reqID := r.Context().Value("request_id"); reqID != nil {
			requestID = reqID.(string)
		}
		if requestID == "" {
			log.Error().Ctx(r.Context()).Msg("Request ID not found in context - RequestIDMiddleware not configured")
			respondWithError(w, http.StatusInternalServerError, "Internal server error", nil)
			return true
		}

		// Create plugin context (NO app_id yet - not authenticated)
		// Include edge identity in metadata for plugin context
		metadata := make(map[string]interface{})
		if serviceContainer.EdgeID != "" {
			metadata["edge_id"] = serviceContainer.EdgeID
		}
		if serviceContainer.EdgeNamespace != "" {
			metadata["edge_namespace"] = serviceContainer.EdgeNamespace
		}
		database.AddGovernedMetadataToContext(metadata, dbLLM)

		pluginCtx := &interfaces.PluginContext{
			RequestID:    requestID, // Use canonical request ID from context
			LLMID:        llmID,
			LLMSlug:      llmSlug,
			Vendor:       vendor,
			RequestKind:  decisions.KindForPath(r.URL.Path),
			AppID:        uint(0), // NOT authenticated yet
			UserID:       uint(0),
			Metadata:     metadata,
			TraceContext: make(map[string]string),
		}

		// Create plugin request
		headers := pluginHeaders(r)
		sentHeaders := maps.Clone(headers)

		bodyBytes, err := readBodyWithoutConsuming(r)
		if pluginlimits.IsRequestTooLarge(err) {
			log.Warn().Ctx(r.Context()).Err(err).Str("llm_slug", llmSlug).Msg("Request body over the plugin limit; refusing it before the pre-auth plugins")
			respondPluginChainError(w, err)
			return true
		}

		// Create plugin request matching interfaces.PluginRequest structure
		pluginReq := &interfaces.PluginRequest{
			Method:     r.Method,
			Path:       r.URL.Path,
			Headers:    headers,
			Body:       bodyBytes,
			RemoteAddr: clientip.FromRequest(r),
			Context:    pluginCtx,
		}

		// Execute pre-auth plugin chain
		result, err := pluginManager.ExecutePluginChain(llmID, "pre_auth", pluginReq, pluginCtx)
		if err != nil {
			log.Error().Ctx(r.Context()).Err(err).Msg("Pre-auth plugin chain failed")
			respondPluginChainError(w, err)
			return true
		}

		// Check if plugin blocked the request
		if pluginResp, ok := result.(*interfaces.PluginResponse); ok {
			if pluginResp.Block {
				writeBlockedPluginResponse(w, pluginResp, isBedrockRuntimeCall(vendor, r))
				return true // Block request
			}

			// Apply modifications if the plugin modified the request
			if pluginResp.Modified {
				// Apply header modifications
				applyPluginHeaders(r.Header, sentHeaders, pluginResp.Headers)
				// Apply body modifications
				if len(pluginResp.Body) > 0 {
					*r = *proxy.KeepReceivedBody(r, bodyBytes, pluginResp.Body)
					r.Body = io.NopCloser(bytes.NewReader(pluginResp.Body))
					r.ContentLength = int64(len(pluginResp.Body))
				}
			}
		}

		return false // Continue to auth
	}
}

// ===================================
// CUSTOM AUTH HOOK (Auth Plugins)
// ===================================
// Authenticates requests to an endpoint that has auth plugins attached: an
// LLM's attached auth plugins, or the auth plugin list of a datasource, tool,
// router or custom-endpoint plugin. Credential extraction stays in the
// CredentialValidator; this decides only who the caller is.

// authPluginManager is what the auth hook needs from the plugin manager.
type authPluginManager interface {
	GetAuthPlugins(endpointType string, endpointID uint) (attached int, loaded []*plugins.LoadedPlugin, err error)
	CallAuth(lp *plugins.LoadedPlugin, req *interfaces.AuthRequest, pluginCtx *interfaces.PluginContext) (*interfaces.AuthResponse, error)
}

type pluginAuthenticator struct {
	edgeID        string
	edgeNamespace string
	plugins       authPluginManager
	llms          *hookLLMLookup
}

func newPluginAuthenticator(sc *services.ServiceContainer, pm authPluginManager, llms *hookLLMLookup) *pluginAuthenticator {
	a := &pluginAuthenticator{plugins: pm, llms: llms}
	if sc != nil {
		a.edgeID, a.edgeNamespace = sc.EdgeID, sc.EdgeNamespace
	}
	return a
}

// attached reports whether the endpoint has auth plugins attached, loaded
// or not.
func (a *pluginAuthenticator) attached(target proxy.AuthTarget) (bool, error) {
	endpointType := target.Kind
	if endpointType == proxy.AuthTargetLLM {
		endpointType = plugins.AuthEndpointLLM
	}
	n, _, err := a.plugins.GetAuthPlugins(endpointType, target.ID)
	return n > 0, err
}

// authenticate asks the endpoint's auth plugins, in order, until one
// authenticates the credential. An endpoint without auth plugins is not
// handled (app keys apply). A plugin that errors, refuses, or names no valid
// app is passed over; when none accepts, the request is rejected, and when
// none could even be asked, the error makes the gateway answer 503 rather
// than fall back to app keys.
func (a *pluginAuthenticator) authenticate(r *http.Request, target proxy.AuthTarget, credential, credType string) (proxy.AuthResult, error) {
	endpointType := target.Kind
	if endpointType == proxy.AuthTargetLLM {
		endpointType = plugins.AuthEndpointLLM
	}
	attached, loaded, err := a.plugins.GetAuthPlugins(endpointType, target.ID)
	if err != nil {
		return proxy.AuthResult{}, err
	}
	if attached == 0 {
		return proxy.AuthResult{Outcome: proxy.AuthNotHandled}, nil
	}
	if len(loaded) == 0 {
		return proxy.AuthResult{}, fmt.Errorf("none of the %d auth plugins on %s %q could be loaded", attached, target.Kind, target.Slug)
	}

	requestID, _ := r.Context().Value("request_id").(string)
	if requestID == "" {
		requestID = generateRequestID()
	}
	metadata := make(map[string]interface{})
	if a.edgeID != "" {
		metadata["edge_id"] = a.edgeID
	}
	if a.edgeNamespace != "" {
		metadata["edge_namespace"] = a.edgeNamespace
	}
	metadata["endpoint_type"] = target.Kind
	metadata["endpoint_slug"] = target.Slug
	pluginCtx := &interfaces.PluginContext{
		RequestID:    requestID,
		Metadata:     metadata,
		TraceContext: make(map[string]string),
		RequestKind:  decisions.KindForPath(r.URL.Path),
	}
	if target.Kind == proxy.AuthTargetLLM {
		pluginCtx.LLMID = target.ID
		pluginCtx.LLMSlug = target.Slug
		if a.llms != nil {
			if v, err := a.llms.get(target.Slug); err == nil {
				if llm, ok := v.(*database.LLM); ok {
					database.AddGovernedMetadataToContext(metadata, llm)
				}
			}
		}
	}

	headers := pluginHeaders(r)
	bodyBytes, err := readBodyWithoutConsuming(r)
	if pluginlimits.IsRequestTooLarge(err) {
		// The proxy answers 413; no auth plugin could be sent the body.
		return proxy.AuthResult{}, err
	}
	authReq := &interfaces.AuthRequest{
		Credential: credential,
		AuthType:   credType,
		Request: &interfaces.PluginRequest{
			Method:     r.Method,
			Path:       r.URL.Path,
			Headers:    headers,
			Body:       bodyBytes,
			RemoteAddr: clientip.FromRequest(r),
			Context:    pluginCtx,
		},
	}

	answered := false
	reason := ""
	var tooLarge error
	for _, lp := range loaded {
		resp, err := a.plugins.CallAuth(lp, authReq, pluginCtx)
		if err != nil {
			log.Warn().Ctx(r.Context()).Err(err).Uint("plugin_id", lp.ID).Str("plugin_name", lp.Name).Msg("Auth plugin failed; trying the next")
			if pluginlimits.IsRequestTooLarge(err) && tooLarge == nil {
				tooLarge = err
			}
			continue
		}
		answered = true
		if resp == nil || !resp.Authenticated {
			if resp != nil && resp.ErrorMessage != "" {
				reason = resp.ErrorMessage
			} else {
				reason = "rejected by auth plugin " + lp.Name
			}
			continue
		}
		// An authenticated answer must name an app. It used to fall back to
		// app 1 when it did not, letting any plugin bug act as that app.
		appID, err := strconv.ParseUint(resp.AppID, 10, 32)
		if err != nil || appID == 0 {
			log.Warn().Ctx(r.Context()).Uint("plugin_id", lp.ID).Str("plugin_name", lp.Name).Str("app_id", resp.AppID).
				Msg("Auth plugin authenticated a request without a valid app id; treating it as a rejection")
			reason = "auth plugin " + lp.Name + " named no valid app"
			continue
		}
		return proxy.AuthResult{
			Outcome: proxy.AuthAccepted,
			AppID:   uint(appID),
			Subject: resp.UserID,
			Claims:  resp.Claims,

			SubjectPrincipal: resp.Subject,
			Actor:            resp.Actor,
			PluginID:         lp.ID,
			PluginName:       lp.Name,
		}, nil
	}
	if !answered {
		if tooLarge != nil {
			// Not "retry shortly": the same request fails the same way.
			return proxy.AuthResult{}, tooLarge
		}
		return proxy.AuthResult{}, fmt.Errorf("no auth plugin on %s %q answered", target.Kind, target.Slug)
	}
	return proxy.AuthResult{Outcome: proxy.AuthRejected, Reason: reason}, nil
}

// ===================================
// POST-AUTH HOOK
// ===================================
// Executes AFTER successful authentication, HAS access to authenticated user/app data

// pluginChain is what the pre- and post-auth hooks need from the plugin
// manager.
type pluginChain interface {
	GetPluginsForLLM(llmID uint, hookType interfaces.HookType) ([]*plugins.LoadedPlugin, error)
	ExecutePluginChain(llmID uint, hookType interfaces.HookType, input interface{}, pluginCtx *interfaces.PluginContext) (interface{}, error)
}

// appOwner is the owner of the App the request authenticated as: the user a
// plugin context names, as in AI Studio (proxy.responsePluginContext). The
// gateway put the App, with its owner synced from the hub, in the request
// context before calling the post-auth hook, so no lookup is needed. It is 0
// (no user) when the context holds no App, or another one (TAS-94 D4).
func appOwner(r *http.Request, appID uint) uint {
	if app, ok := r.Context().Value("app").(*models.App); ok && app != nil && app.ID == appID {
		return app.UserID
	}
	return 0
}

func createPostAuthHook(serviceContainer *services.ServiceContainer, pluginManager pluginChain, llms *hookLLMLookup) func(http.ResponseWriter, *http.Request, uint) bool {
	return func(w http.ResponseWriter, r *http.Request, appID uint) bool {
		// Only for LLM requests
		if !strings.HasPrefix(r.URL.Path, "/llm/") {
			return false
		}

		llmSlug := extractLLMSlugFromPath(r.URL.Path)
		if llmSlug == "" {
			return false
		}

		llmInterface, err := llms.get(llmSlug)
		if err != nil {
			return false
		}

		var llmID uint
		var vendor string
		var dbLLM *database.LLM
		if llm, ok := llmInterface.(*database.LLM); ok {
			llmID = llm.ID
			vendor = llm.Vendor
			dbLLM = llm
		} else {
			return false
		}

		// Check for post-auth plugins
		pluginList, err := pluginManager.GetPluginsForLLM(llmID, "post_auth")
		if err != nil {
			// Not "no plugins": the request is refused (see below).
			respondPluginsUnavailable(w, r, llmSlug, vendor, "post_auth", err)
			return true
		}
		if isEmptySlice(pluginList) {
			return false // No plugins, continue
		}

		// Get canonical request ID from context (set by requestIDMiddleware)
		// This MUST exist - if it doesn't, the middleware chain is broken
		requestID := ""
		if reqID := r.Context().Value("request_id"); reqID != nil {
			requestID = reqID.(string)
		}
		if requestID == "" {
			// CRITICAL: Request ID middleware didn't run
			log.Error().Ctx(r.Context()).Msg("Request ID not found in context - requestIDMiddleware not configured")
			respondWithError(w, http.StatusInternalServerError, "Internal server error", nil)
			return true
		}

		// Create plugin context (NOW with authenticated app_id)
		// Include edge identity in metadata for plugin context
		postAuthMetadata := make(map[string]interface{})
		if serviceContainer.EdgeID != "" {
			postAuthMetadata["edge_id"] = serviceContainer.EdgeID
		}
		if serviceContainer.EdgeNamespace != "" {
			postAuthMetadata["edge_namespace"] = serviceContainer.EdgeNamespace
		}
		database.AddGovernedMetadataToContext(postAuthMetadata, dbLLM)

		pluginCtx := &interfaces.PluginContext{
			RequestID:    requestID, // Use canonical request ID from context
			LLMID:        llmID,
			LLMSlug:      llmSlug,
			Vendor:       vendor,
			RequestKind:  decisions.KindForPath(r.URL.Path),
			AppID:        appID, // AUTHENTICATED app_id available!
			UserID:       appOwner(r, appID),
			Metadata:     postAuthMetadata,
			TraceContext: make(map[string]string),
		}

		// Create enriched request. The client's X-Tyk-Project is left out
		// (ikhf): for an App key the gateway checks it against the App's
		// project only after this hook, so a plugin would see an unchecked
		// code. It stays on r for that check, as applyPluginHeaders never
		// deletes, and a value a plugin sets is checked in its place. A
		// personal key, or a token acting as its user, already has its
		// project by now: a value a plugin sets cannot change it.
		headers := pluginHeaders(r)
		endpointProjectHeader(headers, "")
		sentHeaders := maps.Clone(headers)

		bodyBytes, err := readBodyWithoutConsuming(r)
		if pluginlimits.IsRequestTooLarge(err) {
			log.Warn().Ctx(r.Context()).Err(err).Str("llm_slug", llmSlug).Msg("Request body over the plugin limit; refusing it before the post-auth plugins")
			respondPluginChainError(w, err)
			return true
		}
		// The model the request names and whether it streams, for every
		// vendor (proxy.ExchangeMetadata); hosts before 2.3 do not set them.
		// Kept on the request, so the proxy handler reuses them for the
		// response hooks rather than parse the body again (unless a plugin
		// rewrites it).
		withFields, exchange := proxy.ExchangeMetadataFor(r, vendor, bodyBytes)
		*r = *withFields
		for k, v := range exchange {
			postAuthMetadata[k] = v
		}

		// Who authenticated the request, and how (proxy.AuthIdentity). The
		// subject is set when an auth plugin said who the call is for, and
		// stays that user when the caller names another one in a hint: that
		// one is in the typed identity only.
		subject := ""
		authClaims := make(map[string]string)
		if ident := proxy.AuthIdentityFromContext(r.Context()); ident != nil {
			subject = ident.VouchedSubject()
			for k, v := range ident.Claims {
				authClaims[k] = v
			}
			authClaims["auth_method"] = ident.Method
			if ident.PluginID != 0 {
				authClaims["auth_plugin_id"] = strconv.FormatUint(uint64(ident.PluginID), 10)
			}
			// The typed identity context (EnrichedRequest.identity and
			// PluginContext.identity on the wire).
			pluginCtx.Identity = ident.Context()
		}

		// Create enriched request matching interfaces.EnrichedRequest structure
		enrichedReq := &interfaces.EnrichedRequest{
			PluginRequest: &interfaces.PluginRequest{
				Method:     r.Method,
				Path:       r.URL.Path,
				Headers:    headers,
				Body:       bodyBytes,
				RemoteAddr: clientip.FromRequest(r),
				Context:    pluginCtx,
			},
			UserID:        subject,
			AppID:         strconv.FormatUint(uint64(appID), 10), // String as per interface
			AuthClaims:    authClaims,
			Authenticated: true,
		}

		// Execute post-auth plugin chain
		result, err := pluginManager.ExecutePluginChain(llmID, "post_auth", enrichedReq, pluginCtx)
		if err != nil {
			log.Error().Ctx(r.Context()).Err(err).Msg("Post-auth plugin chain failed")
			respondPluginChainError(w, err)
			return true
		}

		// Check if plugin blocked
		if pluginResp, ok := result.(*interfaces.PluginResponse); ok {
			if pluginResp.Block {
				writeBlockedPluginResponse(w, pluginResp, isBedrockRuntimeCall(vendor, r))
				return true // Block request
			}

			// Apply modifications if the plugin modified the request
			if pluginResp.Modified {
				// Apply header modifications
				applyPluginHeaders(r.Header, sentHeaders, pluginResp.Headers)
				// Apply body modifications
				if len(pluginResp.Body) > 0 {
					*r = *proxy.KeepReceivedBody(r, bodyBytes, pluginResp.Body)
					r.Body = io.NopCloser(bytes.NewReader(pluginResp.Body))
					r.ContentLength = int64(len(pluginResp.Body))
				}
			}

			// Apply context updates (e.g., upstream_override for DLB plugin)
			if len(pluginResp.ContextUpdates) > 0 {
				ctx := r.Context()
				for key, value := range pluginResp.ContextUpdates {
					ctx = context.WithValue(ctx, key, value)
					log.Debug().Ctx(r.Context()).
						Str("key", key).
						Str("value", value).
						Msg("Applied plugin context update to request")
				}
				*r = *r.WithContext(ctx)
			}
		} else if modifiedEnrichedReq, ok := result.(*interfaces.EnrichedRequest); ok {
			// Handle EnrichedRequest from post-auth chain (new behavior for chained plugins)
			// Apply modifications from the plugin chain
			if modifiedEnrichedReq.PluginRequest != nil {
				// Apply header modifications. The chain hands back the
				// request even when no plugin changed it.
				applyPluginHeaders(r.Header, sentHeaders, modifiedEnrichedReq.PluginRequest.Headers)
				// Apply body modifications
				if len(modifiedEnrichedReq.PluginRequest.Body) > 0 {
					*r = *proxy.KeepReceivedBody(r, bodyBytes, modifiedEnrichedReq.PluginRequest.Body)
					r.Body = io.NopCloser(bytes.NewReader(modifiedEnrichedReq.PluginRequest.Body))
					r.ContentLength = int64(len(modifiedEnrichedReq.PluginRequest.Body))

					log.Debug().Ctx(r.Context()).
						Int("modified_body_len", len(modifiedEnrichedReq.PluginRequest.Body)).
						Msg("✅ Applied post-auth plugin chain modifications to request")
				}
			}
		}

		// Apply context updates from plugin context metadata (populated by plugin chain)
		if pluginCtx != nil && pluginCtx.Metadata != nil {
			ctx := r.Context()
			for key, value := range pluginCtx.Metadata {
				if strVal, ok := value.(string); ok {
					ctx = context.WithValue(ctx, key, strVal)
					log.Debug().Ctx(r.Context()).
						Str("key", key).
						Str("value", strVal).
						Msg("Applied plugin metadata to request context")
				}
			}
			*r = *r.WithContext(ctx)
		}

		return false // Continue to proxy
	}
}

// ===================================
// HELPER FUNCTIONS
// ===================================

// hookLLMLookup resolves the LLM that the three auth hooks look up on every
// /llm/ request. Each hook needs it only for the LLM's ID, vendor and
// governed metadata, and usually only to find that the LLM has no plugins,
// yet each lookup preloaded every app linked to the LLM: about a dozen
// queries per request between the three hooks. Entries are invalidated by
// any configuration write (database.GenCache).
//
// The cached LLM is stored without its Apps and Filters relations, which the
// hooks do not use, and every caller gets its own deep copy.
type hookLLMLookup struct {
	gateway services.GatewayServiceInterface
	cache   *database.GenCache[string, *database.LLM]
}

func newHookLLMLookup(sc *services.ServiceContainer) *hookLLMLookup {
	if err := database.EnsureConfigGenerationCallbacks(sc.DB); err != nil {
		log.Warn().Err(err).Msg("Could not register config generation callbacks; auth hook LLM lookups fall back to a short TTL")
	}
	return &hookLLMLookup{gateway: sc.GatewayService, cache: database.NewGenCache[string, *database.LLM]()}
}

// get returns the LLM as the hooks expect it from GetLLMBySlug: an
// interface{} holding a *database.LLM.
func (l *hookLLMLookup) get(slug string) (interface{}, error) {
	llm, err := l.cache.Load(slug, func() (*database.LLM, error) {
		v, err := l.gateway.GetLLMBySlug(slug)
		if err != nil {
			return nil, err
		}
		found, ok := v.(*database.LLM)
		if !ok {
			return nil, fmt.Errorf("unexpected LLM type %T for %q", v, slug)
		}
		trimmed := *found
		trimmed.Apps, trimmed.Filters = nil, nil
		return &trimmed, nil
	})
	if err != nil {
		return nil, err
	}
	return database.DeepCopy(llm), nil
}

// applyPluginHeaders sets the request headers a plugin changed. Plugins are
// sent only the first value of each header and hand a map back, so setting
// every key it holds would drop the later values of a repeated header
// (anthropic-beta, Accept). A key whose value is the one the plugin was sent
// is left alone; a changed or new key replaces all of that header's values.
func applyPluginHeaders(h http.Header, sent, returned map[string]string) {
	for key, value := range returned {
		old, ok := sent[key]
		if !ok {
			old, ok = sent[http.CanonicalHeaderKey(key)]
		}
		if ok && old == value {
			continue
		}
		h.Set(key, value)
	}
}

func extractLLMSlugFromPath(path string) string {
	// /llm/{mode}/{slug}/...
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) >= 3 && parts[0] == "llm" {
		return parts[2]
	}
	return ""
}

func isEmptySlice(v interface{}) bool {
	if v == nil {
		return true
	}
	if rv := reflect.ValueOf(v); rv.Kind() == reflect.Slice {
		return rv.Len() == 0
	}
	return false
}

func generateRequestID() string {
	return requestid.New()
}

// pluginHeaders is the first value of each request header, for a plugin
// request. The gateway's loopback markers are left out: plugins run as
// separate, possibly third-party processes on this host, and with the hop
// and failover tokens one could authenticate as any App on the loopback
// (midsommar-clean-55x).
func pluginHeaders(r *http.Request) map[string]string {
	h := r.Header.Clone()
	proxy.StripLoopbackHeaders(h)
	headers := make(map[string]string, len(h))
	for key, values := range h {
		if len(values) > 0 {
			headers[key] = values[0]
		}
	}
	return headers
}

// readBodyWithoutConsuming reads the body for the plugins and puts it back.
// A body over pluginlimits.MaxMsgBytes is ErrRequestTooLarge: no plugin could
// be sent it, and reading it whole would let one request hold that much
// memory on the edge several times over (edge, gRPC, plugin).
func readBodyWithoutConsuming(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	limit := int64(pluginlimits.MaxMsgBytes())
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(bodyBytes)) > limit {
		return nil, fmt.Errorf("request body over %d bytes: %w", limit, pluginlimits.ErrRequestTooLarge)
	}
	r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
	return bodyBytes, nil
}

// respondPluginChainError answers a request whose pre- or post-auth plugin
// chain failed. A request too large for a plugin (over the host's limit, or
// refused by a plugin built on an SDK before 2.3, which accepts 4 MiB) is a
// 413; anything else is a 500. Either way the request is not forwarded. The
// client is not told which plugin; the log says.
func respondPluginChainError(w http.ResponseWriter, err error) {
	if pluginlimits.IsRequestTooLarge(err) {
		respondWithError(w, http.StatusRequestEntityTooLarge, pluginlimits.ClientMessage(err), nil)
		return
	}
	respondWithError(w, http.StatusInternalServerError, "Plugin execution failed", nil)
}

// PluginLoadFailedCode is the error code of the 503 a request gets when the
// plugins of its LLM could not be loaded. Clients and tests match on it.
const PluginLoadFailedCode = "plugin_load_failed"

// respondPluginsUnavailable refuses a request whose LLM has plugins that
// could not be loaded, or whose plugin list could not be read. The request
// must not go on: the missing plugin may be the one enforcing policy (a
// firewall, a rate limiter), and running the rest of the chain without it, or
// none of it, would send upstream what it was there to stop. There is no
// setting that lets such a request through.
//
// The client gets a retryable 503 naming the LLM; which plugin and why (a
// path, a registry, a signature) is only in the log. The plugin manager logs
// that once when the failure starts or changes, so here it is at debug level.
func respondPluginsUnavailable(w http.ResponseWriter, r *http.Request, llmSlug, vendor, phase string, err error) {
	var loadErr *plugins.PluginLoadError
	if errors.As(err, &loadErr) {
		log.Debug().Ctx(r.Context()).Err(err).Str("llm_slug", llmSlug).Str("phase", phase).
			Msg("Request refused: a plugin of its LLM is not loaded")
	} else {
		log.Warn().Ctx(r.Context()).Err(err).Str("llm_slug", llmSlug).Str("phase", phase).
			Msg("Request refused: the plugins of its LLM could not be looked up")
	}

	body, _ := json.Marshal(map[string]interface{}{
		"error": map[string]string{
			"message": fmt.Sprintf("A plugin attached to LLM %q could not be loaded, so the gateway did not forward the request. Retry shortly; if this continues, ask your administrator to check the gateway's plugins.", llmSlug),
			"type":    "api_error",
			"code":    PluginLoadFailedCode,
		},
	})
	writeBlockedPluginResponse(w, &interfaces.PluginResponse{
		StatusCode: http.StatusServiceUnavailable,
		Headers: map[string]string{
			"Content-Type": "application/json",
			"Retry-After":  strconv.Itoa(int(plugins.PluginLoadRetryInterval / time.Second)),
		},
		Body: body,
	}, isBedrockRuntimeCall(vendor, r))
}

func respondWithError(w http.ResponseWriter, statusCode int, message string, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	resp := map[string]string{"error": message}
	if err != nil {
		resp["details"] = err.Error()
	}
	json.NewEncoder(w).Encode(resp)
}

// pluginFramingHeaders are headers net/http derives from the body it writes
// (or that only concern one connection). A plugin's value for them is not
// trusted: a plugin replaying a stored response, such as a cache, may carry
// another response's Content-Length, and a wrong one empties the body.
var pluginFramingHeaders = map[string]bool{
	"Content-Length":    true,
	"Transfer-Encoding": true,
	"Connection":        true,
	"Keep-Alive":        true,
	"Trailer":           true,
	"Upgrade":           true,
}

// writeBlockedPluginResponse writes the response a pre- or post-auth plugin
// answered a request with instead of letting it through.
func writeBlockedPluginResponse(w http.ResponseWriter, pluginResp *interfaces.PluginResponse, awsErrors bool) {
	statusCode := pluginResp.StatusCode
	if statusCode == 0 {
		statusCode = http.StatusForbidden
	}

	// Set headers from plugin, except the framing net/http sets from the body
	for key, value := range pluginResp.Headers {
		if pluginFramingHeaders[http.CanonicalHeaderKey(key)] {
			continue
		}
		w.Header().Set(key, value)
	}

	body := pluginResp.Body
	// An AWS SDK reads a Bedrock error's type from X-Amzn-ErrorType and its
	// text from {"message"}; a plugin's own refusal ({"error":{...}}, say)
	// left it an unknown error without the message. Unless the plugin shaped
	// it itself, a refusal on a Bedrock runtime call is put in that shape
	// (the bridges read the message from it too).
	if awsErrors && statusCode >= http.StatusBadRequest && w.Header().Get(bedrockVendor.ErrorTypeHeader) == "" {
		w.Header().Set(bedrockVendor.ErrorTypeHeader, bedrockVendor.ErrorType(statusCode))
		w.Header().Set("Content-Type", "application/json")
		body = bedrockVendor.ErrorBody(body)
	}

	w.WriteHeader(statusCode)

	if len(body) > 0 {
		w.Write(body)
	}
}

// isBedrockRuntimeCall reports whether a request to an LLM of vendor is a
// native Bedrock runtime call (/model/{id}/converse and the like), whose
// client is an AWS SDK. Bedrock's OpenAI-compatible paths are not.
func isBedrockRuntimeCall(vendor string, r *http.Request) bool {
	return vendor == string(models.BEDROCK) && requestformat.Model(vendor, r.URL.EscapedPath(), nil) != ""
}
