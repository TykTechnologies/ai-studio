package proxy

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
)

// respondIdentityError answers an identity refusal with its contract code
// only (contract section 5); a 401 carries WWW-Authenticate: Bearer
// error="<code>", with acr_values for insufficient_user_authentication
// (RFC 9470). The hop span records the
// refusal (contract section 8): tyk.identity.decision=deny, the code as
// tyk.identity.deny_reason (never the detail), and the identity the request
// had established, if any. The caller logs the detail.
func respondIdentityError(w http.ResponseWriter, r *http.Request, ie *authidentity.Error) {
	identityspan.RecordDeny(hopSpan(r.Context()), AuthIdentityFromContext(r.Context()), ie)
	status := ie.Status()
	if ch := ie.Challenge(); ch != "" {
		w.Header().Set("WWW-Authenticate", ch)
	}
	writeErrorResponse(w, ErrorResponse{Status: status, Message: ie.Code, Error: ie.Code}, false)
}
