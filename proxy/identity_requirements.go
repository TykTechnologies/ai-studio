package proxy

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/rs/zerolog/log"
)

// enforceIdentityRequirements applies the identity requirements of what the
// request reaches (contract section 5, TAS-123) once the caller is
// authenticated and its Agent resolved, and reports whether it refused the
// request (and has answered). Two sets apply, each in full:
//
//   - the resolved Agent's own min_assurance (the agent App's);
//   - the LLM's or datasource's requirements. A route (/ai/) that names an
//     LLM is checked here; one that names a router is checked on the inner
//     hop, against the LLM the router or failover actually chose (the
//     loopback runs this middleware again).
//
// authidentity.Enforce never ignores a requirement: without the Enterprise
// enforcer, a resource that has any is refused.
func (cv *CredentialValidator) enforceIdentityRequirements(w http.ResponseWriter, r *http.Request) bool {
	id := AuthIdentityFromContext(r.Context())
	var target []authidentity.Requirements
	if res, ok := cv.targetRequirements(targetFromPath(r.URL.Path)); ok {
		target = append(target, res)
	}
	ie := checkRequirements(id, target...)
	if ie == nil {
		return false
	}
	ev := log.Warn().Ctx(r.Context()).Str("code", ie.Code).Str("reason", ie.Detail)
	if id != nil {
		ev = ev.Uint("app_id", id.AppID)
	}
	ev.Msg("identity requirements refused the request")
	cv.reportIdentityDenial(r, id, ie, false)
	cv.refuseIdentity(w, r, ie, nil)
	return true
}

// checkRequirements holds id to its Agent's own min_assurance, then to the
// target's requirements, and returns the first refusal.
func checkRequirements(id *AuthIdentity, target ...authidentity.Requirements) *authidentity.Error {
	var c *authidentity.IdentityContext
	var agentMin authidentity.Assurance
	if id != nil {
		c = &id.IdentityContext
		agentMin = id.AgentMinAssurance
	}
	for _, req := range append([]authidentity.Requirements{{MinAssurance: agentMin}}, target...) {
		if ie := authidentity.Enforce(req, c); ie != nil {
			return ie
		}
	}
	return nil
}

// reportIdentityDenial tells AuthHooks.IdentityDenied of a refusal the audit
// trail records (identityaudit.Audited). A path that names no resource this
// gateway has is reported without one: the caller chose it. ignored says the
// request is served all the same (identityaudit.Denial.Ignored).
func (cv *CredentialValidator) reportIdentityDenial(r *http.Request, id *AuthIdentity, ie *authidentity.Error, ignored bool) {
	if cv.authHooks == nil || cv.authHooks.IdentityDenied == nil || !identityaudit.Audited(ie.Code) {
		return
	}
	var c *authidentity.IdentityContext
	if id != nil {
		c = &id.IdentityContext
	}
	d := identityaudit.New(r.Context(), ie, c)
	d.Ignored = ignored
	if t, ok := cv.authTarget(r); ok {
		d.ResourceType, d.ResourceID = t.Kind, t.ID
	}
	cv.authHooks.IdentityDenied(d)
}

// targetRequirements are the identity requirements of the LLM or datasource
// t names, if it names one.
func (cv *CredentialValidator) targetRequirements(t gatewayTarget) (authidentity.Requirements, bool) {
	switch t.kind {
	case targetLLM, targetRoute:
		if llm, ok := cv.p.GetLLM(t.slug); ok && llm != nil {
			return llm.IdentityRequirementsCheck(), true
		}
	case targetDatasource:
		if ds, ok := cv.p.GetDatasource(t.slug); ok && ds != nil {
			return ds.IdentityRequirementsCheck(), true
		}
	}
	return authidentity.Requirements{}, false
}
