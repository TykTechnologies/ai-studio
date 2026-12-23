package proxy

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/rs/zerolog/log"
)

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
