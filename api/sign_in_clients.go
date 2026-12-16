package api

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/corsutil"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// Sign-in clients (znqr.32, TAS-122): each coding agent type signs in under
// its own path, /x/{agent-type}/ (claude-code, codex, opencode, generic).
// Claude Code's gateway login sends no client_id (forceLoginGatewayUrl is
// that path), so the path names the client: under /x/ the client_id is
// taken from the path when the request has none, and a request naming
// another client is refused. The endpoints at the root still need a
// client_id.

// signInPrefix is the route prefix of the sign-in clients.
const signInPrefix = "/x"

// ctxSignInClient is the gin context key of the sign-in client resolved
// from the path.
const ctxSignInClient = "sign_in_client"

// signInPath is the path of an endpoint of agentType's sign-in client.
func signInPath(agentType, p string) string {
	return signInPrefix + "/" + models.AgentTypeSlug(agentType) + p
}

// resolveSignInClient is the middleware of the /x/:agentType group: it
// resolves the agent type and its sign-in client (404 when the path names
// none), needs the Enterprise Edition (the device grant), and fills or checks
// client_id in the query and the form.
func (a *API) resolveSignInClient() gin.HandlerFunc {
	return func(c *gin.Context) {
		agentType, ok := models.AgentTypeFromSlug(c.Param("agentType"))
		if !ok {
			c.AbortWithStatusJSON(http.StatusNotFound, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Unknown agent type."})
			return
		}
		if c.Request.Method == http.MethodOptions {
			// Preflight: the handler answers it.
			return
		}
		if !requireDeviceGrant(c) {
			return
		}
		var client models.OAuthClient
		err := a.config.DB.Where("agent_type = ?", agentType).First(&client).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.AbortWithStatusJSON(http.StatusNotFound, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "The sign-in client of this agent type was removed."})
			return
		}
		if err != nil {
			log.Printf("Sign-in client %s: %v", agentType, err)
			c.AbortWithStatusJSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Could not load the sign-in client."})
			return
		}

		// The query (authorize) and, for a form POST, the body.
		q := c.Request.URL.Query()
		if !bindSignInClientID(c, q, client.ClientID) {
			return
		}
		c.Request.URL.RawQuery = q.Encode()
		if c.Request.Method == http.MethodPost {
			if err := c.Request.ParseForm(); err != nil {
				c.AbortWithStatusJSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Malformed form body."})
				return
			}
			if !bindSignInClientID(c, c.Request.PostForm, client.ClientID) {
				return
			}
		}
		c.Set(ctxSignInClient, &client)
		c.Next()
	}
}

// bindSignInClientID sets client_id in v when it has none, and refuses one
// that names another client. A client named only by Basic credentials is
// checked against the form's client_id by oauthClientCredentials.
func bindSignInClientID(c *gin.Context, v url.Values, clientID string) bool {
	if got := v.Get("client_id"); got != "" && got != clientID {
		c.AbortWithStatusJSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_client", ErrorDescription: "client_id does not match the sign-in client of this path."})
		return false
	}
	if v.Get("client_id") == "" {
		v.Set("client_id", clientID)
	}
	return true
}

// @Summary Sign-in client authorization server metadata
// @Description RFC 8414 metadata of a coding agent's sign-in client, served at {gateway URL}/.well-known/oauth-authorization-server where the gateway URL is /x/{agent-type} (Enterprise). The endpoints are under the same path and need no client_id.
// @Tags oauth
// @Produce json
// @Param agentType path string true "Agent type: claude-code, codex, opencode or generic"
// @Success 200 {object} OAuthServerMetadata
// @Failure 402 {object} OAuthErrorResponse
// @Failure 404 {object} OAuthErrorResponse
// @Router /x/{agentType}/.well-known/oauth-authorization-server [get]
func (a *API) handleSignInMetadata(c *gin.Context) {
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "GET, OPTIONS")
	if c.Request.Method == http.MethodOptions {
		c.Status(http.StatusOK)
		return
	}
	client := c.MustGet(ctxSignInClient).(*models.OAuthClient)
	appConf := config.Get("")
	resolve := func(p string) (string, error) {
		u, err := a.publicURL(appConf.AuthServerURL, signInPath(client.AgentType, p))
		if err != nil {
			return "", err
		}
		return u.String(), nil
	}
	issuer, err := resolve("")
	if err != nil {
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Invalid authorization server URL configured."})
		return
	}
	at := func(p string) string { u, _ := resolve(p); return u }
	c.JSON(http.StatusOK, OAuthServerMetadata{
		Issuer:                            issuer,
		AuthorizationEndpoint:             at("/oauth/authorize"),
		TokenEndpoint:                     at("/oauth/token"),
		DeviceAuthorizationEndpoint:       at("/oauth/device_authorization"),
		RevocationEndpoint:                at("/oauth/revoke"),
		ScopesSupported:                   strings.Fields(client.Scope),
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               strings.Fields(client.GrantTypes),
		TokenEndpointAuthMethodsSupported: []string{"none"},
		RevocationEndpointAuthMethods:     []string{"none"},
		CodeChallengeMethodsSupported:     []string{"S256"},
	})
}

// clientScope is the scope a client is issued for a requested one (already
// checked against oauthscope.Supported). A sign-in client is issued only the
// scope it registered, llm, which is also what it gets when it asks for
// none. No other client is issued llm; one that asks for none gets
// oauthscope.Default. A non-empty second value is the refusal.
func clientScope(client *models.OAuthClient, requested string) (string, string) {
	fields := strings.Fields(requested)
	if client.IsSignInClient() {
		if len(fields) == 0 {
			return client.Scope, ""
		}
		allowed := strings.Fields(client.Scope)
		for _, s := range fields {
			if !slices.Contains(allowed, s) {
				return "", "Scope " + s + " is not registered for this client. It is issued: " + client.Scope
			}
		}
		return strings.Join(fields, " "), ""
	}
	if len(fields) == 0 {
		return oauthscope.Default, ""
	}
	if slices.Contains(fields, oauthscope.LLM) {
		return "", "Scope llm is issued only to the sign-in clients under " + signInPrefix + "/{agent-type}/"
	}
	return strings.Join(fields, " "), ""
}
