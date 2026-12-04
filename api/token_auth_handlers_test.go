package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bindTokenIssuer: "[redacted]" keeps the stored header value, and adding or
// changing a $SECRET/ or $ENV/ reference needs secrets read (issuer routes
// are full-admin, so this guards a narrowed admin role).
func TestBindTokenIssuer(t *testing.T) {
	run := func(perms authz.Set, stored *models.TokenIssuer, in map[string]any) (*models.TokenIssuer, int) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		body, _ := json.Marshal(in)
		c.Request = httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(body))
		authz.WithContext(c, authz.NewContext(7, false, func() (authz.Set, error) { return perms, nil }))
		issuer, _ := (&API{}).bindTokenIssuer(c, stored)
		return issuer, w.Code
	}
	noSecrets := authz.NewSet(authz.Write("llms"))
	secretReader := authz.NewSet(authz.Read("secrets"))
	input := func(headers map[string]string, issuerURL string) map[string]any {
		return map[string]any{"name": "IdP", "slug": "idp", "issuer_url": issuerURL, "request_headers": headers}
	}

	t.Run("new reference needs secrets read", func(t *testing.T) {
		_, code := run(noSecrets, nil, input(map[string]string{"X-Key": "$SECRET/IDP_KEY"}, "https://idp.example.com"))
		assert.Equal(t, http.StatusForbidden, code)
		_, code = run(noSecrets, nil, input(nil, "$ENV/IDP_URL"))
		assert.Equal(t, http.StatusForbidden, code)
		issuer, code := run(secretReader, nil, input(map[string]string{"X-Key": "$SECRET/IDP_KEY"}, "https://idp.example.com"))
		require.NotNil(t, issuer, code)
		assert.Equal(t, "$SECRET/IDP_KEY", issuer.RequestHeaders["X-Key"])
	})

	t.Run("redacted keeps the stored value", func(t *testing.T) {
		stored := &models.TokenIssuer{IssuerURL: "https://idp.example.com",
			RequestHeaders: map[string]string{"X-Key": "$SECRET/IDP_KEY", "X-Lit": "s3cret"}}
		issuer, code := run(noSecrets, stored, input(map[string]string{"X-Key": models.CredentialRedacted, "X-Lit": models.CredentialRedacted}, "https://idp.example.com"))
		require.NotNil(t, issuer, code)
		assert.Equal(t, "$SECRET/IDP_KEY", issuer.RequestHeaders["X-Key"], "keeping a reference needs nothing extra")
		assert.Equal(t, "s3cret", issuer.RequestHeaders["X-Lit"])
	})

	t.Run("redacted without a stored value is refused", func(t *testing.T) {
		issuer, code := run(secretReader, nil, input(map[string]string{"X-Key": models.CredentialRedacted}, "https://idp.example.com"))
		assert.Nil(t, issuer)
		assert.Equal(t, http.StatusBadRequest, code)
	})
}

func TestSerializeTokenIssuer_RedactsLiteralHeaders(t *testing.T) {
	out := serializeTokenIssuer(models.TokenIssuer{RequestHeaders: map[string]string{"X-Lit": "s3cret", "X-Ref": "$SECRET/IDP_KEY"}})
	assert.Equal(t, models.CredentialRedacted, out.RequestHeaders["X-Lit"])
	assert.Equal(t, "$SECRET/IDP_KEY", out.RequestHeaders["X-Ref"])
	assert.NotNil(t, out.AdditionalClaims)
}

// statusesService returns fixed issuer statuses; the other methods are not
// used by serializeTokenIssuersWithStatus.
type statusesService struct {
	tokenauth.Service
	statuses []tokenauth.IssuerStatus
}

func (s statusesService) IssuerStatuses([]models.TokenIssuer) ([]tokenauth.IssuerStatus, error) {
	return s.statuses, nil
}

// A service that returns fewer statuses than issuers (or none) gives the
// issuers without one an empty status instead of panicking.
func TestSerializeTokenIssuersWithStatus_ShortOrNilStatuses(t *testing.T) {
	issuers := []models.TokenIssuer{{Name: "A"}, {Name: "B"}}
	for name, statuses := range map[string][]tokenauth.IssuerStatus{
		"nil":   nil,
		"short": {{UsedBy: []string{"LLM gpt-4o"}, Problem: "bad"}},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := (&API{tokenAuth: statusesService{statuses: statuses}}).serializeTokenIssuersWithStatus(issuers)
			require.NoError(t, err)
			require.Len(t, out, 2)
			for i, r := range out {
				require.NotNil(t, r.Status, "issuer %d", i)
				assert.NotNil(t, r.Status.UsedBy, "issuer %d", i)
			}
			assert.Equal(t, tokenauth.IssuerStatus{UsedBy: []string{}}, *out[1].Status)
			if name == "short" {
				assert.Equal(t, statuses[0], *out[0].Status)
			}
		})
	}
}

// An App that template mappings clone cannot be deleted (409 naming the
// mappings); the check is core, so it holds in both editions.
func TestDeleteApp_TemplateOfMappingIsRefused(t *testing.T) {
	api, db := setupTestAPI(t)
	user := &models.User{Email: "probe-template@tyk.io", Name: "Probe"}
	require.NoError(t, db.Create(user).Error)
	app := &models.App{Name: "Template", UserID: user.ID}
	require.NoError(t, db.Create(app).Error)
	require.NoError(t, db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "billing.read", TemplateAppID: app.ID}).Error)

	w := performRequest(api.router, "DELETE", "/api/v1/apps/"+uintStr(app.ID), nil)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "billing.read")

	_, err := api.service.GetAppByID(app.ID)
	require.NoError(t, err, "the App is kept")
	var tmpl *services.AppIsTemplateError
	assert.ErrorAs(t, api.service.DeleteApp(app.ID), &tmpl)

	require.NoError(t, db.Where("template_app_id = ?", app.ID).Delete(&models.TokenAuthTemplateMapping{}).Error)
	w = performRequest(api.router, "DELETE", "/api/v1/apps/"+uintStr(app.ID), nil)
	assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
}

// issuersService serves fixed issuers and one endpoint's token auth; the
// other methods are not used by the handlers under test.
type issuersService struct {
	tokenauth.Service
	issuers  []models.TokenIssuer
	endpoint *models.EndpointTokenAuth
}

func (s issuersService) ListIssuers() ([]models.TokenIssuer, error) { return s.issuers, nil }
func (s issuersService) GetEndpoint(string, uint) (*models.EndpointTokenAuth, error) {
	return s.endpoint, nil
}

var optionIssuers = []models.TokenIssuer{
	{ID: 1, Name: "Entra", Slug: "entra", Enabled: true, IssuerURL: "https://login.example.com/t1", Audience: "api://x", RequestHeaders: map[string]string{"X-Key": "s3cret"}},
	{ID: 2, Name: "Okta", Slug: "okta", Enabled: false, IssuerURL: "https://okta.example.com"},
}

// GET /token-auth/issuer-options: 403 without write on an endpoint resource
// or on Apps; an App writer (who binds an App's client) and a writer in one
// Workspace only get the names, and never an issuer's configuration.
func TestListTokenIssuerOptions(t *testing.T) {
	run := func(g authz.Grants) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		authz.WithContext(c, authz.NewGrantsContext(7, false, func() (authz.Grants, error) { return g, nil }))
		(&API{tokenAuth: issuersService{issuers: optionIssuers}}).listTokenIssuerOptions(c)
		return w
	}

	w := run(authz.GlobalGrants(authz.NewSet(authz.Read("llms"), authz.Read("apps"))))
	assert.Equal(t, http.StatusForbidden, w.Code, "read on endpoints and Apps is not enough")

	w = run(authz.GlobalGrants(authz.NewSet(authz.Write("apps"))))
	require.Equal(t, http.StatusOK, w.Code, "an App writer picks the issuer of the App's client: %s", w.Body.String())
	assert.NotContains(t, w.Body.String(), "s3cret")
	assert.NotContains(t, w.Body.String(), "login.example.com")

	w = run(authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{3: authz.NewSet(authz.Write("tools"))}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Data []map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	require.Len(t, body.Data, 2)
	for _, o := range body.Data {
		keys := make([]string, 0, len(o))
		for k := range o {
			keys = append(keys, k)
		}
		assert.ElementsMatch(t, []string{"id", "name", "slug", "enabled"}, keys)
	}
	assert.Equal(t, "entra", body.Data[0]["slug"])
	assert.NotContains(t, w.Body.String(), "s3cret")
	assert.NotContains(t, w.Body.String(), "login.example.com")
}

// An endpoint's token-auth GET names its accepted issuers, skipping ids that
// no longer exist, and names none when it accepts every enabled issuer.
func TestGetEndpointTokenAuth_NamesIssuers(t *testing.T) {
	run := func(e *models.EndpointTokenAuth) map[string]any {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
		c.Params = gin.Params{{Key: "id", Value: "5"}}
		(&API{tokenAuth: issuersService{issuers: optionIssuers, endpoint: e}}).getEndpointTokenAuth("llm")(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.NotContains(t, w.Body.String(), "s3cret")
		var body struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return body.Data
	}

	out := run(&models.EndpointTokenAuth{ObjectType: "llm", ObjectID: 5, Enabled: true, IssuerIDs: []uint{2, 99}})
	require.Len(t, out["issuers"], 1, "the deleted issuer 99 is skipped")
	assert.Equal(t, map[string]any{"id": float64(2), "name": "Okta", "slug": "okta", "enabled": false}, out["issuers"].([]any)[0])

	out = run(&models.EndpointTokenAuth{ObjectType: "llm", ObjectID: 5, Enabled: true})
	assert.NotContains(t, out, "issuers", "every enabled issuer: none named")
}
