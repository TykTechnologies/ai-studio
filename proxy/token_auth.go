package proxy

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
	"go.opentelemetry.io/otel/attribute"
)

// Native token auth (TAS-51): an endpoint with token
// auth on authenticates an external IdP's JWT, sent as a bearer token,
// before auth plugins and app keys. Only the Microgateway runs it
// (AuthHooks.TokenAuth); Studio's embedded gateway refuses those endpoints
// with a 503 (services.TokenAuthEndpoints). The request body is never read.

// TokenAuthOutcome is what native token auth decided.
type TokenAuthOutcome int

const (
	// TokenAuthOff: the endpoint does not have token auth on; auth plugins
	// and app keys apply as before.
	TokenAuthOff TokenAuthOutcome = iota
	// TokenAuthAccepted: the token authenticated as TokenAuthResult.AppID.
	TokenAuthAccepted
	// TokenAuthRefused: a 401 with no detail; Reason says why, in the log.
	TokenAuthRefused
	// TokenAuthAppKeys: the endpoint also accepts app keys and the
	// credential is not a JWT; the app-key path runs.
	TokenAuthAppKeys
	// TokenAuthUnavailable: token auth is on, but cannot run here; a 503.
	TokenAuthUnavailable
)

// TokenAuthResult is the outcome of AuthHooks.TokenAuth.
type TokenAuthResult struct {
	Outcome TokenAuthOutcome
	AppID   uint

	IssuerSlug string
	TenantID   string
	ClientID   string
	Subject    string // -> on_behalf_of
	Actor      string // -> acting_agent
	// Identity is the token's identity context, built by the issuer's
	// adapter (tokenauth.Result.Identity). An identity refusal of a token
	// that validated carries it too.
	Identity *authidentity.IdentityContext
	// UserID is set for a token that acts as its user (TAS-84 znqr.27,
	// identity contract R12): AppID is then the user's project member App,
	// and Project the project the request resolved to (X-Tyk-Project or
	// the user's default), as for the user's personal key.
	UserID  uint
	Project *projects.Resolution
	// ForUserID is set for a token whose client or actor is bound to an agent App
	// and whose verified subject resolved to a user (TAS-84 znqr.25): the
	// agent acts for that user. AppID stays the App the token resolved to
	// (the agent's, or its client's), which is charged; access is narrowed to the user's entitlements.
	ForUserID uint

	// Reason is a tokenauth.Reason* for a refusal, for the log, the auth
	// span and the refusal metric; never sent to the caller.
	Reason tokenauth.Reason
	// Err is the detail behind a refusal or unavailability, for the log. A
	// refusal whose Err is an *authidentity.Error is answered with its code
	// (403 agent_suspended, subject_not_provisioned) instead of a 401, and
	// one whose Err is a *projects.Error (a token acting as its user) with
	// the project refusal; services.ErrCredentialCheckUnavailable is a
	// retryable 503.
	Err error
}

// Claims set on a token-authenticated identity (besides
// authidentity.ClaimActor), for post-auth plugins and audit.
const (
	ClaimTokenIssuer   = "token_issuer"
	ClaimTokenClientID = "token_client_id"
	ClaimTokenTenantID = "token_tenant_id"
)

// Auth span attributes for native token auth.
const (
	attrAuthMethod = "aistudio.auth.method"
	attrAuthIssuer = "aistudio.auth.issuer"
	attrAuthReason = "aistudio.auth.reason"
)

// TokenAuthUnavailableMessage is the 503 body for an endpoint whose token
// auth cannot run on this gateway.
const TokenAuthUnavailableMessage = "authentication is unavailable on this gateway"

// TokenAuthAppUnreadableMessage is the 503 body when an accepted token's App
// could not be read (a database failure, not a refusal).
const TokenAuthAppUnreadableMessage = "authentication is temporarily unavailable"

// tokenAuth runs native token auth for the endpoint the request addresses.
// It reports whether it has answered the request (served or refused it);
// false means the endpoint does not have token auth on, or accepts app keys
// for a credential that is not a JWT, and authentication continues as
// before.
func (cv *CredentialValidator) tokenAuth(w http.ResponseWriter, r *http.Request, next http.Handler) bool {
	var hook func(*http.Request, AuthTarget, string) TokenAuthResult
	if cv.authHooks != nil {
		hook = cv.authHooks.TokenAuth
	}
	if hook == nil {
		return cv.tokenAuthUnsupported(w, r)
	}
	target, ok := cv.authTarget(r)
	if !ok {
		return false
	}

	res := hook(r, target, r.Header.Get("Authorization"))
	switch res.Outcome {
	case TokenAuthOff:
		return false
	case TokenAuthAppKeys:
		log.Debug().Ctx(r.Context()).Str("target_kind", target.Kind).Str("target_slug", target.Slug).
			Msg("Token auth: credential is not a JWT and the endpoint accepts app keys")
		return false
	case TokenAuthUnavailable:
		log.Error().Ctx(r.Context()).Err(res.Err).Str("target_kind", target.Kind).Str("target_slug", target.Slug).
			Msg("Token auth is on for this endpoint but cannot run on this gateway; refusing the request")
		tokenAuthSpan(r, res.IssuerSlug, "")
		respondWithError(w, http.StatusServiceUnavailable, TokenAuthUnavailableMessage, nil, false)
		return true
	case TokenAuthAccepted:
	default:
		switch refusal := ClassifyRefusal(res.Err); refusal.Kind {
		case RefusalProject:
			// Of a token acting as its user (X-Tyk-Project names a project
			// the user is not an active member of, no default project,
			// personal access off).
			tokenAuthSpan(r, res.IssuerSlug, "")
			cv.refuseProject(w, r, refusal.Project)
			return true
		case RefusalCheckUnavailable:
			// The gateway cannot tell right now whether the user's
			// membership is active (its credential list is not current), or
			// has no usable keys of the token's issuer: retryable, not a
			// refusal. The latter has a reason, and counts by it.
			tokenAuthSpan(r, res.IssuerSlug, res.Reason)
			if res.Reason != "" {
				metrics.RecordTokenAuthRefusal(r.Context(), string(res.Reason), res.IssuerSlug)
			}
			respondCredentialCheckUnavailable(w, res.Err)
			return true
		case RefusalAppInactive:
			tokenAuthSpan(r, res.IssuerSlug, "")
			respondWithError(w, http.StatusForbidden, services.AppInactiveMessage, nil, true)
			return true
		case RefusalIdentity:
			// A client bound to a suspended or revoked agent App (TAS-84
			// znqr.135), a subject with no user (subject_not_provisioned):
			// answered with its code.
			ie := refusal.Identity
			tokenAuthSpan(r, res.IssuerSlug, res.Reason)
			// A refused JWT-SVID has a token refusal's reason too.
			if res.Reason != "" {
				metrics.RecordTokenAuthRefusal(r.Context(), string(res.Reason), res.IssuerSlug)
			}
			// The client and the App it is bound to, when the gateway
			// knows them, so an admin can tell whose tokens are refused;
			// never the token.
			ev := log.Warn().Ctx(r.Context()).Str("code", ie.Code).Str("reason", ie.Detail).Str("issuer", res.IssuerSlug)
			if res.ClientID != "" {
				ev = ev.Str("client_id", res.ClientID)
			}
			if res.AppID != 0 {
				ev = ev.Uint("app_id", res.AppID)
			}
			ev.Msg("identity refusal")
			// Who the token verified as, for the span and the trace. The
			// App may be known from the binding only.
			if res.Identity != nil {
				r = r.WithContext(WithAuthIdentity(r.Context(), tokenIdentity(res.AppID, res, nil)))
			}
			if ie.AppID == 0 && res.AppID != 0 {
				ie = ie.ForApp(res.AppID)
			}
			cv.reportIdentityDenial(r, AuthIdentityFromContext(r.Context()), ie, false)
			cv.refuseIdentity(w, r, ie, nil)
			return true
		}
		cv.refuseToken(w, r, target, res.IssuerSlug, res.Reason, res.Err)
		return true
	}

	// A token authenticates; it does not authorise. The App its client is
	// bound to must exist, be active and hold what the path addresses.
	app, err := cv.service.GetAppByID(res.AppID)
	reason, unavailable := tokenAuthAppResult(app, err)
	if unavailable {
		log.Error().Ctx(r.Context()).Err(err).Uint("app_id", res.AppID).Str("issuer", res.IssuerSlug).
			Msg("Token auth: the App the client is bound to could not be read; answering 503")
		tokenAuthSpan(r, res.IssuerSlug, "")
		respondWithError(w, http.StatusServiceUnavailable, TokenAuthAppUnreadableMessage, nil, false)
		return true
	}
	if reason != "" {
		cv.refuseToken(w, r, target, res.IssuerSlug, reason, err)
		return true
	}

	claims := TokenAuthClaims(res)
	tokenAuthSpan(r, res.IssuerSlug, "")
	log.Debug().Ctx(r.Context()).Uint("app_id", app.ID).Str("issuer", res.IssuerSlug).Str("client_id", res.ClientID).
		Uint("user_id", res.UserID).Msg("Token auth: authenticated")
	id := tokenIdentity(app.ID, res, claims)
	if res.UserID != 0 {
		// The user's own access: the request is the user's, charged to the
		// project it resolved to (resolveProject keeps it).
		id.UserID = res.UserID
		project := &projects.Resolution{App: app}
		if res.Project != nil {
			project.ProjectID, project.BudgetCode = res.Project.ProjectID, res.Project.BudgetCode
		}
		r = r.WithContext(withProjectResolved(r.Context(), project))
	}
	// A token acting as its user, or an agent's token acting for one, is
	// narrowed to the user's entitlements (contract section 5).
	switch {
	case res.UserID != 0:
		id.Delegated = true
	case res.ForUserID != 0:
		id.UserID = res.ForUserID
		id.Delegated = true
	}
	cv.completeAuth(w, r, next, app, id)
	return true
}

// refuseToken answers a refused token: a 401 with no detail
// (RecordTokenAuthRefusal). A JWT gets invalid_token, whatever it was refused
// for (contract section 5).
func (cv *CredentialValidator) refuseToken(w http.ResponseWriter, r *http.Request, target AuthTarget, issuer string, reason tokenauth.Reason, err error) {
	RecordTokenAuthRefusal(r, target, issuer, reason, err)
	if tokenauth.LooksLikeJWT(r.Header.Get("Authorization")) {
		respondIdentityError(w, r, authidentity.NewError(authidentity.ErrInvalidToken, string(reason)))
		return
	}
	// A token's refusal can go away by itself (new keys, a client bound
	// meanwhile); a request without a credential cannot succeed.
	cv.respondInvalidCredential(w, r, "invalid credential", nil, reason == tokenauth.ReasonMissingCredential)
}

// RecordTokenAuthRefusal records a request native token auth refused: the
// reason in the log (field reason), on the auth span and in the refusal
// metric. Never the token. The caller answers a 401 with no detail.
func RecordTokenAuthRefusal(r *http.Request, target AuthTarget, issuer string, reason tokenauth.Reason, err error) {
	if reason == "" {
		reason = tokenauth.ReasonMalformedToken
	}
	ev := log.Info().Ctx(r.Context())
	if err != nil {
		ev = ev.Err(err)
	}
	ev.Str("reason", string(reason)).Str("issuer", issuer).
		Str("target_kind", target.Kind).Str("target_slug", target.Slug).
		Msg("Token auth refused the request")
	tokenAuthSpan(r, issuer, reason)
	metrics.RecordTokenAuthRefusal(r.Context(), string(reason), issuer)
}

// tokenAuthSpan marks the auth span as native token auth.
func tokenAuthSpan(r *http.Request, issuer string, reason tokenauth.Reason) {
	ph, _ := r.Context().Value(authPhaseKey{}).(*authPhase)
	if ph == nil {
		return
	}
	attrs := []attribute.KeyValue{attribute.String(attrAuthMethod, AuthMethodToken)}
	if issuer != "" {
		attrs = append(attrs, attribute.String(attrAuthIssuer, issuer))
	}
	if reason != "" {
		attrs = append(attrs, attribute.String(attrAuthReason, string(reason)))
	}
	ph.span.SetAttributes(attrs...)
}

// tokenAuthUnsupported is token auth on a gateway that does not run it
// (Studio's embedded gateway): an endpoint with token auth on is refused
// with a 503, never served with app keys. When the endpoints with token auth
// on cannot be read, every endpoint is. It reports whether it answered.
func (cv *CredentialValidator) tokenAuthUnsupported(w http.ResponseWriter, r *http.Request) bool {
	endpoints, ok := cv.service.(services.TokenAuthEndpoints)
	if !ok {
		return false
	}
	set, err := endpoints.EndpointsWithTokenAuth(r.Context())
	if err == nil && len(set) == 0 {
		return false
	}
	target, found := cv.authTarget(r)
	if !found {
		return false
	}
	if err == nil && !set[models.EndpointKey(target.Kind, target.ID)] {
		return false
	}
	msg := "Token auth is on for this endpoint; only Microgateways run it, so this gateway refuses the request"
	if err != nil {
		msg = "The token auth settings could not be read, so whether this endpoint uses token auth is unknown; refusing the request"
	}
	log.Warn().Ctx(r.Context()).Err(err).Str("target_kind", target.Kind).Str("target_slug", target.Slug).Msg(msg)
	respondWithError(w, http.StatusServiceUnavailable, TokenAuthUnavailableMessage, nil, false)
	return true
}

// TokenAuthAppCheck judges the App an accepted token's client is bound to,
// for every gateway path that serves a token (the proxy and the
// Microgateway's plugin endpoints): found and active, it passes (reason
// "", unavailable false); missing, it is a refusal for unknown_client;
// inactive, for app_inactive. readErr is an error reading it other than
// "not found": not a refusal, the request is answered 503 (unavailable).
func TokenAuthAppCheck(found, active bool, readErr error) (reason tokenauth.Reason, unavailable bool) {
	switch {
	case !found && readErr != nil:
		return "", true
	case !found:
		return tokenauth.ReasonUnknownClient, false
	case !active:
		return tokenauth.ReasonAppInactive, false
	}
	return "", false
}

// tokenAuthAppResult is TokenAuthAppCheck on what GetAppByID returned:
// not found (or no App with no error) is unknown_client, another error is
// unavailable.
func tokenAuthAppResult(app *models.App, err error) (reason tokenauth.Reason, unavailable bool) {
	readErr := err
	if errors.Is(err, gorm.ErrRecordNotFound) {
		readErr = nil
	}
	found := err == nil && app != nil
	return TokenAuthAppCheck(found, found && app.IsActive, readErr)
}

// TokenAuthClaims are the claims a token-authenticated identity carries,
// for post-auth plugins and audit: the issuer slug and client ID, the
// actor and tenant ID when the token names them.
func TokenAuthClaims(res TokenAuthResult) map[string]string {
	claims := map[string]string{ClaimTokenIssuer: res.IssuerSlug, ClaimTokenClientID: res.ClientID}
	if res.Actor != "" {
		claims[authidentity.ClaimActor] = res.Actor
	}
	if res.TenantID != "" {
		claims[ClaimTokenTenantID] = res.TenantID
	}
	return claims
}
