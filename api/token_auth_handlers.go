package api

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// Native token authentication (TAS-51; the service is services/tokenauth): token
// issuers, settings and template mappings (full administrators), the
// token-auth attachment of gateway endpoints (the endpoint's permissions)
// and App client bindings (apps permissions). Enterprise: without the
// service (Community Edition) every route answers 402. Any Enterprise
// license is enough; there is no entitlement of its own.

// requireTokenAuth answers 402 when token authentication is not available.
func (a *API) requireTokenAuth(c *gin.Context) {
	if a.tokenAuth == nil {
		c.AbortWithStatusJSON(http.StatusPaymentRequired, authz.EnterpriseRequired(
			"Token authentication needs the Enterprise Edition"))
		return
	}
	c.Next()
}

func respondTokenAuthError(c *gin.Context, err error) {
	var inUse *tokenauth.InUseError
	var taken *tokenauth.ClientTakenError
	switch {
	case errors.Is(err, tokenauth.ErrNotFound), errors.Is(err, gorm.ErrRecordNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", "Not found")
	case errors.Is(err, tokenauth.ErrInvalid):
		jsonError(c, http.StatusBadRequest, "Bad Request", strings.TrimPrefix(err.Error(), tokenauth.ErrInvalid.Error()+": "))
	case errors.As(err, &inUse), errors.As(err, &taken):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	default:
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the token authentication request")
	}
}

func tokenAuthID(c *gin.Context) (uint, bool) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "invalid id")
		return 0, false
	}
	return uint(id), true
}

// --- Issuers ---

// TokenIssuerInput creates or replaces a token issuer.
type TokenIssuerInput struct {
	Name string `json:"name"`
	// Slug: lowercase letters, digits and single hyphens; unique.
	Slug string `json:"slug"`
	// IssuerURL is the tokens' iss; https. It and JWKSURI may be
	// $SECRET/ or $ENV/ references (needs secrets read).
	IssuerURL string `json:"issuer_url"`
	// JWKSURI is discovered from the issuer when empty.
	JWKSURI string `json:"jwks_uri"`
	// Audience is required unless AllowAnyAudience is set, which accepts
	// tokens the identity provider minted for any service.
	Audience         string `json:"audience"`
	AllowAnyAudience bool   `json:"allow_any_audience"`
	// Claim names (dot paths allowed); empty means tid, azp, sub and
	// permissions.
	TenantClaim      string `json:"tenant_claim"`
	ClientIDClaim    string `json:"client_id_claim"`
	SubjectClaim     string `json:"subject_claim"`
	PermissionsClaim string `json:"permissions_claim"`
	// Adapter maps the tokens to the identity context: generic (the
	// default). SubjectMode says whether a token without an act claim
	// names a human: auto (the default: unless its subject is the client
	// or it is a service token of Keycloak, Auth0 or Entra), always or
	// never.
	Adapter          string            `json:"adapter"`
	SubjectMode      string            `json:"subject_mode"`
	AdditionalClaims map[string]string `json:"additional_claims"`
	// RequestHeaders are sent with discovery and JWKS fetches. A value is a
	// literal (stored encrypted), a reference (needs secrets read), or
	// "[redacted]" to keep the stored value of that header.
	RequestHeaders map[string]string `json:"request_headers"`
	// CABundle is an optional PEM bundle trusted for the issuer's
	// endpoints.
	CABundle string `json:"ca_bundle"`
	Enabled  bool   `json:"enabled"`
	// User resolution (contract R12): a verified subject is the Studio
	// user linked to it (see /users/{id}/external-identities).
	// JITProvisioning (off by default) creates a user for an unlinked
	// subject on its first request, from the EmailClaim and NameClaim
	// values (empty means email and name); off, the subject is refused
	// with subject_not_provisioned.
	JITProvisioning bool   `json:"jit_provisioning"`
	EmailClaim      string `json:"email_claim"`
	NameClaim       string `json:"name_claim"`
	// GroupsClaim, when set, decides the user's teams on every request
	// as at SSO login: each claim value in GroupMapping gives its team
	// (group id); with none matched, DefaultGroupID if set; every user
	// keeps the Default team. Empty leaves teams to Studio's
	// administration; a mapping or default team needs it.
	GroupsClaim    string          `json:"groups_claim"`
	GroupMapping   map[string]uint `json:"group_mapping"`
	DefaultGroupID *uint           `json:"default_group_id"`
	// AcceptIDJAG (off by default) trusts the issuer's ID-JAGs at Studio's
	// OAuth server: the jwt-bearer grant exchanges one for an access token
	// for its subject's Studio user, acting through the client's Agent
	// (contract R5).
	AcceptIDJAG bool `json:"accept_id_jag"`
	// AcceptWAG (off by default, preview) trusts the issuer's Workload
	// Authorization Grants at Studio's OAuth server: an agent the issuer
	// vouches for gets an access token for LLM routes, once an
	// administrator has approved it. ClientIDClaim must then be sub, and
	// TenantClaim iss or pinned in AdditionalClaims; no issuer with this
	// issuer URL may accept any audience or have Studio's own URL as its
	// audience. An update replaces the whole issuer: leaving this out
	// switches it off and ends the tokens issued for its grants.
	AcceptWAG bool `json:"accept_wag"`
	// WAGTokenTTLSeconds is how long those access tokens last: 60 to 3600
	// seconds; 600 when left out or 0.
	WAGTokenTTLSeconds int `json:"wag_token_ttl_seconds"`
}

// TokenIssuerResponse is a token issuer. Literal request header values
// read "[redacted]"; references are shown as written.
type TokenIssuerResponse struct {
	models.TokenIssuer
	// Status (list and get) names what uses the issuer and says why edges
	// cannot use it, if they cannot.
	Status *tokenauth.IssuerStatus `json:"status,omitempty"`
}

// serializeTokenIssuersWithStatus is serializeTokenIssuer with Status,
// read for all the issuers at once. An issuer the service returns no status
// for gets an empty one.
func (a *API) serializeTokenIssuersWithStatus(issuers []models.TokenIssuer) ([]TokenIssuerResponse, error) {
	statuses, err := a.tokenAuth.IssuerStatuses(issuers)
	if err != nil {
		return nil, err
	}
	out := make([]TokenIssuerResponse, len(issuers))
	for i := range issuers {
		out[i] = serializeTokenIssuer(issuers[i])
		var st tokenauth.IssuerStatus
		if i < len(statuses) {
			st = statuses[i]
		}
		if st.UsedBy == nil {
			st.UsedBy = []string{}
		}
		out[i].Status = &st
	}
	return out, nil
}

func serializeTokenIssuer(i models.TokenIssuer) TokenIssuerResponse {
	headers := make(map[string]string, len(i.RequestHeaders))
	for k, v := range i.RequestHeaders {
		if _, literal := models.LLMCredentialValue(v); literal {
			v = models.CredentialRedacted
		}
		headers[k] = v
	}
	i.RequestHeaders = headers
	if i.AdditionalClaims == nil {
		i.AdditionalClaims = map[string]string{}
	}
	return TokenIssuerResponse{TokenIssuer: i}
}

// tokenIssuerCredentials are the issuer's fields that may hold references,
// keyed for requireSecretReadForCredentials.
func tokenIssuerCredentials(i *models.TokenIssuer) map[string]string {
	if i == nil {
		return nil
	}
	out := map[string]string{"issuer_url": i.IssuerURL, "jwks_uri": i.JWKSURI}
	for k, v := range i.RequestHeaders {
		out["request_headers."+k] = v
	}
	return out
}

// bindTokenIssuer reads an issuer write. Header values sent back as
// "[redacted]" keep the stored values (of stored, nil for a new issuer);
// adding or changing a reference needs secrets read.
func (a *API) bindTokenIssuer(c *gin.Context, stored *models.TokenIssuer) (*models.TokenIssuer, bool) {
	var in TokenIssuerInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	headers := make(map[string]string, len(in.RequestHeaders))
	for k, v := range in.RequestHeaders {
		if v == models.CredentialRedacted {
			old, ok := "", false
			if stored != nil {
				old, ok = stored.RequestHeaders[k]
			}
			if !ok {
				jsonError(c, http.StatusBadRequest, "Bad Request", "request header "+strconv.Quote(k)+" has no stored value to keep; enter its value")
				return nil, false
			}
			v = old
		}
		headers[k] = v
	}
	issuer := &models.TokenIssuer{
		Name: in.Name, Slug: in.Slug, IssuerURL: in.IssuerURL, JWKSURI: in.JWKSURI, Audience: in.Audience, AllowAnyAudience: in.AllowAnyAudience,
		TenantClaim: in.TenantClaim, ClientIDClaim: in.ClientIDClaim, SubjectClaim: in.SubjectClaim,
		PermissionsClaim: in.PermissionsClaim, Adapter: in.Adapter, SubjectMode: in.SubjectMode, AdditionalClaims: in.AdditionalClaims,
		RequestHeaders: headers, CABundle: in.CABundle, Enabled: in.Enabled,
		JITProvisioning: in.JITProvisioning, EmailClaim: in.EmailClaim, NameClaim: in.NameClaim,
		GroupsClaim: in.GroupsClaim, GroupMapping: in.GroupMapping, DefaultGroupID: in.DefaultGroupID,
		AcceptIDJAG: in.AcceptIDJAG, AcceptWAG: in.AcceptWAG, WAGTokenTTLSeconds: in.WAGTokenTTLSeconds,
	}
	if !requireSecretReadForCredentials(c, tokenIssuerCredentials(stored), tokenIssuerCredentials(issuer)) {
		return nil, false
	}
	// A 0 (no team) is the service's to refuse or clear.
	if ids := slices.DeleteFunc(issuer.TokenUserGroupIDs(), func(id uint) bool { return id == 0 }); len(ids) > 0 {
		exist, err := models.ValidateGroupsExist(a.service.DB.WithContext(c.Request.Context()), ids)
		if err != nil {
			jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not check the groups")
			return nil, false
		}
		if !exist {
			jsonError(c, http.StatusBadRequest, "Bad Request", "the group mapping or default group names a team that does not exist")
			return nil, false
		}
	}
	return issuer, true
}

// TokenIssuerOption names a token issuer for the endpoint and App pickers,
// without its configuration.
type TokenIssuerOption struct {
	ID      uint   `json:"id"`
	Name    string `json:"name"`
	Slug    string `json:"slug"`
	Enabled bool   `json:"enabled"`
}

// tokenIssuerPickerResources are the permission resources whose writers
// pick token issuers: the endpoints that take token authentication
// (models.TokenAuthEndpointTypes) and Apps (their client binding).
var tokenIssuerPickerResources = []string{"llms", "tools", "datasources", "model-routers", "semantic-routers", "plugins", "apps"}

// canPickTokenIssuers reports whether the caller can set token
// authentication on some endpoint or bind an App's client: write on one of
// tokenIssuerPickerResources, globally or in any Workspace.
func canPickTokenIssuers(c *gin.Context) bool {
	for _, r := range tokenIssuerPickerResources {
		if authz.CanAnywhere(c, authz.Write(r)) {
			return true
		}
	}
	return false
}

// @Summary List token issuer names
// @Description Names the token issuers (id, name, slug, enabled) for the issuer pickers of the endpoint editors and the App client binding, with no configuration. Open to callers who can set token authentication on some endpoint or bind an App's client: write on llms, tools, datasources, model-routers, semantic-routers, plugins or apps, globally or in any Workspace (403 otherwise). Enterprise (402 otherwise).
// @Tags token-auth
// @Produce json
// @Success 200 {array} TokenIssuerOption
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /token-auth/issuer-options [get]
// @Security BearerAuth
func (a *API) listTokenIssuerOptions(c *gin.Context) {
	if !canPickTokenIssuers(c) {
		jsonError(c, http.StatusForbidden, "Forbidden", "listing token issuers needs write on an endpoint or an App")
		return
	}
	issuers, err := a.tokenAuth.ListIssuers()
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	out := make([]TokenIssuerOption, len(issuers))
	for i, iss := range issuers {
		out[i] = TokenIssuerOption{ID: iss.ID, Name: iss.Name, Slug: iss.Slug, Enabled: iss.Enabled}
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary List token issuers
// @Description Lists the external identity providers whose access tokens Microgateways accept (token authentication), each with status: what uses it (used_by) and why edges cannot use it (problem), if they cannot. Literal request header values read "[redacted]". Full administrators; Enterprise (402 otherwise).
// @Tags token-auth
// @Produce json
// @Success 200 {array} TokenIssuerResponse
// @Failure 402 {object} ErrorResponse
// @Router /token-auth/issuers [get]
// @Security BearerAuth
func (a *API) listTokenIssuers(c *gin.Context) {
	issuers, err := a.tokenAuth.ListIssuers()
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	out, err := a.serializeTokenIssuersWithStatus(issuers)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Get a token issuer
// @Tags token-auth
// @Produce json
// @Param id path int true "Issuer ID"
// @Success 200 {object} TokenIssuerResponse
// @Failure 404 {object} ErrorResponse
// @Router /token-auth/issuers/{id} [get]
// @Security BearerAuth
func (a *API) getTokenIssuer(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	issuer, err := a.tokenAuth.GetIssuer(id)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	out, err := a.serializeTokenIssuersWithStatus([]models.TokenIssuer{*issuer})
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out[0]})
}

// @Summary Create a token issuer
// @Description Issuer URL and JWKS URI must be https once references are resolved. A $SECRET/ or $ENV/ reference needs secrets read. Full administrators.
// @Tags token-auth
// @Accept json
// @Produce json
// @Param issuer body TokenIssuerInput true "Issuer"
// @Success 201 {object} TokenIssuerResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Router /token-auth/issuers [post]
// @Security BearerAuth
func (a *API) createTokenIssuer(c *gin.Context) {
	issuer, ok := a.bindTokenIssuer(c, nil)
	if !ok {
		return
	}
	if err := a.tokenAuth.CreateIssuer(issuer, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": serializeTokenIssuer(*issuer)})
}

// @Summary Replace a token issuer
// @Description Replaces every field: an optional one left out is reset to its default, so leaving out accept_wag or accept_id_jag switches it off. A request header sent as "[redacted]" keeps its stored value. Full administrators.
// @Tags token-auth
// @Accept json
// @Produce json
// @Param id path int true "Issuer ID"
// @Param issuer body TokenIssuerInput true "Issuer"
// @Success 200 {object} TokenIssuerResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /token-auth/issuers/{id} [put]
// @Security BearerAuth
func (a *API) updateTokenIssuer(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	stored, err := a.tokenAuth.GetIssuer(id)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	issuer, ok := a.bindTokenIssuer(c, stored)
	if !ok {
		return
	}
	issuer.ID, issuer.CreatedAt = id, stored.CreatedAt
	if err := a.tokenAuth.UpdateIssuer(issuer, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	// A changed issuer URL, subject claim or adapter dropped the links of
	// its subjects (models.TokenIssuer.AfterUpdate).
	a.service.AuditIssuerUserLinksDropped(c.Request.Context(), issuer, issuer.UserLinksDropped, currentUserID(c))
	c.JSON(http.StatusOK, gin.H{"data": serializeTokenIssuer(*issuer)})
}

// @Summary Delete a token issuer
// @Description Refused (409, naming them) while App bindings or endpoints use the issuer. Full administrators.
// @Tags token-auth
// @Param id path int true "Issuer ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /token-auth/issuers/{id} [delete]
// @Security BearerAuth
func (a *API) deleteTokenIssuer(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	if err := a.tokenAuth.DeleteIssuer(id, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// @Summary Test a token issuer's connection
// @Description Runs OIDC discovery (when the issuer has no JWKS URI) and fetches its JWKS as an edge would, with its request headers and CA bundle. Reports the number of signing keys, or why the fetch failed. Full administrators.
// @Tags token-auth
// @Produce json
// @Param id path int true "Issuer ID"
// @Success 200 {object} tokenauth.TestResult
// @Failure 404 {object} ErrorResponse
// @Router /token-auth/issuers/{id}/test [post]
// @Security BearerAuth
func (a *API) testTokenIssuer(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	res, err := a.tokenAuth.TestIssuer(c.Request.Context(), id)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": res})
}

// --- Settings ---

// @Summary Get token authentication settings
// @Description The validation defaults and auto-provisioning settings (defaults when none are saved). Full administrators.
// @Tags token-auth
// @Produce json
// @Success 200 {object} models.TokenAuthSettings
// @Router /token-auth/settings [get]
// @Security BearerAuth
func (a *API) getTokenAuthSettings(c *gin.Context) {
	s, err := a.tokenAuth.GetSettings()
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": s})
}

// @Summary Save token authentication settings
// @Description Replaces the settings. Ranges: jwks_cache_ttl_seconds 60-86400, jwks_max_stale_seconds >= 60, token_leeway_seconds 0-300, provision_timeout_seconds 3-30. Auto-provisioning needs a system user and at least one template mapping (400). Full administrators.
// @Tags token-auth
// @Accept json
// @Produce json
// @Param settings body models.TokenAuthSettings true "Settings"
// @Success 200 {object} models.TokenAuthSettings
// @Failure 400 {object} ErrorResponse
// @Router /token-auth/settings [put]
// @Security BearerAuth
func (a *API) saveTokenAuthSettings(c *gin.Context) {
	var s models.TokenAuthSettings
	if err := c.ShouldBindJSON(&s); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	if err := a.tokenAuth.SaveSettings(&s, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": s})
}

// --- Template mappings ---

// TokenAuthTemplateMappingInput creates or replaces a template mapping.
type TokenAuthTemplateMappingInput struct {
	// PermissionTag is matched against the token's permissions claim;
	// unique.
	PermissionTag string `json:"permission_tag"`
	TemplateAppID uint   `json:"template_app_id"`
	Description   string `json:"description"`
	// RequireApproval overrides the settings' require_approval; null
	// follows it. A mapping with a project_id is stored true: its clients
	// always await approval.
	RequireApproval *bool `json:"require_approval"`
	// ProjectID, when set, makes an unknown client matching this mapping
	// join that project as an agent member awaiting approval, with the
	// project's assets and allocation, instead of getting an App cloned
	// from the template (which then only names it). Matched mappings that
	// name different projects refuse the client; a project mapping matched
	// with mappings that name none wins. Enterprise.
	ProjectID *uint `json:"project_id"`
}

func bindTokenAuthMapping(c *gin.Context) (*models.TokenAuthTemplateMapping, bool) {
	var in TokenAuthTemplateMappingInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	return &models.TokenAuthTemplateMapping{
		PermissionTag: in.PermissionTag, TemplateAppID: in.TemplateAppID,
		Description: in.Description, RequireApproval: in.RequireApproval,
		ProjectID: in.ProjectID,
	}, true
}

// @Summary List token authentication template mappings
// @Description Mappings from a token permission to the template App an unbound client is provisioned from. Full administrators.
// @Tags token-auth
// @Produce json
// @Success 200 {array} models.TokenAuthTemplateMapping
// @Router /token-auth/template-mappings [get]
// @Security BearerAuth
func (a *API) listTokenAuthMappings(c *gin.Context) {
	out, err := a.tokenAuth.ListMappings()
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Create a token authentication template mapping
// @Tags token-auth
// @Accept json
// @Produce json
// @Param mapping body TokenAuthTemplateMappingInput true "Mapping"
// @Success 201 {object} models.TokenAuthTemplateMapping
// @Failure 400 {object} ErrorResponse
// @Router /token-auth/template-mappings [post]
// @Security BearerAuth
func (a *API) createTokenAuthMapping(c *gin.Context) {
	m, ok := bindTokenAuthMapping(c)
	if !ok {
		return
	}
	if err := a.tokenAuth.CreateMapping(m, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": m})
}

// @Summary Replace a token authentication template mapping
// @Tags token-auth
// @Accept json
// @Produce json
// @Param id path int true "Mapping ID"
// @Param mapping body TokenAuthTemplateMappingInput true "Mapping"
// @Success 200 {object} models.TokenAuthTemplateMapping
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /token-auth/template-mappings/{id} [put]
// @Security BearerAuth
func (a *API) updateTokenAuthMapping(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	m, ok := bindTokenAuthMapping(c)
	if !ok {
		return
	}
	m.ID = id
	if err := a.tokenAuth.UpdateMapping(m, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": m})
}

// @Summary Delete a token authentication template mapping
// @Description Refused (400) when it is the last mapping while auto-provisioning is on.
// @Tags token-auth
// @Param id path int true "Mapping ID"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /token-auth/template-mappings/{id} [delete]
// @Security BearerAuth
func (a *API) deleteTokenAuthMapping(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	if err := a.tokenAuth.DeleteMapping(id, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// --- Endpoint attachment ---

// EndpointTokenAuthInput sets token authentication on a gateway endpoint.
type EndpointTokenAuthInput struct {
	Enabled bool `json:"enabled"`
	// IssuerIDs are the accepted issuers; empty accepts every enabled one
	// and every enabled SPIFFE trust domain.
	IssuerIDs []uint `json:"issuer_ids"`
	// AllowAppKeys also accepts App keys (off: refused, as with auth
	// plugins).
	AllowAppKeys bool `json:"allow_app_keys"`
}

// EndpointTokenAuthResponse is an endpoint's token authentication.
type EndpointTokenAuthResponse struct {
	Enabled      bool   `json:"enabled"`
	IssuerIDs    []uint `json:"issuer_ids"`
	AllowAppKeys bool   `json:"allow_app_keys"`
	// Issuers names the accepted issuers (issuer_ids) for readers of the
	// endpoint, who may not list issuers themselves. Only on GET.
	Issuers []TokenIssuerOption `json:"issuers,omitempty"`
}

func serializeEndpointTokenAuth(e *models.EndpointTokenAuth) EndpointTokenAuthResponse {
	ids := e.IssuerIDs
	if ids == nil {
		ids = []uint{}
	}
	return EndpointTokenAuthResponse{Enabled: e.Enabled, IssuerIDs: ids, AllowAppKeys: e.AllowAppKeys}
}

// getEndpointTokenAuth returns the handler reading one kind of endpoint's
// token authentication (models.TokenAuthEndpointTypes).
func (a *API) getEndpointTokenAuth(objectType string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := tokenAuthID(c)
		if !ok {
			return
		}
		e, err := a.tokenAuth.GetEndpoint(objectType, id)
		if err != nil {
			respondTokenAuthError(c, err)
			return
		}
		out := serializeEndpointTokenAuth(e)
		if len(out.IssuerIDs) > 0 {
			issuers, err := a.tokenAuth.ListIssuers()
			if err != nil {
				respondTokenAuthError(c, err)
				return
			}
			for _, iss := range issuers {
				if slices.Contains(out.IssuerIDs, iss.ID) {
					out.Issuers = append(out.Issuers, TokenIssuerOption{ID: iss.ID, Name: iss.Name, Slug: iss.Slug, Enabled: iss.Enabled})
				}
			}
		}
		c.JSON(http.StatusOK, gin.H{"data": out})
	}
}

// updateEndpointTokenAuth returns the handler setting one kind of
// endpoint's token authentication.
func (a *API) updateEndpointTokenAuth(objectType string) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := tokenAuthID(c)
		if !ok {
			return
		}
		var in EndpointTokenAuthInput
		if err := c.ShouldBindJSON(&in); err != nil {
			jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
			return
		}
		e := &models.EndpointTokenAuth{ObjectType: objectType, ObjectID: id, Enabled: in.Enabled, IssuerIDs: in.IssuerIDs, AllowAppKeys: in.AllowAppKeys}
		if err := a.tokenAuth.SaveEndpoint(e, currentUserID(c)); err != nil {
			respondTokenAuthError(c, err)
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": serializeEndpointTokenAuth(e)})
	}
}

// Swagger stubs: the endpoint routes share the two handlers above.

// @Summary Get an LLM's token authentication
// @Description Whether gateway requests to the LLM accept access tokens from token issuers, which issuers, and whether App keys are still accepted. Off when never set. Needs llms read; Enterprise (402 otherwise).
// @Tags llms
// @Produce json
// @Param id path int true "LLM ID"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id}/token-auth [get]
// @Security BearerAuth
func _docLLMTokenAuthGet() {}

// @Summary Set an LLM's token authentication
// @Description Turns token authentication on or off for gateway requests to the LLM. issuer_ids limits the accepted issuers (empty: every enabled issuer and SPIFFE trust domain; otherwise JWT-SVIDs are refused); allow_app_keys keeps App keys working alongside tokens. Needs llms write; Enterprise (402 otherwise).
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Param body body EndpointTokenAuthInput true "Token authentication"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /llms/{id}/token-auth [put]
// @Security BearerAuth
func _docLLMTokenAuthPut() {}

// @Summary Get a datasource's token authentication
// @Description Whether gateway requests to the datasource accept access tokens from token issuers, which issuers, and whether App keys are still accepted. Off when never set. Needs datasources read; Enterprise (402 otherwise).
// @Tags datasources
// @Produce json
// @Param id path int true "Datasource ID"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /datasources/{id}/token-auth [get]
// @Security BearerAuth
func _docDatasourceTokenAuthGet() {}

// @Summary Set a datasource's token authentication
// @Description Turns token authentication on or off for gateway requests to the datasource. issuer_ids limits the accepted issuers (empty: every enabled issuer and SPIFFE trust domain; otherwise JWT-SVIDs are refused); allow_app_keys keeps App keys working alongside tokens. Needs datasources write; Enterprise (402 otherwise).
// @Tags datasources
// @Accept json
// @Produce json
// @Param id path int true "Datasource ID"
// @Param body body EndpointTokenAuthInput true "Token authentication"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /datasources/{id}/token-auth [put]
// @Security BearerAuth
func _docDatasourceTokenAuthPut() {}

// @Summary Get a tool's token authentication
// @Description Whether gateway requests to the tool accept access tokens from token issuers, which issuers, and whether App keys are still accepted. Off when never set. Needs tools read; Enterprise (402 otherwise).
// @Tags tools
// @Produce json
// @Param id path int true "Tool ID"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /tools/{id}/token-auth [get]
// @Security BearerAuth
func _docToolTokenAuthGet() {}

// @Summary Set a tool's token authentication
// @Description Turns token authentication on or off for gateway requests to the tool. issuer_ids limits the accepted issuers (empty: every enabled issuer and SPIFFE trust domain; otherwise JWT-SVIDs are refused); allow_app_keys keeps App keys working alongside tokens. Needs tools write; Enterprise (402 otherwise).
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param body body EndpointTokenAuthInput true "Token authentication"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /tools/{id}/token-auth [put]
// @Security BearerAuth
func _docToolTokenAuthPut() {}

// @Summary Get a model router's token authentication
// @Description Whether gateway requests to the model router accept access tokens from token issuers, which issuers, and whether App keys are still accepted. Off when never set. Needs model-routers read; Enterprise (402 otherwise).
// @Tags model-routers
// @Produce json
// @Param id path int true "Model router ID"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /model-routers/{id}/token-auth [get]
// @Security BearerAuth
func _docModelRouterTokenAuthGet() {}

// @Summary Set a model router's token authentication
// @Description Turns token authentication on or off for gateway requests to the model router. issuer_ids limits the accepted issuers (empty: every enabled issuer and SPIFFE trust domain; otherwise JWT-SVIDs are refused); allow_app_keys keeps App keys working alongside tokens. Needs model-routers write; Enterprise (402 otherwise).
// @Tags model-routers
// @Accept json
// @Produce json
// @Param id path int true "Model router ID"
// @Param body body EndpointTokenAuthInput true "Token authentication"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /model-routers/{id}/token-auth [put]
// @Security BearerAuth
func _docModelRouterTokenAuthPut() {}

// @Summary Get a semantic router's token authentication
// @Description Whether gateway requests to the semantic router accept access tokens from token issuers, which issuers, and whether App keys are still accepted. Off when never set. Needs semantic-routers read; Enterprise (402 otherwise).
// @Tags semantic-routers
// @Produce json
// @Param id path int true "Semantic router ID"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /semantic-routers/{id}/token-auth [get]
// @Security BearerAuth
func _docSemanticRouterTokenAuthGet() {}

// @Summary Set a semantic router's token authentication
// @Description Turns token authentication on or off for gateway requests to the semantic router. issuer_ids limits the accepted issuers (empty: every enabled issuer and SPIFFE trust domain; otherwise JWT-SVIDs are refused); allow_app_keys keeps App keys working alongside tokens. Needs semantic-routers write; Enterprise (402 otherwise).
// @Tags semantic-routers
// @Accept json
// @Produce json
// @Param id path int true "Semantic router ID"
// @Param body body EndpointTokenAuthInput true "Token authentication"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /semantic-routers/{id}/token-auth [put]
// @Security BearerAuth
func _docSemanticRouterTokenAuthPut() {}

// @Summary Get a plugin's token authentication
// @Description Whether gateway requests to the plugin accept access tokens from token issuers, which issuers, and whether App keys are still accepted. Off when never set. Needs plugins read; Enterprise (402 otherwise).
// @Tags plugins
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /plugins/{id}/token-auth [get]
// @Security BearerAuth
func _docPluginTokenAuthGet() {}

// @Summary Set a plugin's token authentication
// @Description Turns token authentication on or off for gateway requests to the plugin. issuer_ids limits the accepted issuers (empty: every enabled issuer and SPIFFE trust domain; otherwise JWT-SVIDs are refused); allow_app_keys keeps App keys working alongside tokens. Needs plugins write; Enterprise (402 otherwise).
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Param body body EndpointTokenAuthInput true "Token authentication"
// @Success 200 {object} EndpointTokenAuthResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /plugins/{id}/token-auth [put]
// @Security BearerAuth
func _docPluginTokenAuthPut() {}

// --- App bindings ---

// AppTokenBindingInput binds an App to an issuer's client.
type AppTokenBindingInput struct {
	IssuerID uint `json:"issuer_id"`
	// TenantID and ClientID are the token's tenant and client id claims.
	TenantID string `json:"tenant_id"`
	ClientID string `json:"client_id"`
}

// AppTokenBindingResponse is an App's token binding with its issuer's name.
type AppTokenBindingResponse struct {
	models.AppTokenBinding
	// Issuer names the binding's issuer for readers of the App, who may not
	// list issuers themselves.
	Issuer *TokenIssuerOption `json:"issuer,omitempty"`
}

// @Summary Get an App's token binding
// @Description The issuer client the App is bound to (404 when none), with its issuer's name. Enterprise.
// @Tags apps
// @Produce json
// @Param id path int true "App ID"
// @Success 200 {object} AppTokenBindingResponse
// @Failure 404 {object} ErrorResponse
// @Router /apps/{id}/token-binding [get]
// @Security BearerAuth
func (a *API) getAppTokenBinding(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	b, err := a.tokenAuth.GetBinding(id)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	out := AppTokenBindingResponse{AppTokenBinding: *b}
	iss, err := a.tokenAuth.GetIssuer(b.IssuerID)
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	out.Issuer = &TokenIssuerOption{ID: iss.ID, Name: iss.Name, Slug: iss.Slug, Enabled: iss.Enabled}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Bind an App to an issuer's client
// @Description Creates or changes the App's binding. A client bound to another App answers 409, naming that App (and its id in meta.app_id) when the caller can read it. A new binding is approved; a changed one keeps its approval state. An issuer that accepts Workload Authorization Grants needs an administrator (403 otherwise).
// @Tags apps
// @Accept json
// @Produce json
// @Param id path int true "App ID"
// @Param binding body AppTokenBindingInput true "Binding"
// @Success 200 {object} models.AppTokenBinding
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/{id}/token-binding [put]
// @Security BearerAuth
func (a *API) setAppTokenBinding(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	var in AppTokenBindingInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	// Here, not in SetBinding: this route is its only caller, and between the
	// check and the write only an administrator can make the issuer accept
	// WAGs. It holds for any App, stricter than an approval.
	if err := a.service.CheckTokenBinder(in.IssuerID, currentUserID(c)); err != nil {
		if !writeAdminApprovalRefusal(c, err) {
			respondTokenAuthError(c, err)
		}
		return
	}
	b, err := a.tokenAuth.SetBinding(id, tokenauth.Binding{IssuerID: in.IssuerID, TenantID: in.TenantID, ClientID: in.ClientID}, currentUserID(c))
	var taken *tokenauth.ClientTakenError
	if errors.As(err, &taken) {
		// Do not name an App in a Workspace the caller cannot read; one they
		// can read is named, with its id (meta app_id) for a link.
		if !a.holdsIn(c, taken.WorkspaceID, authz.Read("apps")) {
			if !c.IsAborted() {
				jsonError(c, http.StatusConflict, "Conflict", "the client is already bound to another App")
			}
			return
		}
		writeExternalIDErrorBody(c, http.StatusConflict, "Conflict", taken.Error(), map[string]interface{}{"app_id": taken.AppID})
		return
	}
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": b})
}

// @Summary Remove an App's token binding
// @Tags apps
// @Param id path int true "App ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Router /apps/{id}/token-binding [delete]
// @Security BearerAuth
func (a *API) deleteAppTokenBinding(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	if err := a.tokenAuth.DeleteBinding(id, currentUserID(c)); err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// writeAdminApprovalRefusal answers 403 when an approval, or an activation
// that is one, or a binding by hand was refused because a SPIFFE ID or a
// client that may use Workload Authorization Grants needs an administrator,
// and reports whether it did.
func writeAdminApprovalRefusal(c *gin.Context, err error) bool {
	for _, refusal := range []error{services.ErrSPIFFEApprovalNeedsAdmin, services.ErrWAGApprovalNeedsAdmin} {
		if errors.Is(err, refusal) {
			jsonError(c, http.StatusForbidden, "Forbidden", refusal.Error())
			return true
		}
	}
	return false
}

// respondTokenBindingApprovalError maps an approve or reject failure. A
// project's agent goes through the projects service: its errors keep
// their status and code (writeProjectError), a refusal included.
func respondTokenBindingApprovalError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrTokenBindingNotPending), errors.Is(err, services.ErrAgentInUse):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, services.ErrIdentityAddedMeanwhile):
		jsonError(c, http.StatusConflict, "Conflict", services.ErrIdentityAddedMeanwhile.Error())
	case errors.Is(err, services.ErrAgentSuspended):
		// Suspended while it awaited approval: it still awaits it.
		jsonError(c, http.StatusConflict, "Conflict", "This agent is suspended. Resume it, then approve it.")
	case errors.Is(err, models.ErrAgentRevoked):
		jsonError(c, http.StatusConflict, "Conflict", "This agent is revoked, so it cannot be approved. Reject it instead.")
	case writeAdminApprovalRefusal(c, err):
	case writeProjectErrorIfKnown(c, err):
		// A projects service error (a project agent's approval), answered
		// as the projects API answers it.
	case errors.Is(err, gorm.ErrRecordNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", "Not found")
	default:
		logger.Errorf("token binding approval: %v", err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the approval")
	}
}

// @Summary Approve an App awaiting approval for its token client
// @Description Accepts an App auto-provisioned for a token client while approval was required, or an agent registered in the portal: the App and its key are activated and its token client or SPIFFE ID approved, so it authenticates within the binding push. data is that binding, null for an agent with a generated key only. Activating the App also approves it. 409 when the App is not awaiting approval, or is an agent that was suspended or revoked meanwhile. Needs the publish permission on apps, as activating an App does, and an administrator to approve a SPIFFE ID or an agent that may use Workload Authorization Grants (403 otherwise). Enterprise.
// @Tags apps
// @Produce json
// @Param id path int true "App ID"
// @Success 200 {object} models.AppTokenBinding
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/{id}/token-binding/approve [post]
// @Security BearerAuth
func (a *API) approveAppTokenBinding(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	if _, err := a.service.ApproveTokenBinding(id, currentUserID(c)); err != nil {
		respondTokenBindingApprovalError(c, err)
		return
	}
	b, err := a.tokenAuth.GetBinding(id)
	if errors.Is(err, tokenauth.ErrNotFound) {
		// An agent registered in the portal without a token client.
		b, err = a.approvedSPIFFEBinding(id)
	}
	if err != nil {
		respondTokenAuthError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": b})
}

// approvedSPIFFEBinding is the App's approved SPIFFE binding, or nil (an
// agent with a generated key has none).
func (a *API) approvedSPIFFEBinding(appID uint) (*models.AppTokenBinding, error) {
	bs, err := models.ListAppBindings(a.service.DB, appID)
	if err != nil {
		return nil, err
	}
	for i := range bs {
		if bs[i].Kind == models.AppBindingSPIFFE && bs[i].ApprovalStatus == models.TokenBindingApproved {
			return &bs[i], nil
		}
	}
	return nil, nil
}

// @Summary Reject an App awaiting approval for its token client
// @Description Refuses an App auto-provisioned for a token client while approval was required, or an agent registered in the portal: the App is deleted, or, for a project's agent and one registered with a Workload Authorization Grant, revoked and its client kept refused until its binding or the App is removed. 409 when the App is not awaiting approval, or is an agent in use already. Needs the delete permission on apps, as deleting an App does. Enterprise.
// @Tags apps
// @Param id path int true "App ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /apps/{id}/token-binding/reject [post]
// @Security BearerAuth
func (a *API) rejectAppTokenBinding(c *gin.Context) {
	id, ok := tokenAuthID(c)
	if !ok {
		return
	}
	if err := a.service.RejectTokenBinding(id, currentUserID(c)); err != nil {
		respondTokenBindingApprovalError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
