package api

import (
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/gin-gonic/gin"
)

// SPIFFE trust domains (identity contract R10, TAS-84 znqr.49): the trust
// domains whose JWT-SVIDs authenticate Agents on Microgateways.
// Enterprise, as the rest of token authentication (402 otherwise); full
// administrators.

// SPIFFETrustDomainInput creates or replaces a SPIFFE trust domain.
type SPIFFETrustDomainInput struct {
	Name string `json:"name"`
	// TrustDomain is the trust domain name (example.org), without
	// spiffe://; unique.
	TrustDomain string `json:"trust_domain"`
	// Audiences: a JWT-SVID's aud must include one of them; at least one.
	Audiences []string `json:"audiences"`
	// BundleSource is static (StaticBundle) or https_web
	// (BundleEndpointURL, CABundle). https_spiffe is not
	// supported: use https_web with the CA of the endpoint's own
	// certificate, or a static bundle.
	BundleSource string `json:"bundle_source" enums:"static,https_web"`
	// StaticBundle is the SPIFFE bundle (JWKS JSON) with at least one
	// jwt-svid key or x509-svid CA. Public keys only: a bundle with a private or symmetric
	// key is refused, whichever the source.
	StaticBundle string `json:"static_bundle"`
	// BundleEndpointURL is the trust domain's https SPIFFE bundle
	// endpoint, fetched by each edge.
	BundleEndpointURL string `json:"bundle_endpoint_url"`
	// CABundle is optional PEM certificates trusted for the bundle
	// endpoint besides the system roots.
	CABundle string `json:"ca_bundle"`
	Enabled  bool   `json:"enabled"`
}

// SPIFFETrustDomainResponse is a SPIFFE trust domain.
type SPIFFETrustDomainResponse struct {
	ID uint `json:"id"`
	SPIFFETrustDomainInput
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func serializeSPIFFETrustDomain(d models.SPIFFETrustDomain) SPIFFETrustDomainResponse {
	auds := d.Audiences
	if auds == nil {
		auds = []string{}
	}
	return SPIFFETrustDomainResponse{
		ID: d.ID,
		SPIFFETrustDomainInput: SPIFFETrustDomainInput{
			Name: d.Name, TrustDomain: d.TrustDomain, Audiences: auds, BundleSource: d.BundleSource,
			StaticBundle: d.StaticBundle, BundleEndpointURL: d.BundleEndpointURL, CABundle: d.CABundle, Enabled: d.Enabled,
		},
		CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
}

// requireTrustDomains answers 503 in an Enterprise build that has token
// authentication but not SPIFFE trust domains. It follows requireTokenAuth,
// which answers the Community Edition's 402.
func (a *API) requireTrustDomains(c *gin.Context) {
	if a.trustDomains == nil {
		jsonError(c, http.StatusServiceUnavailable, "Service Unavailable", "SPIFFE trust domains are not available in this build")
		c.Abort()
		return
	}
	c.Next()
}

func bindSPIFFETrustDomain(c *gin.Context) (*models.SPIFFETrustDomain, bool) {
	var in SPIFFETrustDomainInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	return &models.SPIFFETrustDomain{
		Name: in.Name, TrustDomain: in.TrustDomain, Audiences: in.Audiences, BundleSource: in.BundleSource,
		StaticBundle: in.StaticBundle, BundleEndpointURL: in.BundleEndpointURL, CABundle: in.CABundle, Enabled: in.Enabled,
	}, true
}

// @Summary List SPIFFE trust domains
// @Description Lists the SPIFFE trust domains whose JWT-SVIDs Microgateways accept (contract R10): a JWT-SVID from one, with one of its audiences, authenticates the Agent its SPIFFE ID is bound to. An endpoint with token authentication on accepts every enabled trust domain when it names no issuers (issuer_ids); one that names issuers refuses JWT-SVIDs. Full administrators; Enterprise (402 otherwise).
// @Tags token-auth
// @Produce json
// @Success 200 {array} SPIFFETrustDomainResponse
// @Failure 402 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse "SPIFFE trust domains are not available in this build"
// @Router /token-auth/trust-domains [get]
// @Security BearerAuth
func (a *API) listSPIFFETrustDomains(c *gin.Context) {
	list, err := a.trustDomains.List()
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	out := make([]SPIFFETrustDomainResponse, 0, len(list))
	for _, d := range list {
		out = append(out, serializeSPIFFETrustDomain(d))
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Get a SPIFFE trust domain
// @Tags token-auth
// @Produce json
// @Param id path int true "Trust domain ID"
// @Success 200 {object} SPIFFETrustDomainResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse "SPIFFE trust domains are not available in this build"
// @Router /token-auth/trust-domains/{id} [get]
// @Security BearerAuth
func (a *API) getSPIFFETrustDomain(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	d, err := a.trustDomains.Get(id)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": serializeSPIFFETrustDomain(*d)})
}

// @Summary Create a SPIFFE trust domain
// @Description The bundle is static (a SPIFFE bundle with at least one jwt-svid key or x509-svid CA) or fetched by each edge from an https bundle endpoint (https_web), refreshed and kept when unreachable as issuers' JWKS are (the JWKS cache TTL and max staleness settings). https_spiffe is refused (400): use https_web, with the CA of the endpoint's own certificate in ca_bundle if it is a private one, or a static bundle. Full administrators.
// @Tags token-auth
// @Accept json
// @Produce json
// @Param trust_domain body SPIFFETrustDomainInput true "Trust domain"
// @Success 201 {object} SPIFFETrustDomainResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse "SPIFFE trust domains are not available in this build"
// @Router /token-auth/trust-domains [post]
// @Security BearerAuth
func (a *API) createSPIFFETrustDomain(c *gin.Context) {
	d, ok := bindSPIFFETrustDomain(c)
	if !ok {
		return
	}
	if err := a.trustDomains.Create(d, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": serializeSPIFFETrustDomain(*d)})
}

// @Summary Replace a SPIFFE trust domain
// @Description Replaces every field. Full administrators.
// @Tags token-auth
// @Accept json
// @Produce json
// @Param id path int true "Trust domain ID"
// @Param trust_domain body SPIFFETrustDomainInput true "Trust domain"
// @Success 200 {object} SPIFFETrustDomainResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse "SPIFFE trust domains are not available in this build"
// @Router /token-auth/trust-domains/{id} [put]
// @Security BearerAuth
func (a *API) updateSPIFFETrustDomain(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	d, ok := bindSPIFFETrustDomain(c)
	if !ok {
		return
	}
	d.ID = id
	if err := a.trustDomains.Update(d, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": serializeSPIFFETrustDomain(*d)})
}

// @Summary Delete a SPIFFE trust domain
// @Description The SPIFFE bindings of its workloads stay; they authenticate nothing until a trust domain vouches for them again. Full administrators.
// @Tags token-auth
// @Param id path int true "Trust domain ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse "SPIFFE trust domains are not available in this build"
// @Router /token-auth/trust-domains/{id} [delete]
// @Security BearerAuth
func (a *API) deleteSPIFFETrustDomain(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	if err := a.trustDomains.Delete(id, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
