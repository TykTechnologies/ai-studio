package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref/vcsspan"
)

// Authentication methods (AuthIdentity.Method).
const (
	AuthMethodAppKey = authidentity.MethodAppKey
	AuthMethodOAuth  = authidentity.MethodOAuth
	AuthMethodPlugin = authidentity.MethodPlugin
	AuthMethodToken  = authidentity.MethodToken
)

// AuthIdentity is who authenticated a request and how. The credential
// validator puts it on the request context for every method; analytics, the
// post-auth hook and the plugins read it. It lives in pkg/authidentity so
// analytics can read it without importing the proxy.
type AuthIdentity = authidentity.Identity

// appKeyIdentity is the identity of a request authenticated by cred, an
// App's secret or a user's personal key (rule R7). The subject of a personal
// key, and of a project member App's secret, is the user it belongs to,
// verified at the key level, and the request is that user's. The actor of an
// agent App's secret is the agent. Any other App's secret is shared: no
// subject and no actor.
//
// A Microgateway's App has the kind project_member or none: its agents are
// known to the agent registry (AuthHooks.ResolveAgent, SetAgentKeyActor).
func appKeyIdentity(app *models.App, cred *models.Credential) *AuthIdentity {
	id := &AuthIdentity{Method: AuthMethodAppKey}
	id.AppID = app.ID
	id.CredentialType = authidentity.CredentialAppSecret
	if cred != nil && cred.Kind == models.CredentialKindPersonal && cred.UserID != nil && *cred.UserID != 0 {
		id.CredentialType = authidentity.CredentialAPIKey
		id.UserID = *cred.UserID
		id.Subject = studioUserSubject(*cred.UserID)
		return id
	}
	switch app.Kind {
	case models.AppKindProjectMember:
		if user := app.OwnerUserID(); user != 0 {
			id.UserID = user
			id.Subject = studioUserSubject(user)
		}
	case models.AppKindAgent:
		SetAgentKeyActor(id)
	}
	return id
}

// SetAgentKeyActor makes the App the verified actor of a request
// authenticated with the App's own secret, for an App that is an agent (rule
// R7). An agent's key proves no user, so a verified subject (a member's, of an
// App stored with the wrong kind) goes. One the agent itself stated stays: the
// agent is resolved more than once per request. It does nothing for other
// credentials.
func SetAgentKeyActor(id *AuthIdentity) {
	if id.Method != AuthMethodAppKey || id.CredentialType != authidentity.CredentialAppSecret {
		return
	}
	if id.Subject.Verified() {
		id.UserID, id.Subject = 0, nil
	}
	id.Actor = &authidentity.Principal{ID: strconv.FormatUint(uint64(id.AppID), 10), Verification: authidentity.VerificationVerified}
}

// oauthIdentity is the identity of a request authenticated by a Studio
// OAuth access token (rule R6): the consenting user is the subject,
// verified, and the OAuth client is the client.
//
// A token issued for an ID-JAG (rule R5) carries the identity the ID-JAG
// did: the subject is (its iss, sub), verified, resolved to userID (R12),
// and its act claim gives the actor and prior actors (R2). A token whose
// stored identity does not decode, or names no subject, is an error: it is
// refused rather than recorded as someone else.
//
// A token issued for a Workload Authorization Grant (TAS-154) is the agent's
// own: the actor is the WAG's (iss, sub), verified, and there is no subject
// and no user; userID is only the App's owner. One without a verified actor
// is an error.
func oauthIdentity(app *models.App, userID uint, clientID string, token *models.AccessToken) (*AuthIdentity, error) {
	id := &AuthIdentity{Method: AuthMethodOAuth}
	id.AppID = app.ID
	id.UserID = userID
	id.CredentialType = authidentity.CredentialOAuthOpaque
	id.Subject = studioUserSubject(userID)
	if clientID != "" {
		id.Client = &authidentity.Client{ID: clientID}
	}
	if token != nil && token.Grant == models.AccessTokenGrantWAG {
		return wagIdentity(id, token)
	}
	if token == nil || token.Grant != models.AccessTokenGrantIDJAG {
		return id, nil
	}
	var stored models.AccessTokenIdentity
	if err := json.Unmarshal([]byte(token.Identity), &stored); err != nil {
		return nil, fmt.Errorf("the ID-JAG token's identity does not decode: %w", err)
	}
	if !stored.Subject.Verified() {
		return nil, errors.New("the ID-JAG token's identity names no verified subject")
	}
	id.Subject = stored.Subject
	id.Actor = stored.Actor
	id.PriorActors = stored.PriorActors
	// The agent acts for the identity's user: its access is narrowed to
	// the user's entitlements (contract section 5).
	id.Delegated = true
	return id, nil
}

// wagIdentity makes id, oauthIdentity's, that of a WAG's token.
func wagIdentity(id *AuthIdentity, token *models.AccessToken) (*AuthIdentity, error) {
	var stored models.AccessTokenIdentity
	if err := json.Unmarshal([]byte(token.Identity), &stored); err != nil {
		return nil, fmt.Errorf("the WAG token's identity does not decode: %w", err)
	}
	if !stored.Actor.Verified() {
		return nil, errors.New("the WAG token's identity names no verified actor")
	}
	id.UserID, id.Subject = 0, nil
	id.Actor = stored.Actor
	return id, nil
}

// pluginIdentity is the identity of a request an auth plugin authenticated.
// The subject and actor are the typed ones the plugin returned, kept
// verified only when it was given a credential to validate
// (authidentity.FromPlugin); without typed values, the user id it returned
// and the ClaimActor claim are declared. The credential counts as a key: a
// plugin's word does not raise the assurance level.
func pluginIdentity(appID uint, result AuthResult, credential bool) *AuthIdentity {
	id := &AuthIdentity{Method: AuthMethodPlugin, PluginID: result.PluginID, PluginName: result.PluginName, Claims: result.Claims}
	id.AppID = appID
	id.CredentialType = authidentity.CredentialAPIKey
	switch {
	case result.SubjectPrincipal != nil && result.SubjectPrincipal.ID != "":
		id.Subject = authidentity.FromPlugin(result.SubjectPrincipal, credential)
	case result.Subject != "":
		id.Subject = &authidentity.Principal{ID: result.Subject, Verification: authidentity.VerificationDeclared}
	}
	switch {
	case result.Actor != nil && result.Actor.ID != "":
		id.Actor = authidentity.FromPlugin(result.Actor, credential)
	case result.Claims[authidentity.ClaimActor] != "":
		id.Actor = &authidentity.Principal{ID: result.Claims[authidentity.ClaimActor], Verification: authidentity.VerificationDeclared}
	}
	return id
}

// AppKeyIdentity, PluginIdentity and TokenIdentity are the identities of the
// Microgateway's plugin endpoints, which authenticate requests themselves: the
// same as on the other routes. An auth plugin is always given a credential
// there.
func AppKeyIdentity(app *models.App, cred *models.Credential) *AuthIdentity {
	return appKeyIdentity(app, cred)
}

func PluginIdentity(result AuthResult) *AuthIdentity {
	return pluginIdentity(result.AppID, result, true)
}

func TokenIdentity(res TokenAuthResult) *AuthIdentity {
	return tokenIdentity(res.AppID, res, TokenAuthClaims(res))
}

// tokenIdentity is the identity of a request native token auth accepted:
// the context the issuer's adapter built from the validated token (contract
// rules R2, R4), as a JWT credential (or an SVID, R10) of the App the
// client or SPIFFE ID is bound to. Without a context it has no subject and
// no actor.
func tokenIdentity(appID uint, res TokenAuthResult, claims map[string]string) *AuthIdentity {
	id := &AuthIdentity{Method: AuthMethodToken, Claims: claims}
	if res.Identity != nil {
		id.IdentityContext = *res.Identity
	}
	id.AppID = appID
	// An SVID stays one: its actor is attested (R10).
	if !id.CredentialType.SVID() {
		id.CredentialType = authidentity.CredentialJWT
	}
	return id
}

// studioUserSubject is a Studio user as a verified subject: the user id,
// with no issuer (Studio's own user registry).
func studioUserSubject(userID uint) *authidentity.Principal {
	return &authidentity.Principal{ID: strconv.FormatUint(uint64(userID), 10), Verification: authidentity.VerificationVerified}
}

// applyIdentitySources fills the authenticated request's agent_type,
// managed_policy and session_id (authidentity.Sources): from the sign-in
// token's binding (midsommar-clean-znqr.32), from the X-Tyk-Agent-Type,
// X-Tyk-Policy and X-Tyk-Session-Id headers, declared, and from the headers
// a coding agent sends by itself (agentident), detected. The Agent registry
// adds its own source. It reads headers only, never the body. A conflict between a
// verified value and a declared one is marked on the auth span (only when
// true); the full tyk.identity.* span set is midsommar-clean-znqr.17.
//
// match detects the agents; nil detects only the built-in ones. It returns the
// coding agent it detected.
func applyIdentitySources(r *http.Request, match *agentident.Matcher) agentident.Agent {
	return ApplyIdentitySources(r, AuthIdentityFromContext(r.Context()), match)
}

// ApplyIdentitySources is applyIdentitySources for id, which need not be on
// the request's context: the Microgateway's plugin endpoints use it.
func ApplyIdentitySources(r *http.Request, id *AuthIdentity, match *agentident.Matcher) agentident.Agent {
	if id == nil {
		return agentident.Agent{}
	}
	src := authidentity.Sources{Header: r.Header}
	agent := match.Detect(r.Header)
	if agent.Type != "" {
		src.Detected = &authidentity.AgentType{ID: agent.Type, Version: agent.Version}
		src.HarnessSessionID = agent.SessionID(r.Header)
	}
	if b, ok := r.Context().Value(signInBindingKey{}).(models.SignInBinding); ok {
		src.Token, src.TokenPolicy = signInSources(b)
	}
	id.ApplySources(src)
	markIdentityConflicts(r, id)
	return agent
}

// withAgentCall puts where the request belongs in its coding agent's session
// (agentident.CallFrom) on the context, and counts the agent's malformed
// headers. agent is the one match detected for the request; when it detected
// none, the client it does not recognise goes on the context instead
// (agentident.ClientFrom). What the loopback handed off wins.
//
// It runs after authentication, so on every way in, the inner hop included,
// the pre-auth, auth and post-auth hooks do not see the call.
func withAgentCall(r *http.Request, agent agentident.Agent, match *agentident.Matcher) *http.Request {
	if client, ok := r.Context().Value(handedOffClientKey{}).(agentident.Client); ok {
		return r.WithContext(agentident.WithClient(r.Context(), client))
	}
	if call, ok := r.Context().Value(handedOffCallKey{}).(*agentident.Call); ok {
		return r.WithContext(agentident.WithCall(r.Context(), call))
	}
	call := agent.Call(r.Header)
	if call == nil {
		if client, ok := match.Sight(r.Header); ok {
			return r.WithContext(agentident.WithClient(r.Context(), client))
		}
		return r
	}
	for _, header := range call.Invalid {
		metrics.RecordAgentHeaderInvalid(r.Context(), call.Agent, header)
	}
	return r.WithContext(agentident.WithCall(r.Context(), call))
}

// withVCSReference puts the repository the client says it works on on the
// context (vcsref.From), whichever client it is. What the loopback handed off
// wins: the client's headers do not reach the inner hop. A header that cannot
// be used is counted, never logged: it can hold a credential.
func withVCSReference(r *http.Request, agent agentident.Agent) *http.Request {
	if _, ok := vcsref.From(r.Context()); ok {
		return r
	}
	ref, invalid := vcsref.FromHeader(r.Header)
	for _, header := range invalid {
		metrics.RecordAgentHeaderInvalid(r.Context(), metrics.AgentTypeLabel(agent.Type), strings.ToLower(header))
	}
	if ref.Repository == "" {
		return r
	}
	return r.WithContext(vcsref.With(r.Context(), ref))
}

// reportedRepositoryOnSpan puts the repository that was reported for the call's
// session on its span, when it is known, if the call names none. The call does not
// wait. An answer that comes after the end of the span is lost.
//
// It goes nowhere else, above all not on the context: a usage record would then have
// it as said by the call, and the control plane would not look for a newer report.
func (cv *CredentialValidator) reportedRepositoryOnSpan(r *http.Request) {
	st, id := hopFrom(r.Context()), AuthIdentityFromContext(r.Context())
	if st == nil || !st.span.IsRecording() || id == nil || cv.authHooks == nil || cv.authHooks.ReportedRepository == nil {
		return
	}
	// The session has the key that it has in the call's usage record.
	rec := &models.LLMChatRecord{AppID: id.AppID, AnalyticsIdentity: models.NewAnalyticsIdentity(&id.IdentityContext)}
	rec.VCS, _ = vcsref.From(r.Context())
	if session, ok := models.ReportedSession(rec); ok {
		span := st.span
		cv.authHooks.ReportedRepository(session, func(ref vcsref.Reference) { span.SetAttributes(vcsspan.Attributes(ref)...) })
	}
}

// withVCSHandoff puts the reference the outer hop handed off on the context.
// The caller has checked that the hand-off is trusted (parseAuthHandoff).
func withVCSHandoff(r *http.Request) *http.Request {
	var ref vcsref.Reference
	if v := r.Header.Get(hdrAuthHandoffVCS); v == "" || json.Unmarshal([]byte(v), &ref) != nil {
		return r
	}
	ref, _ = vcsref.Clean(ref.Type, ref.Repository, ref.Revision) // it is clean already, unless a producer changes
	return r.WithContext(vcsref.With(r.Context(), ref))
}

// handedOffCallKey is the context key of the call the outer hop handed off,
// until withAgentCall makes it the request's.
type handedOffCallKey struct{}

// handedOffClientKey is the same for the unrecognised client.
type handedOffClientKey struct{}

// withAgentCallHandoff keeps the call, or the unrecognised client, the outer
// hop handed off for withAgentCall, and what it found for checkAgentType. The
// caller has checked that the hand-off is trusted (parseAuthHandoff).
func withAgentCallHandoff(r *http.Request) *http.Request {
	r = r.WithContext(context.WithValue(r.Context(), handedOffMismatchKey{}, r.Header.Get(hdrAuthHandoffMismatch)))
	if client, ok := agentident.ParseClient(r.Header.Get(hdrAuthHandoffClient)); ok {
		return r.WithContext(context.WithValue(r.Context(), handedOffClientKey{}, client))
	}
	v := r.Header.Get(hdrAuthHandoffAgentCall)
	if v == "" {
		return r
	}
	call := &agentident.Call{}
	if json.Unmarshal([]byte(v), call) != nil {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), handedOffCallKey{}, call))
}

// signInBindingKey is the context key of the binding of the sign-in token
// that authenticated a request (withSignInBinding).
type signInBindingKey struct{}

// withSignInBinding records the binding of a sign-in token (znqr.32) for
// applyIdentitySources. A token without one records nothing.
func withSignInBinding(ctx context.Context, b models.SignInBinding) context.Context {
	if !b.IsSet() {
		return ctx
	}
	return context.WithValue(ctx, signInBindingKey{}, b)
}

// signInSources are the verified sources a sign-in token's binding gives:
// its agent type, and the policy pack assigned when it was issued. It has
// no checksum when the hub sent none.
func signInSources(b models.SignInBinding) (*authidentity.AgentType, *authidentity.ManagedPolicy) {
	var t *authidentity.AgentType
	var p *authidentity.ManagedPolicy
	if b.AgentType != "" {
		t = &authidentity.AgentType{ID: b.AgentType}
	}
	if b.PolicyID != "" {
		p = &authidentity.ManagedPolicy{ID: b.PolicyID, Version: b.PolicyVersion, Checksum: b.PolicyChecksum}
	}
	return t, p
}

// markIdentityConflicts marks id's conflicts on the auth span, only when
// true. The request span gets them with the rest of the identity
// (identityspan.Fields), live or exported by agent tracing.
func markIdentityConflicts(r *http.Request, id *AuthIdentity) {
	if !id.AgentTypeConflict && !id.ManagedPolicyConflict {
		return
	}
	span := trace.SpanFromContext(r.Context())
	if id.AgentTypeConflict {
		span.SetAttributes(attribute.Bool(identityspan.AttrAgentTypeConflict, true))
	}
	if id.ManagedPolicyConflict {
		span.SetAttributes(attribute.Bool(identityspan.AttrManagedPolicyConflict, true))
	}
}

// WithAuthIdentity returns ctx carrying id.
func WithAuthIdentity(ctx context.Context, id *AuthIdentity) context.Context {
	return authidentity.With(ctx, id)
}

// AuthIdentityFromContext returns the identity the credential validator
// recorded, or nil.
func AuthIdentityFromContext(ctx context.Context) *AuthIdentity {
	return authidentity.From(ctx)
}

// The /ai/ -> /llm/call/ loopback hands the outer hop's identity to the inner
// hop. The endpoint the caller addressed (the /ai/ LLM or router) decided how
// the caller authenticates; the inner hop would otherwise authenticate the
// same credential again against the LLM the route picked, whose auth plugins
// may differ from the route's or be none, refusing a caller the route
// accepted (or asking a plugin a second time). Like the failover and router
// markers, the headers are trusted only with this process's token, and are
// stripped before the request leaves for the vendor.
const (
	hdrAuthHandoffApp      = "X-Tyk-Auth-App"
	hdrAuthHandoffMethod   = "X-Tyk-Auth-Method"
	hdrAuthHandoffPlugin   = "X-Tyk-Auth-Plugin"
	hdrAuthHandoffName     = "X-Tyk-Auth-Plugin-Name"
	hdrAuthHandoffIdentity = "X-Tyk-Auth-Identity"
	hdrAuthHandoffClaims   = "X-Tyk-Auth-Claims"
	// hdrAuthHandoffDelegated carries Identity.Delegated: the inner hop
	// narrows to the user's entitlements as the outer hop did.
	hdrAuthHandoffDelegated = "X-Tyk-Auth-Delegated"
	// hdrAuthHandoffHint is there with Identity.SubjectFromHint, and holds
	// HintReplaced as JSON.
	hdrAuthHandoffHint = "X-Tyk-Auth-Subject-Hint"
	// hdrAuthHandoffAgentCall carries the outer request's agentident.Call:
	// the harness's own headers do not reach the inner hop.
	hdrAuthHandoffAgentCall = "X-Tyk-Auth-Agent-Call"
	// hdrAuthHandoffClient carries its agentident.Client.
	hdrAuthHandoffClient = "X-Tyk-Auth-Agent-Client"
	// hdrAuthHandoffMismatch carries its agentident.MismatchFrom.
	hdrAuthHandoffMismatch = "X-Tyk-Auth-Agent-Mismatch"
	// hdrAuthHandoffVCS carries its vcsref.Reference, as cleaned.
	hdrAuthHandoffVCS = "X-Tyk-Auth-Vcs"
)

// authHandoffHeaders adds the hand-off for the identity on ctx to h, and
// reports whether there was one.
func authHandoffHeaders(ctx context.Context, h http.Header) bool {
	id := AuthIdentityFromContext(ctx)
	if id == nil || id.AppID == 0 {
		return false
	}
	h.Set(hdrAuthHandoffApp, strconv.FormatUint(uint64(id.AppID), 10))
	h.Set(hdrAuthHandoffMethod, id.Method)
	h.Set(hdrAuthHandoffPlugin, strconv.FormatUint(uint64(id.PluginID), 10))
	setIfNotEmpty(h, hdrAuthHandoffName, id.PluginName)
	if b, err := json.Marshal(id.IdentityContext); err == nil {
		h.Set(hdrAuthHandoffIdentity, string(b))
	}
	if len(id.Claims) > 0 {
		if b, err := json.Marshal(id.Claims); err == nil {
			h.Set(hdrAuthHandoffClaims, string(b))
		}
	}
	if id.Delegated {
		h.Set(hdrAuthHandoffDelegated, "1")
	}
	if id.SubjectFromHint {
		if b, err := json.Marshal(id.HintReplaced); err == nil {
			h.Set(hdrAuthHandoffHint, string(b))
		}
	}
	if call := agentident.CallFrom(ctx); call != nil {
		if b, err := json.Marshal(call); err == nil {
			h.Set(hdrAuthHandoffAgentCall, string(b))
		}
	}
	if client, ok := agentident.ClientFrom(ctx); ok {
		h.Set(hdrAuthHandoffClient, client.String())
	}
	setIfNotEmpty(h, hdrAuthHandoffMismatch, agentident.MismatchFrom(ctx))
	if ref, ok := vcsref.From(ctx); ok {
		if b, err := json.Marshal(ref); err == nil {
			h.Set(hdrAuthHandoffVCS, string(b))
		}
	}
	return true
}

// parseAuthHandoff reads a trusted hand-off off the inner-hop request.
// Anything untrusted is ignored, and the request authenticates as usual.
func (p *Proxy) parseAuthHandoff(r *http.Request) (*AuthIdentity, bool) {
	raw := r.Header.Get(hdrAuthHandoffApp)
	if raw == "" || !p.tokenMatches(r) {
		return nil, false
	}
	appID, err := strconv.ParseUint(raw, 10, 32)
	if err != nil || appID == 0 {
		return nil, false
	}
	pluginID, _ := strconv.ParseUint(r.Header.Get(hdrAuthHandoffPlugin), 10, 32)
	id := &AuthIdentity{
		Method:     r.Header.Get(hdrAuthHandoffMethod),
		PluginID:   uint(pluginID),
		PluginName: r.Header.Get(hdrAuthHandoffName),
	}
	if c := r.Header.Get(hdrAuthHandoffIdentity); c != "" {
		// A context that does not parse is no hand-off: without the agent
		// it names, the inner hop would not narrow to the agent's grants.
		if err := json.Unmarshal([]byte(c), &id.IdentityContext); err != nil {
			return nil, false
		}
	}
	id.AppID = uint(appID)
	if c := r.Header.Get(hdrAuthHandoffClaims); c != "" {
		_ = json.Unmarshal([]byte(c), &id.Claims)
	}
	id.Delegated = r.Header.Get(hdrAuthHandoffDelegated) != ""
	if v := r.Header.Get(hdrAuthHandoffHint); v != "" {
		id.SubjectFromHint = true
		if err := json.Unmarshal([]byte(v), &id.HintReplaced); err != nil {
			return nil, false
		}
	}
	return id, true
}

// stripAuthHandoffHeaders removes the hand-off before a request leaves for
// the vendor, and from requests that did not come over the loopback.
func stripAuthHandoffHeaders(h http.Header) {
	h.Del(hdrAuthHandoffApp)
	h.Del(hdrAuthHandoffMethod)
	h.Del(hdrAuthHandoffPlugin)
	h.Del(hdrAuthHandoffName)
	h.Del(hdrAuthHandoffIdentity)
	// The subject's header before the whole context was handed off; still
	// stripped so a client cannot pass it upstream.
	h.Del("X-Tyk-Auth-Subject")
	h.Del(hdrAuthHandoffClaims)
	h.Del(hdrAuthHandoffDelegated)
	h.Del(hdrAuthHandoffHint)
	h.Del(hdrAuthHandoffAgentCall)
	h.Del(hdrAuthHandoffClient)
	h.Del(hdrAuthHandoffMismatch)
	h.Del(hdrAuthHandoffVCS)
}
