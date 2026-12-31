package proxy

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/rs/zerolog/log"
)

// postAuth runs AuthHooks.PostAuth on an authenticated request, and reports
// whether the request was refused (and answered). The caller goes on with the
// request it returns.
//
// The hook is the policy point, so it sees the request's Agent and agent type
// as the response hooks do (TAS-84 znqr.322), and a suspended or revoked Agent
// is refused before it, as is an on-behalf-of hint that is not permitted.
// It sees them on a copy of the identity, of which only the hint's subject
// stays: Middleware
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
		match := cv.agentMatcher()
		agent := applyIdentitySources(r, match)
		if cv.resolveAgent(w, r) {
			return r, true
		}
		var refused bool
		if r, refused = cv.applyOnBehalfOfHint(w, r); refused {
			return r, true
		}
		id.Subject, id.SubjectFromHint, id.HintReplaced = seen.Subject, seen.SubjectFromHint, seen.HintReplaced
		r = cv.p.downgrade(w, r, agent, match) // the hook judges the model that is served
	}
	if runAuthHook(r, spanPostAuth, "post_auth", func() bool { return cv.authHooks.PostAuth(w, r, appID) }) {
		return r, true
	}
	if id != nil {
		r = r.WithContext(WithAuthIdentity(r.Context(), id))
	}
	return r, false
}

// ResolveRequestAgent puts the Agent of an authenticated request on id, with
// resolve (AuthHooks.ResolveAgent). It returns the refusal of a suspended or
// revoked one, an *authidentity.Error; any other error means that the check
// could not run. The Microgateway's plugin endpoints use it too.
func ResolveRequestAgent(r *http.Request, id *AuthIdentity, resolve func(*http.Request, *AuthIdentity) error) error {
	if err := resolve(r, id); err != nil {
		return err
	}
	// The registry's agent type may disagree with a declared one.
	markIdentityConflicts(r, id)
	return nil
}

// CheckAgent applies, once the request's project is resolved, what its Agent
// (ResolveRequestAgent) demands of it, in the order of the LLM routes: the
// Agent's minimum assurance, then the App of an acting agent that is not the
// request's own. It returns that App, nil for none, and the caller holds the
// request to its grants. app reads an App. The error is a refusal
// (ClassifyRefusal); one that is none of those means that the check could not
// run.
//
// It is for the Microgateway's plugin endpoints. Middleware runs the same two
// checks in its own steps: enforceIdentityRequirements, with the target's
// requirements, and enforceAgentGrants.
func CheckAgent(id *AuthIdentity, app func(id uint) (*models.App, error)) (*models.App, error) {
	if ie := checkRequirements(id); ie != nil {
		return nil, ie
	}
	return actingAgentApp(id, app)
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
	err := ResolveRequestAgent(r, id, cv.authHooks.ResolveAgent)
	if err == nil {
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
