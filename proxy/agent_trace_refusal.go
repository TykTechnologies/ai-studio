package proxy

import (
	"context"
	"crypto/subtle"
	"net/http"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
)

// Identity refusals in agent tracing (TAS-84 znqr.320). A request refused
// for its identity is recorded as an auth/block gateway event named after
// the contract code, on the span the request would have had: who asked, what
// for, the decision and the code, never content (Recorder.DropContent). It
// costs a served request nothing: everything here runs once a request is
// refused, and only while agent tracing is on.

// refuseIdentity answers an identity refusal (respondIdentityError) and
// records it on the request's agent trace. app is the App the credential
// belongs to when the caller holds it but authentication has not put it on
// the context yet; nil otherwise.
func (cv *CredentialValidator) refuseIdentity(w http.ResponseWriter, r *http.Request, ie *authidentity.Error, app *models.App) {
	cv.captureIdentityRefusal(r, ie, app)
	if IsInternalHop(r) && ie.Code != authidentity.ErrInvalidToken {
		// The /ai/ hop that made this call answers the client: it must
		// know its request was refused, not failed by a vendor.
		w.Header().Set(hdrInternalRefusal, loopbackRefusalToken+" "+ie.Code)
	}
	respondIdentityError(w, r, ie)
}

// captureIdentityRefusal records ie on the request's capture, unless
//
//   - the credential itself did not validate (invalid_token), so an
//     unauthenticated caller can fill no trace storage;
//   - its App switched tracing off (captureApp ends the capture); or
//   - it belongs to an App that is not known here, whose setting cannot be
//     read.
//
// Only a verified subject with no user, from a client bound to no App, has
// no App at all: that refusal is recorded without one.
func (cv *CredentialValidator) captureIdentityRefusal(r *http.Request, ie *authidentity.Error, app *models.App) {
	ctx := r.Context()
	rec := agenttrace.From(ctx)
	if rec == nil || ie.Code == authidentity.ErrInvalidToken {
		return
	}
	if held, _ := ctx.Value("app").(*models.App); held != nil {
		app = held
	}
	if app == nil && ie.AppID != 0 {
		var err error
		if app, err = cv.service.GetAppByID(ie.AppID); err != nil || app == nil {
			return
		}
	}
	if app == nil && ie.Code != authidentity.ErrSubjectNotProvisioned {
		return
	}
	if app != nil && AuthIdentityFromContext(ctx) == nil {
		// The credential lookup itself refused the key of an agent App.
		ctx = WithAuthIdentity(ctx, appKeyIdentity(app, nil))
	}
	captureApp(ctx, app)
	if agenttrace.From(ctx) == nil {
		return
	}
	resource, provider := cv.refusedResource(r)
	rec.Update(func(ev *agenttrace.Event) {
		// The identity as the refusing check left it: the Agent resolved
		// after captureApp is on it.
		fillAppIdentity(ctx, ev, app)
		if ev.Resource.Type == "" {
			ev.Resource, ev.Provider = resource, provider
		}
	})
	recordIdentityRefusal(rec, ie.Code)
}

// recordIdentityRefusal puts the refusal's event on rec and leaves the span
// without content.
func recordIdentityRefusal(rec *agenttrace.Recorder, code string) {
	rec.DropContent()
	rec.Update(func(ev *agenttrace.Event) {
		ev.GatewayEvents = append(ev.GatewayEvents, agenttrace.GatewayEvent{
			Type: agenttrace.GatewayEventAuth, Outcome: agenttrace.OutcomeBlock, Name: code, At: time.Now(),
		})
		ev.Status = agenttrace.StatusError
		ev.ErrorType = code
	})
}

// refusedResource is what the refused request asked for: the LLM, data
// source or tool its path names (with the LLM's provider), or nothing for a
// router, whose choice was not made or is the inner hop's to record.
func (cv *CredentialValidator) refusedResource(r *http.Request) (agenttrace.Resource, string) {
	target, ok := cv.authTarget(r)
	if !ok {
		return agenttrace.Resource{}, ""
	}
	res := agenttrace.Resource{ID: uintString(target.ID), Name: target.Slug}
	provider := ""
	switch target.Kind {
	case AuthTargetLLM:
		res.Type = agenttrace.ResourceLLM
		if llm, ok := cv.p.GetLLM(target.Slug); ok && llm != nil {
			res.Name, provider = llm.Name, metrics.GenAIProviderName(string(llm.Vendor))
		}
	case AuthTargetDatasource:
		res.Type = agenttrace.ResourceDatasource
		if ds, ok := cv.p.GetDatasource(target.Slug); ok && ds != nil {
			res.Name = ds.Name
		}
	case AuthTargetTool:
		res.Type = agenttrace.ResourceTool
	default:
		return agenttrace.Resource{}, ""
	}
	return res, provider
}

// hdrInternalRefusal tells the /ai/ hop, on the loopback response only, that
// the inner hop refused the call for its identity: loopbackRefusalToken, a space
// and the code. The token is what makes it the inner hop's own: that hop
// passes a vendor's response headers on, so a vendor can send this header
// too, but never sees the token. It is not a relayed header
// (relayedLoopbackHeaders), so no client sees it.
const hdrInternalRefusal = "X-Tyk-Internal-Identity-Refusal"

// loopbackRefusalToken is random per process. It is not internalHopToken,
// which would let whoever reads it from a response call the loopback.
var loopbackRefusalToken = newInternalHopToken()

// noteLoopbackRefusal records an identity refusal the inner hop answered on
// the outer call's capture and live span: the caller's request was refused.
// A refusal is a 401 or 403, which no failover rung follows, so it is always
// how the call ends. ctx is the outer request's.
func noteLoopbackRefusal(ctx context.Context, h http.Header) {
	token, code, _ := strings.Cut(h.Get(hdrInternalRefusal), " ")
	if code == "" || subtle.ConstantTimeCompare([]byte(token), []byte(loopbackRefusalToken)) != 1 {
		return
	}
	identityspan.RecordDeny(hopSpan(ctx), AuthIdentityFromContext(ctx), &authidentity.Error{Code: code})
	if rec := agenttrace.From(ctx); rec != nil {
		recordIdentityRefusal(rec, code)
	}
}

// RefuseIdentity records an identity refusal of a plugin endpoint request
// (captureIdentityRefusal). tracingOff is whether the App the credential
// belongs to switched agent tracing off, or could not be read: nothing is
// recorded then. Nor is a token that did not validate, or a refusal without
// an App other than a verified subject's with no user.
func (c PluginEndpointCapture) RefuseIdentity(ie *authidentity.Error, appID uint, id *authidentity.IdentityContext, tracingOff bool) {
	if c.rec == nil || ie.Code == authidentity.ErrInvalidToken ||
		(appID == 0 && ie.Code != authidentity.ErrSubjectNotProvisioned) {
		return
	}
	if tracingOff {
		c.rec.Discard()
		return
	}
	c.rec.Update(func(ev *agenttrace.Event) {
		ev.Identity.AppID = appID
		if id != nil {
			ic := *id
			ic.AppID = appID
			ev.Identity.Context = &ic
			full := authidentity.Identity{IdentityContext: ic}
			ev.Identity.OnBehalfOf, ev.Identity.ActingAgent = full.OnBehalfOf(), full.ActingAgent()
		}
	})
	recordIdentityRefusal(c.rec, ie.Code)
}

// Active reports whether the request is being captured.
func (c PluginEndpointCapture) Active() bool { return c.rec != nil }
