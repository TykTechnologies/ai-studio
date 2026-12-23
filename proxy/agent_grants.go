package proxy

import (
	"context"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/rs/zerolog/log"
)

// The acting agent's own grants (contract section 5, TAS-84 znqr.307). A
// request is served as one App: the one its token's client is bound to, or
// its key's. The agent it resolves to (resolveAgent) may be another App: a
// token whose client is App A's and whose actor is agent B. Such a request
// reaches only what both hold, by the rules every request follows, whatever
// credential it came with. For a user, enforceDelegation narrows it further.
// The request stays App A's: its budget and rate limits are A's.

// agentGrantsKey is the context key of the acting agent's App, when that is
// not the App the request authenticated as.
type agentGrantsKey struct{}

// agentGrantsFrom returns the acting agent's App the request is also held
// to, if there is one.
func agentGrantsFrom(ctx context.Context) (*models.App, bool) {
	app, ok := ctx.Value(agentGrantsKey{}).(*models.App)
	return app, ok
}

// OtherAgentID is the App id of the request's agent when it is not the App
// the request authenticated as; "" otherwise.
func OtherAgentID(id *AuthIdentity) string {
	if id == nil || id.AgentID == "" || id.AgentID == strconv.FormatUint(uint64(id.AppID), 10) {
		return ""
	}
	return id.AgentID
}

// enforceAgentGrants holds a request to its acting agent's grants as well as
// its App's. It reports whether it refused the request (and has answered,
// as for an App without the grant); otherwise it returns the request
// carrying the agent's App for the router and the model lists.
func (cv *CredentialValidator) enforceAgentGrants(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	id := AuthIdentityFromContext(r.Context())
	other := OtherAgentID(id)
	if other == "" {
		return r, false
	}
	var agent *models.App
	agentID, err := strconv.ParseUint(other, 10, 32)
	if err == nil {
		agent, err = cv.service.GetAppByID(uint(agentID))
	}
	if err != nil || agent == nil {
		// The agent is active, but its grants are not here (yet) or cannot
		// be read: not the caller's fault, and never served without them.
		log.Error().Ctx(r.Context()).Err(err).Uint("app_id", id.AppID).Str("agent_id", other).
			Msg("The acting agent's grants could not be read; answering 503")
		respondCredentialCheckUnavailable(w, err)
		return r, true
	}
	if !agent.IsActive {
		respondWithError(w, http.StatusForbidden, "app is inactive", nil, true)
		return r, true
	}
	if ie := agentAppRefusal(agent); ie != nil {
		cv.refuseIdentity(w, r, ie, nil)
		return r, true
	}
	if toolSlug := toolSlugFromPath(r.URL.Path); toolSlug != "" {
		if _, ok := cv.authorizeToolAccess(w, r, agent, toolSlug); !ok {
			return r, true
		}
	} else if !cv.authorizeTarget(w, r, agent) {
		return r, true
	}
	return r.WithContext(context.WithValue(r.Context(), agentGrantsKey{}, agent)), false
}

// extraHolders are the holders of grants a request is held to besides its
// App: the acting agent and the user it is made for.
func extraHolders(ctx context.Context) []grantHolder {
	var hs []grantHolder
	if agent, ok := agentGrantsFrom(ctx); ok {
		hs = append(hs, appHolder{agent})
	}
	if e, ok := delegatedEntitlementsFrom(ctx); ok {
		hs = append(hs, entitledHolder{e})
	}
	return hs
}
