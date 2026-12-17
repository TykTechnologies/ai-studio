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
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error", "error_description": "Could not load the client."})
		return nil
	}

	if !a.authThrottle.allow(c, throttleCheck{limitCIMDFetchUser, fmt.Sprintf("u:%d", user.ID)}) {
		return nil
	}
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
	client, err := svc.SaveCIMDClient(doc)
	if err != nil {
		log.Printf("Error storing client %s: %v", clientID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error", "error_description": "Could not store the client."})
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
