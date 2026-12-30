package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// limitCIMDFetchUser caps the client metadata documents one signed-in user
// can make Studio fetch: each is an outbound request to a URL the user
// chose, and may write an oauth_clients row. Only fetches count; a cached
// document does not.
var limitCIMDFetchUser = authLimit{"cimd-fetch-user", 20, 15 * time.Minute}

// resolveCIMDClient returns the client a client_id URL names (Client ID
// Metadata Document): the stored client while it is fresh, else the
// document fetched again, validated and stored. It answers the request
// itself and returns nil when the client cannot be used; a document that
// can no longer be fetched or no longer validates refuses the
// authorization, whatever was stored before.
func (a *API) resolveCIMDClient(c *gin.Context, svc *services.OAuthClientService, clientID string, user *models.User) *models.OAuthClient {
	if _, err := oauthcimd.ValidateClientID(clientID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": err.Error()})
		return nil
	}
	stored, err := svc.GetClient(clientID)
	switch {
	case err == nil && services.CIMDClientFresh(stored, time.Now()):
		return stored
	case err != nil && !errors.Is(err, gorm.ErrRecordNotFound):
		log.Printf("Error fetching client %s: %v", clientID, err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "temporarily_unavailable", "error_description": "Could not load the client; try again."})
		return nil
	}

	if !a.authThrottle.allow(c, throttleCheck{limitCIMDFetchUser, fmt.Sprintf("u:%d", user.ID)}) {
		return nil
	}
	fetchedAt := time.Now()
	body, err := a.cimdFetcher.Fetch(c.Request.Context(), clientID)
	if err != nil {
		// The detail can describe the network behind Studio (an internal
		// address, a refused connection): log it, tell the user only
		// that the fetch failed.
		log.Printf("Client metadata document %s: %v", clientID, err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_client", "error_description": oauthcimd.ErrFetch.Error() + " at the client_id URL."})
		return nil
	}
	doc, err := oauthcimd.Parse(clientID, body, config.Get("").OAuthRegistration.Check)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_client", "error_description": err.Error()})
		return nil
	}
	client, err := svc.SaveCIMDClient(doc, fetchedAt)
	if err != nil {
		log.Printf("Error storing client %s: %v", clientID, err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "temporarily_unavailable", "error_description": "Could not store the client; try again."})
		return nil
	}
	return client
}

// cimdClientHost is the host of a client_id URL, which is what vouches for
// a document client (its name is whatever the document says); empty for
// any other client.
func cimdClientHost(clientID string) string {
	if !oauthcimd.IsClientIDURL(clientID) {
		return ""
	}
	u, err := url.Parse(clientID)
	if err != nil {
		return ""
	}
	return u.Host
}

// assertionAudiences are the audiences of an assertion meant for Studio's OAuth
// server: its issuer and its token endpoint, as the metadata names them.
func (a *API) assertionAudiences() ([]string, error) {
	issuer := config.Get("").AuthServerURL
	tokenEndpoint, err := a.publicURL(issuer, "/oauth/token")
	if err != nil {
		return nil, err
	}
	return []string{issuer, tokenEndpoint.String()}, nil
}

// verifyClientAssertion authenticates a private_key_jwt document client
// (where names the endpoint in the log): the Enterprise verifier checks
// the assertion against the keys the client's document published, and its
// jti is then used once across every replica
// (models.ConsumeClientAssertionJTI). At every endpoint the audience is the
// issuer (MCP authorization) or the token endpoint (RFC 7523 section 3), as
// the metadata names them. It answers the request and reports false on a
// refusal.
func (a *API) verifyClientAssertion(c *gin.Context, where string, client *models.OAuthClient, assertion string) bool {
	verifier := oauthcimd.ClientAssertionVerifierOf()
	if verifier == nil {
		log.Printf("%s: private_key_jwt client %s, and no assertion verifier (Community Edition)", where, client.ClientID)
		invalidClient(c, "Client authentication with private_key_jwt needs the Enterprise Edition.")
		return false
	}
	audiences, err := a.assertionAudiences()
	if err != nil {
		log.Printf("%s: AuthServerURL: %v", where, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Invalid authorization server URL configured."})
		return false
	}
	in := oauthcimd.ClientAssertion{
		Assertion: assertion,
		ClientID:  client.ClientID,
		Audiences: audiences,
		JWKSURI:   client.JWKSURI,
	}
	if client.JWKS != "" {
		in.JWKS = []byte(client.JWKS)
	}
	verified, err := verifier.Verify(c.Request.Context(), in)
	if err != nil {
		log.Printf("%s: client assertion of %s refused: %v", where, client.ClientID, err)
		if errors.Is(err, oauthcimd.ErrAssertionNotChecked) {
			c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The client's current keys could not be checked; try again."})
			return false
		}
		invalidClient(c, "Client authentication failed (invalid client assertion).")
		return false
	}
	// The verifier checks these too, with the leeway for clock skew that the
	// extra minute allows for; a jti is held until exp, so its bound is
	// checked here whatever the verifier does.
	now := time.Now()
	if verified.JTI == "" || len(verified.JTI) > models.MaxAssertionJTILength ||
		!verified.ExpiresAt.After(now) || verified.ExpiresAt.After(now.Add(oauthcimd.MaxAssertionLifetime+time.Minute)) {
		log.Printf("%s: client assertion of %s refused: jti or exp out of bounds", where, client.ClientID)
		invalidClient(c, "Client authentication failed (invalid client assertion).")
		return false
	}
	if client.JWKS != "" {
		keys, err := a.currentCIMDKeys(c.Request.Context(), services.NewOAuthClientService(a.config.DB), client)
		if err != nil {
			log.Printf("%s: client assertion of %s not checked: %v", where, client.ClientID, err)
			c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The client's current keys could not be checked; try again."})
			return false
		}
		if string(keys) != client.JWKS {
			// Some are gone: was it signed with one of those?
			in.JWKS = keys
			if _, err := verifier.Verify(c.Request.Context(), in); err != nil {
				log.Printf("%s: client assertion of %s refused: signed with a key its document no longer lists: %v", where, client.ClientID, err)
				invalidClient(c, "Client authentication failed (invalid client assertion).")
				return false
			}
		}
	}
	switch err := models.ConsumeClientAssertionJTI(a.config.DB, client.ClientID, verified.JTI, verified.ExpiresAt, now); {
	case errors.Is(err, models.ErrAssertionReplayed):
		log.Printf("%s: client assertion of %s replayed", where, client.ClientID)
		invalidClient(c, "Client authentication failed (client assertion already used).")
		return false
	case err != nil:
		log.Printf("%s: recording the client assertion of %s: %v", where, client.ClientID, err)
		c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "Could not record the client assertion; try again."})
		return false
	}
	return true
}
