package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	bedrockVendor "github.com/TykTechnologies/midsommar/v2/vendors/bedrock"
)

// The gateway side of a coding agent's own login (TAS-84 znqr.34). Claude
// Code signed in at {studio}/x/claude-code sends its model calls there too:
// POST /x/claude-code/v1/messages and GET /x/claude-code/v1/models, with a
// bare model name and no LLM slug (ANTHROPIC_BASE_URL is ignored after a
// gateway login; seen on 2.1.355). The customer's ingress routes /x/*/v1/* to
// a Microgateway and the rest of /x/ to Studio.
//
// Like the unified router, this only routes: it picks the LLM among those of
// the token's App and rewrites the request to that LLM's own endpoint
// (/llm/call/ or, for Bedrock, /anthropic/), where authentication, access,
// budgets, filters and analytics run as for any other request. Nothing it
// reads here grants anything. A request it cannot route is answered behind
// the same authentication.

// splitSignInPath splits /x/{agent-type}/{rest}. ok is false when the path
// names no agent type.
func splitSignInPath(path string) (agentType, rest string, ok bool) {
	tail, found := strings.CutPrefix(path, models.SignInPathPrefix+"/")
	if !found {
		return "", "", false
	}
	slug, rest, _ := strings.Cut(tail, "/")
	agentType, ok = models.AgentTypeFromSlug(slug)
	return agentType, rest, ok
}

const (
	signInMessagesEndpoint = "v1/messages"
	signInModelsEndpoint   = "v1/models"
)

// isSignInIngressPath reports whether path is one signInIngress serves.
func isSignInIngressPath(path string) bool {
	_, rest, ok := splitSignInPath(path)
	return ok && (rest == signInMessagesEndpoint || rest == signInModelsEndpoint)
}

// signInIngress serves the sign-in clients' LLM paths in front of next, the
// proxy's handler. Without sign-in tokens on LLM routes (Studio's embedded
// gateway) there is no such ingress.
func (p *Proxy) signInIngress(next http.Handler) http.Handler {
	modelList := p.credValidator.Middleware(http.HandlerFunc(p.handleSignInModels))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.credValidator.signInTokensOnLLMRoutes || !strings.HasPrefix(r.URL.Path, models.SignInPathPrefix+"/") {
			next.ServeHTTP(w, r)
			return
		}
		agentType, endpoint, ok := splitSignInPath(r.URL.Path)
		if !ok {
			respondWithAnthropicError(w, http.StatusNotFound, "not_found_error", "not found")
			return
		}
		if !isSignInIngressPath(r.URL.Path) {
			if strings.HasPrefix(endpoint, "v1/") {
				respondWithAnthropicError(w, http.StatusNotFound, "not_found_error", "not found")
				return
			}
			// Studio's path, routed here by mistake. Not a 404: Claude Code
			// takes that from managed/settings as "no policy" and runs
			// without the one it had.
			respondWithAnthropicError(w, http.StatusMisdirectedRequest, "invalid_request_error",
				"this path is served by AI Studio, not the gateway; route only "+models.SignInPathPrefix+"/*/v1/* to the gateway")
			return
		}
		method := http.MethodGet
		if endpoint == signInMessagesEndpoint {
			method = http.MethodPost
		}
		if r.Method != method {
			w.Header().Set("Allow", method)
			respondWithAnthropicError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
			return
		}
		// Only a sign-in token of the path's agent type. Checked before the
		// body is read.
		token, err := p.signInTokenOf(r, agentType)
		if errors.Is(err, services.ErrCredentialCheckUnavailable) {
			log.Warn().Ctx(r.Context()).Err(err).Msg("Sign-in token could not be checked; answering 503")
			respondWithIngressRefusal(w, &ingressRefusal{http.StatusServiceUnavailable, "the gateway cannot check credentials right now; retry shortly"})
			return
		}
		if token == nil {
			p.credValidator.respondInvalidCredential(w, r, invalidBearerMessage, nil, credentialKnownBad(err))
			return
		}
		app, err := p.signInApp(token)
		if err != nil {
			log.Warn().Ctx(r.Context()).Err(err).Msg("The App of a sign-in token could not be read; answering 503")
			respondWithIngressRefusal(w, authenticationUnreadable)
			return
		}
		r = r.WithContext(context.WithValue(r.Context(), signInLookupKey{}, &signInLookup{
			bearer: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), token: token, app: app}))
		if endpoint == signInModelsEndpoint {
			modelList.ServeHTTP(w, r)
			return
		}
		refusal := p.routeSignInMessages(r)
		if refusal == nil {
			next.ServeHTTP(w, r)
			return
		}
		// Behind authentication, so only a caller the gateway would serve
		// learns what its App holds.
		p.credValidator.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			respondWithIngressRefusal(w, refusal)
		})).ServeHTTP(w, r)
	})
}

// signInLookup is what signInIngress read to route a request, in the
// request's context, so that authentication does not read it again. It saves
// the reads only: CredentialValidator makes every check on the token and the
// App. signInIngress sets it, and accessTokenInAPIKey.
type signInLookup struct {
	bearer string
	token  *models.AccessToken
	app    *models.App // nil when the token has none
}

type signInLookupKey struct{}

// accessToken returns the access token that bearer is: the one signInIngress
// read when it is the same bearer (a pre-auth hook may have changed the
// header since), else from the service.
func (cv *CredentialValidator) accessToken(r *http.Request, bearer string) (*models.AccessToken, error) {
	if l, _ := r.Context().Value(signInLookupKey{}).(*signInLookup); l != nil && l.bearer == bearer {
		return l.token, nil
	}
	return cv.service.GetValidAccessTokenByToken(bearer)
}

// tokenApp returns the App token is bound to (AppID is set): the one
// signInIngress read for this very token, else from the service.
func (cv *CredentialValidator) tokenApp(r *http.Request, token *models.AccessToken) (*models.App, error) {
	if l, _ := r.Context().Value(signInLookupKey{}).(*signInLookup); l != nil && l.token == token && l.app != nil {
		return l.app, nil
	}
	return cv.service.GetAppByID(*token.AppID)
}

// signInTokenOf is the request's bearer when it is a valid sign-in token
// bound to agentType, else nil, with the error of its lookup, if any.
// services.ErrCredentialCheckUnavailable means this gateway does not hold the
// token and could not ask the control plane: not a refusal, which would have
// the agent ask its user to sign in again.
func (p *Proxy) signInTokenOf(r *http.Request, agentType string) (*models.AccessToken, error) {
	bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok {
		return nil, errEmptyCredential
	}
	token, err := p.gatewayService.GetValidAccessTokenByToken(bearer)
	if err != nil {
		return nil, err
	}
	if token == nil || token.AgentType != agentType {
		return nil, nil
	}
	return token, nil
}

// signInApp is the App token is bound to; nil when there is none (any more),
// which authentication refuses. An error means it could not be read: like a
// token that cannot be checked, not a refusal.
func (p *Proxy) signInApp(token *models.AccessToken) (*models.App, error) {
	if token.AppID == nil {
		return nil, nil
	}
	app, err := p.gatewayService.GetAppByID(*token.AppID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return app, err
}

// ingressRefusal is why a Messages request could not be routed.
type ingressRefusal struct {
	status  int
	message string
}

func respondWithIngressRefusal(w http.ResponseWriter, refusal *ingressRefusal) {
	if refusal.status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", credentialCheckRetryAfter)
	}
	respondWithAnthropicError(w, refusal.status, anthropicErrorTypeFor(refusal.status), refusal.message)
}

// authenticationUnreadable refuses a request for which the token's App or an
// LLM's authentication settings could not be read.
var authenticationUnreadable = &ingressRefusal{http.StatusServiceUnavailable, "authentication is unavailable, retry shortly"}

// routeSignInMessages rewrites r to the endpoint of the one LLM of the
// token's App that serves the requested model. The App is the one in r's
// signInLookup.
func (p *Proxy) routeSignInMessages(r *http.Request) *ingressRefusal {
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return &ingressRefusal{http.StatusRequestEntityTooLarge, "request body too large"}
		}
		return &ingressRefusal{http.StatusBadRequest, "failed to read request body"}
	}
	// RawMessage: every field but the model is forwarded as sent.
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return &ingressRefusal{http.StatusBadRequest, "invalid request body"}
	}
	var requested string
	if err := json.Unmarshal(fields["model"], &requested); err != nil || requested == "" {
		return &ingressRefusal{http.StatusBadRequest, "model is required"}
	}

	routes := p.signInRoutes(r)
	model, named := requested, false
	// "slug/model", as on the unified router, names the LLM. A prefix that
	// is no LLM of the App is part of the model name (a Bedrock ARN).
	if slug, bare, err := ParseUnifiedModel(requested); err == nil {
		for _, rt := range routes {
			if rt.slug == slug {
				routes, model, named = []signInRoute{rt}, bare, true
				break
			}
		}
	}
	serving := routesServing(routes, model)
	matches, err := p.openToSignIn(r, serving)
	if err != nil {
		return authenticationUnreadable
	}
	matches = preferNamed(matches)
	switch len(matches) {
	case 1:
	case 0:
		if len(serving) > 0 {
			return &ingressRefusal{http.StatusForbidden, fmt.Sprintf(
				"the LLM of your App that serves model %q does not accept sign-in tokens; choose another model, or ask your administrator", requested)}
		}
		return &ingressRefusal{http.StatusForbidden, fmt.Sprintf(
			"no Anthropic or Bedrock LLM of your App serves model %q; choose a model your App allows, or ask your administrator to allow this one", requested)}
	default:
		choices := make([]string, len(matches))
		for i, rt := range matches {
			choices[i] = rt.slug + "/" + model
		}
		return &ingressRefusal{http.StatusBadRequest, fmt.Sprintf(
			"several LLMs of your App serve model %q; name one: %s", requested, strings.Join(choices, ", "))}
	}

	if named {
		// The endpoints take the vendor's own model name.
		if fields["model"], err = json.Marshal(model); err == nil {
			body, err = json.Marshal(fields)
		}
		if err != nil {
			return &ingressRefusal{http.StatusBadRequest, "invalid request body"}
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		r.Header.Del("Content-Length")
	}
	base := "/llm/call/"
	if matches[0].conf.Vendor == models.BEDROCK {
		base = "/anthropic/"
	}
	r.URL.Path, r.URL.RawPath = base+matches[0].slug+"/v1/messages", ""
	return nil
}

// signInRoute is an LLM that serves the Anthropic Messages API.
type signInRoute struct {
	slug string
	conf *models.LLM
}

// signInRoutes is messagesRoutes of the App signInIngress read: none without
// one; authentication says why.
func (p *Proxy) signInRoutes(r *http.Request) []signInRoute {
	l, _ := r.Context().Value(signInLookupKey{}).(*signInLookup)
	if l == nil || l.app == nil {
		return nil
	}
	return p.messagesRoutes(l.app)
}

// messagesRoutes lists, by slug, the LLMs app holds that serve the Anthropic
// Messages API: Anthropic ones, and Bedrock ones through the bridge.
func (p *Proxy) messagesRoutes(app *models.App) []signInRoute {
	p.mu.RLock()
	defer p.mu.RUnlock()
	var routes []signInRoute
	for slug, conf := range p.llms {
		if (conf.Vendor == models.ANTHROPIC || conf.Vendor == models.BEDROCK) && appHoldsLLM(app, conf.ID) {
			routes = append(routes, signInRoute{slug, conf})
		}
	}
	sort.Slice(routes, func(i, j int) bool { return routes[i].slug < routes[j].slug })
	return routes
}

// openToSignIn leaves out the LLMs whose endpoint refuses sign-in tokens.
func (p *Proxy) openToSignIn(r *http.Request, routes []signInRoute) ([]signInRoute, error) {
	var open []signInRoute
	for _, rt := range routes {
		refuses, err := p.credValidator.refusesSignInTokens(r, AuthTarget{Kind: AuthTargetLLM, ID: rt.conf.ID, Slug: rt.slug})
		if err != nil {
			log.Warn().Ctx(r.Context()).Err(err).Str("llm", rt.slug).
				Msg("Whether an LLM accepts sign-in tokens could not be read; answering 503")
			return nil, err
		}
		if !refuses {
			open = append(open, rt)
		}
	}
	return open, nil
}

func routesServing(routes []signInRoute, model string) []signInRoute {
	var out []signInRoute
	for _, rt := range routes {
		if servesMessagesModel(rt.conf, model) {
			out = append(out, rt)
		}
	}
	return out
}

// answersAnyModel reports whether conf's endpoint answers whatever model it is
// asked for with its default one (resolveAnthropicModelID).
func answersAnyModel(conf *models.LLM) bool {
	return conf.Vendor == models.BEDROCK && len(conf.SelectableModels) == 0
}

// preferNamed narrows the routes that serve a model to those that serve it as
// named: an LLM that answers any model is chosen only when it is all there is.
func preferNamed(serving []signInRoute) []signInRoute {
	var named []signInRoute
	for _, rt := range serving {
		if !answersAnyModel(rt.conf) {
			named = append(named, rt)
		}
	}
	if len(named) == 0 {
		return serving
	}
	return named
}

// servesMessagesModel reports whether conf's endpoint would accept model:
// its allowed_models, or on the Bedrock bridge the rule of
// resolveAnthropicModelID.
func servesMessagesModel(conf *models.LLM, model string) bool {
	if conf.Vendor != models.BEDROCK {
		return NewModelValidator(conf.AllowedModels).IsModelAllowed(model)
	}
	if !answersAnyModel(conf) {
		return slices.Contains(anthropicSelectableModels(conf), model)
	}
	id := bedrockVendor.GetModelID(conf, "")
	return id != "" && NewModelValidator(conf.AllowedModels).IsModelAllowed(id)
}

// plainModelName matches an allowed_models entry that is a model name rather
// than a pattern.
var plainModelName = regexp.MustCompile(`^[A-Za-z0-9._:/-]+$`)

// messagesModels lists the models conf is known to serve: the Bedrock
// bridge's own list, or the default model and the allowed models that are
// names.
func messagesModels(conf *models.LLM) []string {
	if conf.Vendor == models.BEDROCK {
		if len(conf.SelectableModels) > 0 {
			return anthropicSelectableModels(conf)
		}
		return []string{bedrockVendor.GetModelID(conf, "")}
	}
	return append([]string{conf.DefaultModel}, conf.AllowedModels...)
}

// handleSignInModels serves GET /x/{agent-type}/v1/models, behind the
// credential middleware: the models of the App's LLMs, each under the name
// that POST /x/{agent-type}/v1/messages routes to it: "slug/model" when the
// bare name is ambiguous or goes to another LLM. LLMs the acting agent or the
// user it acts for does not hold (extraHolders) are left out.
func (p *Proxy) handleSignInModels(w http.ResponseWriter, r *http.Request) {
	app, _ := r.Context().Value("app").(*models.App)
	if app == nil {
		respondWithError(w, http.StatusUnauthorized, invalidBearerMessage, nil, true)
		return
	}
	routes, err := p.openToSignIn(r, p.messagesRoutes(app))
	if err != nil {
		respondWithIngressRefusal(w, authenticationUnreadable)
		return
	}
	var entries []AnthropicModelListEntry
	seen := map[string]bool{}
	others := extraHolders(r.Context())
	for _, rt := range routes {
		if slices.ContainsFunc(others, func(h grantHolder) bool { return !h.holdsLLM(rt.conf.ID) }) {
			continue
		}
		for _, m := range messagesModels(rt.conf) {
			if !plainModelName.MatchString(m) || !servesMessagesModel(rt.conf, m) {
				continue
			}
			id := m
			if chosen := preferNamed(routesServing(routes, m)); len(chosen) != 1 || chosen[0].slug != rt.slug {
				id = rt.slug + "/" + m
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			entries = append(entries, AnthropicModelListEntry{Type: "model", ID: id, DisplayName: rt.conf.Name + " — " + m})
		}
	}
	writeAnthropicModelList(w, entries)
}
