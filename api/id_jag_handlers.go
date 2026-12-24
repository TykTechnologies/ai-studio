package api

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	tokenauthpkg "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
)

// idjagValidator is the Enterprise ID-JAG validator, or nil in the
// Community Edition (the jwt-bearer grant is then not offered).
func (a *API) idjagValidator() tokenauth.IDJAGValidator {
	return tokenauth.IDJAGValidatorOf(a.tokenAuth)
}

// redeemIDJAG answers the jwt-bearer grant with an ID-JAG (contract rule
// R5, TAS-84 znqr.39) for an authenticated client that registered the
// grant. The client must be confidential and bound to an active Agent
// (unauthorized_client otherwise; agent_suspended for a suspended or
// revoked one). The assertion must be an ID-JAG for Studio (typ, aud) from
// an issuer that accepts ID-JAGs, issued to this client, whose subject has
// an active Studio user (invalid_grant otherwise). The token is for the
// Agent App, acting for that user; there is no refresh token.
func (a *API) redeemIDJAG(c *gin.Context, tokens *services.OAuthTokenService, client *models.OAuthClient, authMethod, assertion string) {
	refuse := func(r *services.IDJAGRefusal) {
		log.Printf("Token endpoint: ID-JAG grant for client %s refused (%s): %s", client.ClientID, r.Code, r.Reason)
		c.JSON(r.Status, OAuthErrorResponse{Error: r.Code, ErrorDescription: r.Description})
	}
	if authMethod == "none" || client.ClientSecret == "" {
		refuse(&services.IDJAGRefusal{Status: http.StatusBadRequest, Code: "unauthorized_client",
			Description: "The jwt-bearer grant needs a confidential client.",
			Reason:      "a public client presented an ID-JAG"})
		return
	}

	agent, refusal, err := services.IDJAGAgentApp(a.config.DB, client.ClientID)
	if err != nil {
		log.Printf("Token endpoint: Agent lookup for client %s failed: %v", client.ClientID, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to process the assertion."})
		return
	}
	if refusal != nil {
		refuse(refusal)
		return
	}

	validator := a.idjagValidator()
	if validator == nil {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "unsupported_grant_type", ErrorDescription: "grant_type must be 'authorization_code' or 'refresh_token'"})
		return
	}
	audience := config.Get("").AuthServerURL
	result, err := validator.ValidateIDJAG(c.Request.Context(), assertion, audience)
	if err != nil {
		var re *tokenauthpkg.RefusalError
		// A refusal for want of the issuer's keys says nothing about the assertion.
		if !errors.As(err, &re) || errors.Is(err, services.ErrCredentialCheckUnavailable) {
			log.Printf("Token endpoint: ID-JAG of client %s could not be checked: %v", client.ClientID, err)
			c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The assertion could not be checked; try again."})
			return
		}
		refuse(&services.IDJAGRefusal{Status: http.StatusBadRequest, Code: "invalid_grant",
			Description: "The assertion is not a valid ID-JAG for this server.",
			Reason:      re.Error()})
		return
	}

	issued, refusal, err := a.service.IssueIDJAGToken(context.WithoutCancel(c.Request.Context()), tokens, services.IDJAGTokenRequest{
		Client: client, Agent: agent, Assertion: result, Scope: c.PostForm("scope"),
	})
	if err != nil {
		log.Printf("Token endpoint: ID-JAG token for client %s could not be issued: %v", client.ClientID, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to process the assertion."})
		return
	}
	if refusal != nil {
		refuse(refusal)
		return
	}
	log.Printf("Token endpoint: ID-JAG token issued to client %s for agent App %d (issuer %s)", client.ClientID, agent.ID, result.IssuerSlug)
	writeIssuedTokens(c, issued)
}
