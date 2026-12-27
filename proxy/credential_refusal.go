package proxy

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// shouldRetryHeader is the header with which a server tells a client whether
// to repeat a request. Claude Code repeats a 401 for minutes before it asks
// its user to sign in; with "false" it asks at once. The Anthropic and OpenAI
// SDKs read it too.
const shouldRetryHeader = "X-Should-Retry"

// respondCredentialKnownBad answers 401 for a credential the gateway knows to
// be bad (missing, unknown, expired, revoked or switched off), and tells the
// client not to repeat the request. It is for LLM routes only.
//
// Every other 401 goes through respondWithError, without the header, since it
// may go away by itself: a lookup that failed, a token of an identity
// provider, an auth plugin's refusal. A new kind of 401 belongs there unless
// no repeat can succeed.
func respondCredentialKnownBad(w http.ResponseWriter, message string, err error) {
	w.Header().Set(shouldRetryHeader, "false")
	respondWithError(w, http.StatusUnauthorized, message, err, true)
}

// respondInvalidCredential answers 401 for a refused credential: as
// respondCredentialKnownBad when knownBad and r is for an LLM route, else
// without the header. A JWT is never known to be bad: an endpoint that does
// not take it as a token yet looks it up as a key.
func (cv *CredentialValidator) respondInvalidCredential(w http.ResponseWriter, r *http.Request, message string, err error, knownBad bool) {
	if knownBad && cv.isLLMRequest(r) && !tokenauth.LooksLikeJWT(r.Header.Get("Authorization")) {
		respondCredentialKnownBad(w, message, err)
		return
	}
	respondWithError(w, http.StatusUnauthorized, message, err, true)
}

// credentialKnownBad reports whether err, from looking a key or an access
// token up, is a verdict on that credential. Any error it does not know is
// not one.
func credentialKnownBad(err error) bool {
	return errors.Is(err, services.ErrCredentialKnownBad) ||
		errors.Is(err, errEmptyCredential) ||
		// Studio's own lookups.
		errors.Is(err, gorm.ErrRecordNotFound) ||
		errors.Is(err, services.ErrAccessTokenNotFound) ||
		errors.Is(err, services.ErrAccessTokenExpired)
}
