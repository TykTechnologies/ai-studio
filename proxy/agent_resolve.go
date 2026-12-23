package proxy

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/rs/zerolog/log"
)

// postAuth runs AuthHooks.PostAuth on an authenticated request, and reports
// whether the request was refused (and answered). The caller goes on with the
// request it returns.
//
// The hook is the policy point, so it sees the request's Agent and agent type
// as the response hooks do (TAS-84 znqr.322), and a suspended or revoked Agent
// is refused before it. It sees them on a copy of the identity: Middleware
// resolves the original after the hook, from the headers the plugins leave,
// and checks the project, assurance, the Agent's grants and the user's
// entitlements there.
func (cv *CredentialValidator) postAuth(w http.ResponseWriter, r *http.Request, appID uint) (*http.Request, bool) {
	if cv.authHooks == nil || cv.authHooks.PostAuth == nil {
		return r, false
	}
	id := AuthIdentityFromContext(r.Context())
	if id != nil {
		seen := *id
		r = r.WithContext(WithAuthIdentity(r.Context(), &seen))
		applyIdentitySources(r, cv.agentMatcher())
		if cv.resolveAgent(w, r) {
			return r, true
		}
	}
	if runAuthHook(r, spanPostAuth, "post_auth", func() bool { return cv.authHooks.PostAuth(w, r, appID) }) {
		return r, true
	}
	if id != nil {
		r = r.WithContext(WithAuthIdentity(r.Context(), id))
	}
	return r, false
}

// resolveAgent runs AuthHooks.ResolveAgent on an authenticated request and
// reports whether it refused it (and has answered). Without the hook, or
// with no identity on the request, nothing is resolved.
func (cv *CredentialValidator) resolveAgent(w http.ResponseWriter, r *http.Request) bool {
	if cv.authHooks == nil || cv.authHooks.ResolveAgent == nil {
		return false
	}
	id := AuthIdentityFromContext(r.Context())
	if id == nil {
		return false
	}
	err := cv.authHooks.ResolveAgent(r, id)
	if err == nil {
		// The registry's agent type may disagree with a declared one.
		markIdentityConflicts(r, id)
		return false
	}
	var ie *authidentity.Error
	if !errors.As(err, &ie) {
		log.Error().Ctx(r.Context()).Err(err).Uint("app_id", id.AppID).Msg("the request's agent could not be resolved")
		respondCredentialCheckUnavailable(w, err)
		return true
	}
	log.Warn().Ctx(r.Context()).Str("code", ie.Code).Str("reason", ie.Detail).Uint("app_id", id.AppID).
		Msg("identity refusal")
	cv.refuseIdentity(w, r, ie, nil)
	return true
}
