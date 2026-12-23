package api

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// tokenAuthenticator is what the token auth hook needs
// (services.TokenAuthenticator).
type tokenAuthenticator interface {
	Endpoint(objectType string, id uint) (services.EndpointTokenAuthSetting, bool, error)
	AuthenticateRequest(ctx context.Context, credential string, setting services.EndpointTokenAuthSetting, project string) (*services.TokenAuthentication, error)
}

// newTokenAuthHook is the gateway's AuthHooks.TokenAuth (TAS-51): for an
// endpoint with token auth on, the request's Authorization value is
// validated and its client looked up in the binding table. The body is
// never read. An endpoint that also accepts app keys lets a credential that
// is not a JWT through to them; a JWT always goes through token auth.
func newTokenAuthHook(a tokenAuthenticator) func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
	return func(r *http.Request, target proxy.AuthTarget, authorization string) proxy.TokenAuthResult {
		setting, on, err := a.Endpoint(target.Kind, target.ID)
		if err != nil {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthUnavailable, Err: err}
		}
		if !on {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthOff}
		}
		if setting.AllowAppKeys && !tokenauth.LooksLikeJWT(authorization) {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAppKeys}
		}
		auth, err := a.AuthenticateRequest(r.Context(), authorization, setting, strings.TrimSpace(r.Header.Get(projects.HeaderProject)))
		if errors.Is(err, services.ErrTokenAuthUnavailable) {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthUnavailable, Err: err}
		}
		if err != nil {
			res := proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, Reason: tokenauth.ReasonOf(err), Err: err}
			var refusal *tokenauth.RefusalError
			if errors.As(err, &refusal) {
				res.IssuerSlug = refusal.IssuerSlug
			}
			// An identity refusal names the token's client, its App and
			// who it verified as, for the log and the agent trace.
			var bound *services.BoundRefusal
			if errors.As(err, &bound) {
				res.ClientID, res.AppID, res.IssuerSlug = bound.ClientID, bound.AppID, bound.IssuerSlug
				res.Identity = bound.Identity
			}
			return res
		}
		return proxy.TokenAuthResult{
			Outcome:    proxy.TokenAuthAccepted,
			AppID:      auth.AppID,
			IssuerSlug: auth.IssuerSlug,
			TenantID:   auth.TenantID,
			ClientID:   auth.ClientID,
			Subject:    auth.Subject,
			Actor:      auth.Actor,
			Identity:   auth.Identity,
			UserID:     auth.UserID,
			Project:    auth.Project,
			ForUserID:  auth.ForUserID,
		}
	}
}

// tokenAuthDecrypter decrypts the issuers' request header values; with no
// crypto service none decrypts, and an issuer with headers is unusable.
func tokenAuthDecrypter(crypto services.CryptoServiceInterface) func(string) (string, error) {
	if crypto == nil {
		return func(string) (string, error) { return "", errors.New("no crypto service") }
	}
	return crypto.Decrypt
}
