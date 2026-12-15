package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// storedIssuers is a token auth service over the database for the issuer
// routes: it validates and stores issuers as the Enterprise service does
// (models.TokenIssuer.ApplyDefaults and Validate). Other methods are not
// used by the handlers under test.
type storedIssuers struct {
	tokenauth.Service
	api *API
}

func (s storedIssuers) ListIssuers() ([]models.TokenIssuer, error) {
	return models.ListTokenIssuers(s.api.service.DB)
}

func (s storedIssuers) GetIssuer(id uint) (*models.TokenIssuer, error) {
	var i models.TokenIssuer
	if err := s.api.service.DB.First(&i, id).Error; err != nil {
		return nil, tokenauth.ErrNotFound
	}
	return &i, nil
}

func (s storedIssuers) CreateIssuer(i *models.TokenIssuer, _ uint) error {
	i.ApplyDefaults()
	if err := i.Validate(); err != nil {
		return tokenauth.Invalidf("%v", err)
	}
	return s.api.service.DB.Create(i).Error
}

func (s storedIssuers) UpdateIssuer(i *models.TokenIssuer, _ uint) error {
	i.ApplyDefaults()
	if err := i.Validate(); err != nil {
		return tokenauth.Invalidf("%v", err)
	}
	return s.api.service.DB.Save(i).Error
}

func (s storedIssuers) IssuerStatuses(issuers []models.TokenIssuer) ([]tokenauth.IssuerStatus, error) {
	return make([]tokenauth.IssuerStatus, len(issuers)), nil
}

func withStoredIssuers(t *testing.T) (*API, *models.User, *models.User) {
	t.Helper()
	api, admin, member := setupAuthzAPI(t)
	api.tokenAuth = storedIssuers{api: api}
	return api, admin, member
}

// The user resolution settings of an issuer (contract R12) are saved and
// read back through the API, and refused when invalid.
func TestTokenIssuerUserResolutionSettings(t *testing.T) {
	api, admin, _ := withStoredIssuers(t)
	eng := &models.Group{Name: "Engineering"}
	require.NoError(t, api.service.DB.Create(eng).Error)
	base := func() map[string]any {
		return map[string]any{"name": "Okta", "slug": "okta", "issuer_url": "https://acme.okta.com", "audience": "api://ai", "enabled": true}
	}

	in := base()
	in["jit_provisioning"] = true
	in["email_claim"] = "upn"
	in["groups_claim"] = "groups"
	in["group_mapping"] = map[string]uint{"idp-eng": eng.ID}
	in["default_group_id"] = eng.ID
	w := apitest.PerformAuthRequest(api.router, "POST", "/api/v1/token-auth/issuers", in, admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		Data models.TokenIssuer `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))

	w = apitest.PerformAuthRequest(api.router, "GET", "/api/v1/token-auth/issuers/"+uintStr(created.Data.ID), nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var got struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, true, got.Data["jit_provisioning"])
	assert.Equal(t, "upn", got.Data["email_claim"])
	assert.Equal(t, "name", got.Data["name_claim"], "an empty claim name takes the default")
	assert.Equal(t, "groups", got.Data["groups_claim"])
	assert.Equal(t, map[string]any{"idp-eng": float64(eng.ID)}, got.Data["group_mapping"])
	assert.Equal(t, float64(eng.ID), got.Data["default_group_id"])

	// Off by default.
	in = base()
	in["slug"] = "okta-2"
	w = apitest.PerformAuthRequest(api.router, "POST", "/api/v1/token-auth/issuers", in, admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"jit_provisioning":false`)

	for name, tc := range map[string]struct {
		mod  func(map[string]any)
		want string
	}{
		"unknown team":          {func(m map[string]any) { m["groups_claim"] = "groups"; m["group_mapping"] = map[string]uint{"x": 999} }, "does not exist"},
		"unknown default team":  {func(m map[string]any) { m["groups_claim"] = "groups"; m["default_group_id"] = 999 }, "does not exist"},
		"mapping without claim": {func(m map[string]any) { m["group_mapping"] = map[string]uint{"x": eng.ID} }, "needs a groups claim"},
		"mapping to no team":    {func(m map[string]any) { m["groups_claim"] = "groups"; m["group_mapping"] = map[string]uint{"x": 0} }, "names no group"},
	} {
		t.Run(name, func(t *testing.T) {
			in := base()
			in["slug"] = "bad"
			tc.mod(in)
			w := apitest.PerformAuthRequest(api.router, "POST", "/api/v1/token-auth/issuers", in, admin.APIKey)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), tc.want)
		})
	}
}

// bindTokenIssuer reads the user resolution fields.
func TestBindTokenIssuer_UserResolution(t *testing.T) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body, _ := json.Marshal(map[string]any{"name": "IdP", "slug": "idp", "issuer_url": "https://idp.example.com",
		"jit_provisioning": true, "email_claim": "upn", "name_claim": "given_name", "groups_claim": "roles"})
	c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	authz.WithContext(c, authz.NewContext(7, false, func() (authz.Set, error) { return authz.NewSet(), nil }))
	issuer, ok := (&API{}).bindTokenIssuer(c, nil)
	require.True(t, ok, w.Body.String())
	assert.True(t, issuer.JITProvisioning)
	assert.Equal(t, "upn", issuer.EmailClaim)
	assert.Equal(t, "given_name", issuer.NameClaim)
	assert.Equal(t, "roles", issuer.GroupsClaim)
}

// /users/{id}/external-identities: full administrators link, list and
// unlink a user's token subjects; a subject is linked once.
func TestUserExternalIdentitiesRoutes(t *testing.T) {
	api, admin, member := withStoredIssuers(t)
	issuer := &models.TokenIssuer{Name: "Okta", Slug: "okta", IssuerURL: "https://acme.okta.com", Audience: "api://ai", Enabled: true}
	require.NoError(t, api.service.DB.Create(issuer).Error)
	path := "/api/v1/users/" + uintStr(member.ID) + "/external-identities"

	w := apitest.PerformAuthRequest(api.router, "POST", path, map[string]any{"issuer_id": issuer.ID, "subject": "00u-member"}, admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var link struct {
		Data UserExternalIdentityResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &link))
	assert.Equal(t, "00u-member", link.Data.Subject)
	assert.Equal(t, "okta", link.Data.IssuerSlug)
	assert.Equal(t, models.ExternalIdentityLinkedByAdmin, link.Data.Source)

	w = apitest.PerformAuthRequest(api.router, "POST", "/api/v1/users/"+uintStr(admin.ID)+"/external-identities", map[string]any{"issuer_id": issuer.ID, "subject": "00u-member"}, admin.APIKey)
	assert.Equal(t, http.StatusConflict, w.Code, "a subject is linked to one user")
	w = apitest.PerformAuthRequest(api.router, "POST", path, map[string]any{"issuer_id": 999, "subject": "x"}, admin.APIKey)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = apitest.PerformAuthRequest(api.router, "POST", path, map[string]any{"issuer_id": issuer.ID, "subject": " "}, admin.APIKey)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	w = apitest.PerformAuthRequest(api.router, "POST", "/api/v1/users/9999/external-identities", map[string]any{"issuer_id": issuer.ID, "subject": "y"}, admin.APIKey)
	assert.Equal(t, http.StatusNotFound, w.Code)

	w = apitest.PerformAuthRequest(api.router, "GET", path, nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"subject":"00u-member"`)
	assert.Contains(t, w.Body.String(), `"issuer_name":"Okta"`)

	// Not for anyone but a full administrator: the member cannot link a
	// subject to themselves.
	w = apitest.PerformAuthRequest(api.router, "POST", path, map[string]any{"issuer_id": issuer.ID, "subject": "00u-self"}, member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code)
	w = apitest.PerformAuthRequest(api.router, "GET", path, nil, member.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code)

	w = apitest.PerformAuthRequest(api.router, "DELETE", "/api/v1/users/"+uintStr(admin.ID)+"/external-identities/"+uintStr(link.Data.ID), nil, admin.APIKey)
	assert.Equal(t, http.StatusNotFound, w.Code, "another user's link")
	w = apitest.PerformAuthRequest(api.router, "DELETE", path+"/"+uintStr(link.Data.ID), nil, admin.APIKey)
	assert.Equal(t, http.StatusNoContent, w.Code)
	res, err := api.service.ResolveTokenUser(t.Context(), services.TokenUserRequest{IssuerID: issuer.ID, Subject: "00u-member"})
	require.NoError(t, err)
	assert.Equal(t, services.TokenUserNotProvisioned, res.Status)
}

// keptAudit keeps the audit records it is given.
type keptAudit struct {
	audit.Service
	recs []*models.AuditRecord
}

func (k *keptAudit) Record(_ context.Context, rec *models.AuditRecord) error {
	k.recs = append(k.recs, rec)
	return nil
}

// Changing an issuer's URL through the API drops the links of its
// subjects and records it in the audit trail; an edit that keeps the URL,
// subject claim and adapter keeps them and records nothing.
func TestUpdateTokenIssuerDropsUserLinks(t *testing.T) {
	api, admin, member := withStoredIssuers(t)
	trail := &keptAudit{}
	api.service.SetAuditService(trail)
	issuer := &models.TokenIssuer{Name: "Okta", Slug: "okta", IssuerURL: "https://acme.okta.com", Audience: "api://ai", Enabled: true}
	require.NoError(t, api.service.DB.Create(issuer).Error)
	_, err := api.service.LinkUserExternalIdentity(member.ID, issuer.ID, "00u-member")
	require.NoError(t, err)
	path := "/api/v1/token-auth/issuers/" + uintStr(issuer.ID)
	body := map[string]any{"name": "Okta (prod)", "slug": "okta", "issuer_url": "https://acme.okta.com", "audience": "api://ai", "enabled": true}

	w := apitest.PerformAuthRequest(api.router, "PUT", path, body, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	links, err := api.service.ListUserExternalIdentities(member.ID)
	require.NoError(t, err)
	assert.Len(t, links, 1, "the name changed, not what a subject id means")
	assert.Empty(t, trail.recs)

	body["issuer_url"] = "https://other.okta.com"
	w = apitest.PerformAuthRequest(api.router, "PUT", path, body, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	links, err = api.service.ListUserExternalIdentities(member.ID)
	require.NoError(t, err)
	assert.Empty(t, links)
	require.Len(t, trail.recs, 1)
	rec := trail.recs[0]
	assert.Equal(t, "token_issuer", rec.ResourceType)
	assert.Equal(t, uintStr(issuer.ID), rec.ResourceID)
	assert.Equal(t, admin.ID, rec.UserID)
	assert.Contains(t, string(rec.Diff), `"links_dropped":1`)
}
