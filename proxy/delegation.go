package proxy

import (
	"context"
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/delegation"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/rs/zerolog/log"
)

// The delegation policy (contract section 5, TAS-84 znqr.25): a request an
// agent makes for a user (authidentity.Identity.Delegated) reaches only
// what both the App and the user may: the App's grants, by the rules every
// request follows (targetAllowed, authorizeToolAccess), and the user's
// entitlements by the same rules (entitledHolder). Refused, it is a 403
// subject_not_entitled; the client gets the code, the log and the auth
// span the detail.

// grantHolder is what the access rules ask of whoever holds grants: an App
// (appHolder) or the user an agent acts for (entitledHolder).
type grantHolder interface {
	holdsLLM(id uint) bool
	holdsDatasource(id uint) bool
	holdsRouter(ref RouterRef) bool
}

// appHolder is an App's grants; a nil App holds nothing.
type appHolder struct{ app *models.App }

func (h appHolder) holdsLLM(id uint) bool          { return appHoldsLLM(h.app, id) }
func (h appHolder) holdsDatasource(id uint) bool   { return appHoldsDatasource(h.app, id) }
func (h appHolder) holdsRouter(ref RouterRef) bool { return appHoldsRouter(h.app, ref) }

// entitledHolder is a user's entitlements; nil holds nothing.
type entitledHolder struct{ e *delegation.Entitlements }

func (h entitledHolder) holdsLLM(id uint) bool        { return h.e.HasLLM(id) }
func (h entitledHolder) holdsDatasource(id uint) bool { return h.e.HasDatasource(id) }
func (h entitledHolder) holdsRouter(ref RouterRef) bool {
	switch ref.Kind {
	case RouterKindModel:
		return h.e.HasModelRouter(ref.ID)
	case RouterKindSemantic:
		return h.e.HasSemanticRouter(ref.ID)
	}
	return false
}

// delegatedEntitlementsKey is the context key of the entitlements a
// delegated request is narrowed to (enforceDelegation), for the router.
type delegatedEntitlementsKey struct{}

// delegatedEntitlementsFrom returns the entitlements the request is
// narrowed to, if it is delegated.
func delegatedEntitlementsFrom(ctx context.Context) (*delegation.Entitlements, bool) {
	e, ok := ctx.Value(delegatedEntitlementsKey{}).(*delegation.Entitlements)
	return e, ok
}

// errNoEntitlementsSource: the gateway's service cannot give users'
// entitlements, so a delegated request cannot be checked.
var errNoEntitlementsSource = errors.New("this gateway cannot read users' entitlements")

// DelegationUnavailableMessage is the 503 body when a delegated request's
// user entitlements could not be read.
const DelegationUnavailableMessage = "authorization is temporarily unavailable"

// enforceDelegation applies the delegation policy to an authenticated
// request whose App already holds what it reaches. It reports whether it
// refused the request (and has answered); otherwise it returns the request
// carrying the user's entitlements for the router (resolveRoute).
func (cv *CredentialValidator) enforceDelegation(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	id := AuthIdentityFromContext(r.Context())
	if id == nil || !id.Delegated {
		return r, false
	}
	var e *delegation.Entitlements
	err := errNoEntitlementsSource
	if src, ok := cv.service.(services.UserEntitlementsSource); ok && id.UserID != 0 {
		e, err = src.UserEntitlements(r.Context(), id.UserID)
	} else if ok {
		err = nil // no user: entitled to nothing
	}
	if err != nil {
		log.Error().Ctx(r.Context()).Err(err).Uint("app_id", id.AppID).Uint("user_id", id.UserID).
			Msg("Delegation: the user's entitlements could not be read; answering 503")
		respondWithError(w, http.StatusServiceUnavailable, DelegationUnavailableMessage, nil, false)
		return r, true
	}
	if e == nil {
		e = &delegation.Entitlements{}
	}
	if kind, what, ok := cv.entitled(r, e); !ok {
		log.Warn().Ctx(r.Context()).Str("code", authidentity.ErrSubjectNotEntitled).
			Uint("app_id", id.AppID).Uint("user_id", id.UserID).Str("target_kind", kind).Str("target", what).
			Msg("Delegation: the user the agent acts for is not entitled to the target")
		cv.refuseIdentity(w, r, authidentity.NewError(authidentity.ErrSubjectNotEntitled,
			"the user is not entitled to "+kind+" '"+what+"'"), nil)
		return r, true
	}
	return r.WithContext(context.WithValue(r.Context(), delegatedEntitlementsKey{}, e)), false
}

// entitled reports whether e entitles to what the request reaches: the
// tool, or the LLM, datasource or route the path names, by the rules the
// App's grants follow. On refusal it names the target, for the log.
func (cv *CredentialValidator) entitled(r *http.Request, e *delegation.Entitlements) (kind, what string, ok bool) {
	if toolSlug := toolSlugFromPath(r.URL.Path); toolSlug != "" {
		tool, _ := r.Context().Value("tool").(*models.Tool)
		if tool == nil || !e.HasTool(tool.ID) {
			return "tool", toolSlug, false
		}
		return "", "", true
	}
	t := targetFromPath(r.URL.Path)
	if !cv.targetAllowedTo(r, entitledHolder{e}, t) {
		return t.kind, t.slug, false
	}
	return "", "", true
}
