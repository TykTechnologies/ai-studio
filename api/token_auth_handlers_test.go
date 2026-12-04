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
