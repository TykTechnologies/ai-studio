//go:build enterprise
// +build enterprise

package api

import (
	"encoding/base64"
	"net/http"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/services/sso"
	tykerrors "github.com/TykTechnologies/tyk-identity-broker/error"

	"github.com/gin-gonic/gin"
)

// @Summary Handle TIB authentication
// @Description Handle authentication through a TIB profile
// @Tags auth
// @Accept json
// @Produce json
// @Param id path string true "Identity provider ID"
// @Param provider path string true "Provider name"
// @Param next query string false "Page of Studio to open after signing in, without the base path"
// @Success 302 {string} string "Redirect to the provider's authentication page"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/{id}/{provider} [get]
func (a *API) handleTIBAuth(c *gin.Context) {
	user := a.auth.GetAuthenticatedUser(c)
	if user != nil {
		c.Redirect(http.StatusFound, a.returnPage(c.Query(returnParam)))
		return
	}

	id := c.Param("id")
	if id == "" {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Identity provider ID is required"))
		return
	}

	provider := c.Param("provider")
	if provider == "" {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Provider name is required"))
		return
	}

	identityProvider, profile, err := a.ssoService.GetTapProfile(id)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	params := map[string]string{
		"id":       id,
		"provider": provider,
	}

	a.rememberReturnPage(c)
	identityProvider.Handle(c.Writer, c.Request, params, *profile)
}

// @Summary Handle the callback from an identity provider
// @Description Handle the callback from an identity provider after authentication
// @Tags auth
// @Accept json
// @Produce json
// @Param id path string true "Identity provider ID"
// @Param provider path string true "Provider name"
// @Success 302 {string} string "Redirect to the page the login was started from, or to the dashboard or portal"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/{id}/{provider}/callback [get]
func (a *API) handleTIBAuthCallback(c *gin.Context) {
	user := a.auth.GetAuthenticatedUser(c)
	if user != nil {
		c.Redirect(http.StatusFound, a.takeReturnPage(c))
		return
	}

	id := c.Param("id")
	if id == "" {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Identity provider ID is required"))
		return
	}

	identityProvider, profile, err := a.ssoService.GetTapProfile(id)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	identityProvider.HandleCallback(c.Writer, c.Request, tykerrors.HandleError, *profile)
}

// @Summary Handle the SAML metadata request for an identity provider
// @Description Handle the SAML metadata request for an identity provider
// @Tags auth
// @Accept json
// @Produce json
// @Param id path string true "Identity provider ID"
// @Success 200 {object} string "Success"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/{id}/saml/metadata [get]
func (a *API) handleSAMLMetadata(c *gin.Context) {
	user := a.auth.GetAuthenticatedUser(c)
	if user != nil {
		c.Redirect(http.StatusFound, a.publicPath("/"))
		return
	}

	id := c.Param("id")
	if id == "" {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Identity provider ID is required"))
		return
	}

	identityProvider, _, err := a.ssoService.GetTapProfile(id)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	identityProvider.HandleMetadata(c.Writer, c.Request)
}

// @Summary Handle SSO authentication with a nonce token
// @Description Process SSO authentication using a nonce token, validate user, and establish a session
// @Tags auth
// @Accept json
// @Produce json
// @Param nonce query string true "Nonce token for authentication"
// @Success 302 {string} string "Redirect to the page the login was started from, or to the dashboard or portal"
// @Failure 400 {object} ErrorResponse "Bad request or invalid token"
// @Failure 500 {object} ErrorResponse "Internal server error"
// @Router /sso [get]
func (a *API) handleSSO(c *gin.Context) {
	nonceToken := c.Request.URL.Query().Get("nonce")

	tokenMetadata, err := a.ssoService.ResolveNonce(nonceToken, true)
	if err != nil || tokenMetadata == nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Invalid or missing nonce token"))
		return
	}

	if err = a.ssoService.ValidateNonceRequest(tokenMetadata); err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	user, err := a.ssoService.HandleSSO(tokenMetadata)

	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	if err := a.auth.SetUserSession(c, user); err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError("Failed to set user session"))
		return
	}

	c.Redirect(http.StatusFound, a.takeReturnPage(c))
}

// ssoReturnCookie holds the page to open after an SSO login, from the start
// link until GET /sso, where every provider type ends. It is not in the
// request to the identity provider (state, RelayState): what comes back from
// there is not ours. SameSite=Lax is enough for SAML too: its response is a
// POST from another site, but the cookie is read by the GET after it.
const ssoReturnCookie = "studio_sso_next"

// ssoReturnTTL is how long a sign-in at the identity provider may take and
// still lead back to the page; later it ends on the home page.
const ssoReturnTTL = 30 * time.Minute

// rememberReturnPage keeps the start link's ?next= for takeReturnPage. A
// login without one forgets that of an earlier login that was not finished.
// It takes ?next= off the request, which the identity broker gets next: the
// page can hold a code and is not for the identity provider.
func (a *API) rememberReturnPage(c *gin.Context) {
	next := c.Query(returnParam)
	if q := c.Request.URL.Query(); q.Has(returnParam) {
		q.Del(returnParam)
		c.Request.URL.RawQuery = q.Encode()
	}
	if safeReturnPath(next) {
		a.setReturnCookie(c, base64.RawURLEncoding.EncodeToString([]byte(next)), int(ssoReturnTTL.Seconds()))
	} else if _, err := c.Request.Cookie(ssoReturnCookie); err == nil {
		a.setReturnCookie(c, "", -1)
	}
}

// takeReturnPage is where the browser goes after an SSO login: the
// remembered page, once, else the home page.
func (a *API) takeReturnPage(c *gin.Context) string {
	cookie, err := c.Request.Cookie(ssoReturnCookie)
	if err != nil {
		return a.publicPath("/")
	}
	a.setReturnCookie(c, "", -1)
	next, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return a.publicPath("/")
	}
	return a.returnPage(string(next))
}

// returnPage is next as the browser sees it, or the home page if next is not
// a page of this Studio.
func (a *API) returnPage(next string) string {
	if !safeReturnPath(next) {
		next = "/"
	}
	return a.publicPath(next)
}

func (a *API) setReturnCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     ssoReturnCookie,
		Value:    value,
		MaxAge:   maxAge,
		Path:     a.cookiePath(),
		Domain:   a.config.CookieDomain,
		Secure:   a.config.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

// SSOAuthMiddleware admits the identity broker's calls to the nonce
// endpoint: their Authorization header must be the shared secret
// (TYK_AI_SECRET_KEY). With no secret set, every call is refused.
func (a *API) SSOAuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a.config.TIBAPISecret == "" {
			ssoSecretUnsetOnce.Do(func() {
				logger.Log.Error().Msg("SSO login refused: TYK_AI_SECRET_KEY is not set, and the identity broker authenticates its nonce requests with it")
			})
		}
		if !ssoSecretMatches(a.config.TIBAPISecret, c.GetHeader("Authorization")) {
			helpers.SendErrorResponse(c, helpers.NewUnauthorizedError("Not authorized"))
			c.Abort()
			return
		}

		c.Next()
	}
}

var ssoSecretUnsetOnce sync.Once

// @Summary Create a nonce token for SSO authentication
// @Description Create a nonce token that can be used for SSO authentication
// @Tags auth
// @Accept json
// @Produce json
// @Param request body sso.NonceTokenRequest true "Nonce token request"
// @Success 200 {object} sso.NonceTokenResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /api/sso [post]
func (a *API) handleNonceRequest(c *gin.Context) {
	var nonceRequest sso.NonceTokenRequest
	if err := c.ShouldBindJSON(&nonceRequest); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError("Malformed request body"))
		return
	}
	// The embedded broker tags the call with the profile the login came
	// through; the body itself is the broker's fixed shape and cannot carry it.
	nonceRequest.ProfileID = c.GetHeader(sso.ProfileIDHeader)

	if err := a.ssoService.ValidateNonceRequest(&nonceRequest); err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	nonceToken, err := a.ssoService.GenerateNonce(nonceRequest)
	if err != nil {
		helpers.SendErrorResponse(c, err)
		return
	}

	c.JSON(http.StatusOK, sso.NonceTokenResponse{
		Status:  "ok",
		Message: "Nonce token created",
		Meta:    nonceToken,
	})
}
