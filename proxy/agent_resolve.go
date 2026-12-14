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
	respondIdentityError(w, ie)
	return true
}

// respondIdentityError answers an identity refusal with its contract code
// only (contract section 5); a 401 invalid_token carries
// WWW-Authenticate: Bearer error="invalid_token".
func respondIdentityError(w http.ResponseWriter, ie *authidentity.Error) {
	status := ie.Status()
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Bearer error="`+ie.Code+`"`)
	}
	writeErrorResponse(w, ErrorResponse{Status: status, Message: ie.Code, Error: ie.Code}, false)
}
