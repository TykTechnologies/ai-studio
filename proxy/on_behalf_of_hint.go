package proxy

import (
	"context"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace/declared"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// hintAppliedKey marks the context of a request whose on-behalf-of hint was
// dealt with: by this hop, or by the outer one (handoffAuth).
type hintAppliedKey struct{}

func withHintApplied(ctx context.Context) context.Context {
	return context.WithValue(ctx, hintAppliedKey{}, true)
}

// HintDenial is an on-behalf-of hint the caller may not give.
type HintDenial struct {
	Err *authidentity.Error
	// Identity is the request's, for the records: it names the hint as the
	// declared subject where the request has none of its own.
	Identity *AuthIdentity
	// Ignored: the request is served without the hint (HintIgnore).
	Ignored bool
}

// ApplyOnBehalfOfHint applies the on-behalf-of hint rules (contract R9) to
// id, the identity of an authenticated request whose Agent is resolved
// (ResolveRequestAgent). An empty mode applies none.
//
// A hint from an Agent that may assert it becomes the asserted subject. Any
// other hint, a malformed or repeated one included, is returned as a denial,
// which the caller audits and, unless it is Ignored, refuses the request
// with. An ignored one is id's declared subject when it has none. A verified
// subject always stays, and a hint never resolves to a user (R12).
func ApplyOnBehalfOfHint(mode authidentity.HintMode, h http.Header, id *AuthIdentity) *HintDenial {
	if mode == "" || id == nil {
		return nil
	}
	hint, present, valid := declared.UserIDHint(h)
	if !present {
		return nil
	}
	detail := ""
	switch {
	case !valid:
		detail = "the hint is repeated or not a valid value"
	case !id.AgentMayAssertSubject:
		detail = "the caller may not assert a subject"
	case !authidentity.SubjectPatternPermits(id.AgentSubjectPattern, hint):
		detail = "the agent may not assert this subject"
	default:
		replaced := id.OnBehalfOf()
		if id.AssertSubject(hint) {
			id.SubjectFromHint, id.HintReplaced = true, replaced
		}
		return nil
	}

	seen := *id
	if valid && (id.Subject == nil || id.Subject.ID == "") {
		seen.Subject = &authidentity.Principal{ID: hint, Verification: authidentity.VerificationDeclared}
		seen.SubjectFromHint = true
	}
	d := &HintDenial{Err: authidentity.NewError(authidentity.ErrOnBehalfOfNotPermitted, detail), Identity: &seen, Ignored: mode == authidentity.HintIgnore}
	if d.Ignored {
		id.Subject, id.SubjectFromHint = seen.Subject, seen.SubjectFromHint
	}
	return d
}

// applyOnBehalfOfHint runs ApplyOnBehalfOfHint once per request, and reports
// whether it refused the request (and has answered). postAuth calls it, so
// that a refused request reaches no plugin; Middleware does for the requests
// without post-auth plugins (tools). Nothing the rules need changes in
// between: a plugin cannot change the caller's App, actor or client.
func (cv *CredentialValidator) applyOnBehalfOfHint(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	if cv.authHooks == nil || cv.authHooks.OnBehalfOfHint == "" || r.Context().Value(hintAppliedKey{}) != nil {
		return r, false
	}
	r = r.WithContext(withHintApplied(r.Context()))
	d := ApplyOnBehalfOfHint(cv.authHooks.OnBehalfOfHint, r.Header, AuthIdentityFromContext(r.Context()))
	if d == nil {
		return r, false
	}
	cv.reportIdentityDenial(r, d.Identity, d.Err, d.Ignored)
	if d.Ignored {
		return r, false
	}
	log.Warn().Ctx(r.Context()).Str("code", d.Err.Code).Str("reason", d.Err.Detail).Uint("app_id", d.Identity.AppID).
		Msg("identity refusal")
	cv.refuseIdentity(w, r.WithContext(WithAuthIdentity(r.Context(), d.Identity)), d.Err, nil)
	return r, true
}
