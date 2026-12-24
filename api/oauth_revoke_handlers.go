package api

import (
	"log"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/corsutil"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// @Summary OAuth token revocation (RFC 7009)
// @Description Revokes an access or refresh token issued to the authenticated client, with every token of its grant (its token family). Answers 200 whether or not the token was known, as RFC 7009 requires.
// @Tags oauth
// @Accept x-www-form-urlencoded
// @Param token formData string true "The access or refresh token"
// @Param token_type_hint formData string false "access_token or refresh_token"
// @Param client_id formData string false "Client ID (or HTTP Basic)"
// @Param client_secret formData string false "Client secret, for a confidential client using client_secret_post"
// @Success 200
// @Failure 400 {object} OAuthErrorResponse
// @Failure 401 {object} OAuthErrorResponse
// @Router /oauth/revoke [post]
func (a *API) handleOAuthRevoke(c *gin.Context) {
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "POST, OPTIONS")
	if c.Request.Method == http.MethodOptions {
		c.Status(http.StatusOK)
		return
	}
	c.Header("Cache-Control", "no-store")
	clientID, clientSecret, authMethod, ok := oauthClientCredentials(c, c.PostForm("client_id"), c.PostForm("client_secret"))
	if !ok {
		return
	}
	if clientID == "" {
		invalidClient(c, "Client authentication failed (missing client_id).")
		return
	}
	token := c.PostForm("token")
	if token == "" {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Missing required parameter: token"})
		return
	}
	client, ok := a.authenticateOAuthClient(c, "Revocation endpoint", clientID, clientSecret, authMethod)
	if !ok {
		return
	}
	appConf := config.Get("")
	tokens := services.NewOAuthTokenService(a.config.DB, appConf.OAuthAccessTokenTTL, appConf.OAuthRefreshTokenTTL).
		WithEvents(a.service.EventBus)
	// An unknown hint is ignored (RFC 7009 section 2.1: the server may
	// search all its tokens); unsupported_token_type is for token types the
	// server cannot revoke, and it revokes both kinds it issues.
	if err := tokens.RevokeToken(client.ClientID, token, c.PostForm("token_type_hint")); err != nil {
		log.Printf("Revocation endpoint: revoking a token of client %s: %v", client.ClientID, err)
		c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The token could not be revoked; try again."})
		return
	}
	c.Status(http.StatusOK)
}
