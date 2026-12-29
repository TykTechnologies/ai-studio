package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	tokenauthpkg "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// wagOffered reports whether the token endpoint accepts Workload
// Authorization Grants: in the Enterprise Edition, while an enabled token
// issuer accepts them.
func (a *API) wagOffered() (bool, error) {
	if tokenauth.WAGValidatorOf(a.tokenAuth) == nil {
		return false, nil
	}
	return services.AnyIssuerAcceptsWAG(a.config.DB)
}

// redeemWAG answers the jwt-bearer grant with a Workload Authorization Grant
// (draft-carleton-workload-authz-grant-02, TAS-154, preview): an agent's
// platform signed it, and there is no client login (credentials sent with it
// are ignored). An approved agent gets a token for LLM routes. An unknown one
// is registered, and waits for an administrator.
//
// Until the signature is verified, nothing is written, and a refusal does not
// say why; only the 503 for keys that cannot be fetched shows that the issuer
// is configured. The grant itself is never logged.
func (a *API) redeemWAG(c *gin.Context) {
	unavailable := func(what string, err error) {
		log.Printf("Token endpoint: workload authorization grant: %s: %q", what, err.Error())
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to process the assertion."})
	}
	offered, err := a.wagOffered()
	if err != nil {
		unavailable("reading the token issuers failed", err)
		return
	}
	// A sign-in client's own endpoint is not the one the metadata names.
	if _, signIn := c.Get(ctxSignInClient); signIn || !offered {
		refuseGrantType(c)
		return
	}
	assertions := c.PostFormArray("assertion")
	if len(assertions) != 1 {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "The assertion parameter must be sent once."})
		return
	}
	audiences, err := a.assertionAudiences()
	if err != nil {
		unavailable("AUTH_SERVER_URL is not valid", err)
		return
	}

	grant, err := tokenauth.WAGValidatorOf(a.tokenAuth).ValidateWAG(c.Request.Context(), assertions[0], audiences)
	if err != nil {
		var re *tokenauthpkg.RefusalError
		// A refusal for want of the issuer's keys says nothing about the assertion.
		if !errors.As(err, &re) || errors.Is(err, services.ErrCredentialCheckUnavailable) {
			log.Printf("Token endpoint: a workload authorization grant from %s could not be checked: %q", c.ClientIP(), err.Error())
			c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The assertion could not be checked; try again."})
			return
		}
		log.Printf("Token endpoint: a workload authorization grant from %s was refused: %q", c.ClientIP(), re.Error())
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "The assertion is not valid for this server."})
		return
	}

	refuse := func(r *services.WAGRefusal) {
		log.Printf("Token endpoint: workload authorization grant of agent %q (issuer %s, tenant %q) refused (%s): %q",
			grant.Subject, grant.IssuerSlug, grant.TenantID, r.Code, r.Reason)
		c.JSON(r.Status, OAuthErrorResponse{Error: r.Code, ErrorDescription: r.Description})
	}
	// The agent may leave: what is written and recorded still belongs together.
	ctx := context.WithoutCancel(c.Request.Context())
	appID, refusal, err := a.wagAgent(ctx, grant, tokenRequest(c))
	if err != nil {
		unavailable("looking up the agent failed", err)
		return
	}
	if refusal != nil {
		refuse(refusal)
		return
	}

	conf := config.Get("")
	issued, refusal, err := a.service.IssueWAGToken(ctx, services.WAGTokenRequest{
		Grant: grant, AppID: appID,
		Scope:     strings.Join(c.PostFormArray("scope"), " "),
		Resources: c.PostFormArray("resource"), GatewayURLs: []string{conf.ProxyURL, conf.AgentGateway},
		At: tokenRequest(c),
	})
	if err != nil {
		unavailable("issuing the token failed", err)
		return
	}
	if refusal != nil {
		refuse(refusal)
		return
	}
	log.Printf("Token endpoint: token issued for the workload authorization grant of agent %q (issuer %s, App %d)", grant.Subject, grant.IssuerSlug, appID)
	writeIssuedTokens(c, issued)
}

// wagAgent returns the App of the agent that a validated grant names, or the
// refusal. An agent seen for the first time is registered, when a template
// matches it, and refused until an administrator approves it.
func (a *API) wagAgent(ctx context.Context, grant *tokenauthpkg.WAGResult, at services.TokenRequest) (uint, *services.WAGRefusal, error) {
	_, err := models.FindAppBinding(a.config.DB, models.AppBindingTokenClient, grant.IssuerID, grant.TenantID, grant.Subject)
	unknown := errors.Is(err, gorm.ErrRecordNotFound)
	if err != nil && !unknown {
		return 0, nil, err
	}
	res, err := a.tokenAuth.ProvisionClient(ctx, tokenauth.ProvisionRequest{
		IssuerID: grant.IssuerID, TenantID: grant.TenantID, ClientID: grant.Subject,
		Permissions: grant.Permissions, Origin: models.TokenBindingOriginWAG, DisplayName: grant.Nickname,
	})
	if err != nil {
		return 0, nil, err
	}
	invalidGrant := func(description, reason string) *services.WAGRefusal {
		return &services.WAGRefusal{Status: http.StatusBadRequest, Code: "invalid_grant", Description: description, Reason: reason}
	}
	switch {
	case res.Status == tokenauth.ProvisionReady:
		return res.AppID, nil, nil
	case res.Status == tokenauth.ProvisionPending:
		if unknown {
			a.service.AuditWAGAgentRegistered(ctx, grant, res.AppID, at)
		}
		return 0, invalidGrant("The agent awaits approval by an AI Studio administrator.", "the agent awaits approval"), nil
	case res.Code == tokenauth.ProvisionCodeLimitReached:
		a.service.AuditWAGLimitReached(ctx, grant, at)
		return 0, invalidGrant("Too many agents of this issuer await approval.", res.Reason), nil
	case res.Code == tokenauth.ProvisionCodeAppInactive:
		// The App says whether its agent is suspended or it is not served.
		_, refusal, err := services.WAGAppRefusal(a.config.DB, res.AppID)
		if err == nil && refusal == nil {
			refusal = invalidGrant("The agent's App is not active.", res.Reason)
		}
		return 0, refusal, err
	}
	return 0, services.WAGNotRegistered(res.Reason), nil
}
