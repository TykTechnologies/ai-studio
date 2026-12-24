package proxy

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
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

// otherAgentID is the App id of the request's agent when it is not the App
// the request authenticated as; "" otherwise.
func otherAgentID(id *AuthIdentity) string {
	if id == nil || id.AgentID == "" || id.AgentID == strconv.FormatUint(uint64(id.AppID), 10) {
		return ""
	}
	return id.AgentID
}

// errNoAgentApp is actingAgentApp's error for an App the gateway does not have.
var errNoAgentApp = errors.New("the acting agent's App is not on this gateway")

// actingAgentApp reads, with app, the App of the request's agent when it is
// not the App the request authenticated as; nil when there is none. A refusal
// is services.ErrAppInactive or an *authidentity.Error. Any other error means
// that the App could not be read: the agent is active, but its grants are not
// here (yet), which is not the caller's fault. The request is never served
// without them.
func actingAgentApp(id *AuthIdentity, app func(id uint) (*models.App, error)) (*models.App, error) {
	other := otherAgentID(id)
	if other == "" {
		return nil, nil
	}
	agentID, err := strconv.ParseUint(other, 10, 32)
	if err != nil {
		return nil, err
	}
	agent, err := app(uint(agentID))
	if err != nil {
		return nil, err
	}
	if agent == nil {
		return nil, errNoAgentApp
	}
	if !agent.IsActive {
		return nil, services.ErrAppInactive
	}
	if ie := agentAppRefusal(agent); ie != nil {
		return nil, ie
	}
	return agent, nil
}

// enforceAgentGrants holds a request to its acting agent's grants as well as
// its App's. It reports whether it refused the request (and has answered,
// as for an App without the grant); otherwise it returns the request
// carrying the agent's App for the router and the model lists.
func (cv *CredentialValidator) enforceAgentGrants(w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	id := AuthIdentityFromContext(r.Context())
	agent, err := actingAgentApp(id, cv.service.GetAppByID)
	if err != nil {
		switch refusal := ClassifyRefusal(err); refusal.Kind {
		case RefusalAppInactive:
			respondWithError(w, http.StatusForbidden, services.AppInactiveMessage, nil, true)
		case RefusalIdentity:
			cv.refuseIdentity(w, r, refusal.Identity, nil)
		default:
			log.Error().Ctx(r.Context()).Err(err).Uint("app_id", id.AppID).Str("agent_id", id.AgentID).
				Msg("The acting agent's grants could not be read; answering 503")
			respondCredentialCheckUnavailable(w, err)
		}
		return r, true
	}
	if agent == nil {
		return r, false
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
