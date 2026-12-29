package models_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const tokenAuthTestKey = "token-auth-unit-test-key"

func newTestIssuer(slug string) *models.TokenIssuer {
	return &models.TokenIssuer{Name: "Issuer " + slug, Slug: slug, IssuerURL: "https://idp.example.com/" + slug, Audience: "api://ai-gateway", Enabled: true}
}

func TestTokenAuthSettingsDefaults(t *testing.T) {
	db := pgtest.OpenSQLite(t)

	s, err := models.GetTokenAuthSettings(db)
	require.NoError(t, err)
	assert.Equal(t, 3600, s.JWKSCacheTTLSeconds)
	assert.Equal(t, 86400, s.JWKSMaxStaleSeconds)
	assert.Equal(t, 30, s.TokenLeewaySeconds)
	assert.Equal(t, 10, s.ProvisionTimeoutSeconds)
	assert.False(t, s.AutoProvisionEnabled)
	require.NoError(t, s.Validate())

	// A leeway of 0 is a setting, not "use the default".
	s.TokenLeewaySeconds = 0
	require.NoError(t, models.SaveTokenAuthSettings(db, &s))
	s.TokenLeewaySeconds = 5
	require.NoError(t, models.SaveTokenAuthSettings(db, &s))
	s.TokenLeewaySeconds = 0
	require.NoError(t, models.SaveTokenAuthSettings(db, &s))
	got, err := models.GetTokenAuthSettings(db)
	require.NoError(t, err)
	assert.Equal(t, 0, got.TokenLeewaySeconds)
	var n int64
	require.NoError(t, db.Model(&models.TokenAuthSettings{}).Count(&n).Error)
	assert.Equal(t, int64(1), n, "one settings row")
}

func TestTokenAuthSettingsValidate(t *testing.T) {
	uid := uint(7)
	for name, tc := range map[string]struct {
		mut func(*models.TokenAuthSettings)
		err string
	}{
		"ttl low":              {func(s *models.TokenAuthSettings) { s.JWKSCacheTTLSeconds = 59 }, "jwks_cache_ttl_seconds"},
		"ttl high":             {func(s *models.TokenAuthSettings) { s.JWKSCacheTTLSeconds = 86401 }, "jwks_cache_ttl_seconds"},
		"stale low":            {func(s *models.TokenAuthSettings) { s.JWKSMaxStaleSeconds = 59 }, "jwks_max_stale_seconds"},
		"leeway negative":      {func(s *models.TokenAuthSettings) { s.TokenLeewaySeconds = -1 }, "token_leeway_seconds"},
		"leeway high":          {func(s *models.TokenAuthSettings) { s.TokenLeewaySeconds = 301 }, "token_leeway_seconds"},
		"timeout low":          {func(s *models.TokenAuthSettings) { s.ProvisionTimeoutSeconds = 2 }, "provision_timeout_seconds"},
		"timeout high":         {func(s *models.TokenAuthSettings) { s.ProvisionTimeoutSeconds = 31 }, "provision_timeout_seconds"},
		"provision, no user":   {func(s *models.TokenAuthSettings) { s.AutoProvisionEnabled = true }, "system user"},
		"provision, with user": {func(s *models.TokenAuthSettings) { s.AutoProvisionEnabled, s.SystemUserID = true, &uid }, ""},
		"bounds are inclusive": {func(s *models.TokenAuthSettings) {
			s.JWKSCacheTTLSeconds, s.TokenLeewaySeconds, s.ProvisionTimeoutSeconds = 60, 300, 3
		}, ""},
		"upper bounds included": {func(s *models.TokenAuthSettings) { s.JWKSCacheTTLSeconds, s.ProvisionTimeoutSeconds = 86400, 30 }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s := models.DefaultTokenAuthSettings()
			tc.mut(&s)
			err := s.Validate()
			if tc.err == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}
}

func TestTokenIssuerValidate(t *testing.T) {
	for name, tc := range map[string]struct {
		mut func(*models.TokenIssuer)
		err string
	}{
		"valid":             {func(*models.TokenIssuer) {}, ""},
		"no name":           {func(i *models.TokenIssuer) { i.Name = " " }, "name"},
		"bad slug":          {func(i *models.TokenIssuer) { i.Slug = "Bad Slug" }, "slug"},
		"no issuer":         {func(i *models.TokenIssuer) { i.IssuerURL = "" }, "issuer URL is required"},
		"no audience":       {func(i *models.TokenIssuer) { i.Audience = "" }, "audience is required"},
		"blank audience":    {func(i *models.TokenIssuer) { i.Audience = "  " }, "allow_any_audience"},
		"waived audience":   {func(i *models.TokenIssuer) { i.Audience, i.AllowAnyAudience = "", true }, ""},
		"http issuer":       {func(i *models.TokenIssuer) { i.IssuerURL = "http://idp.example.com" }, "https"},
		"relative issuer":   {func(i *models.TokenIssuer) { i.IssuerURL = "idp.example.com" }, "absolute"},
		"http jwks":         {func(i *models.TokenIssuer) { i.JWKSURI = "http://idp.example.com/keys" }, "JWKS URI"},
		"reference issuer":  {func(i *models.TokenIssuer) { i.IssuerURL = "$SECRET/IDP_URL" }, ""},
		"reference jwks":    {func(i *models.TokenIssuer) { i.JWKSURI = "$SECRET/IDP_JWKS" }, ""},
		"blank claim":       {func(i *models.TokenIssuer) { i.ClientIDClaim = " " }, "client id claim"},
		"blank extra claim": {func(i *models.TokenIssuer) { i.AdditionalClaims = map[string]string{"": "x"} }, "additional claim"},
		"bad header name":   {func(i *models.TokenIssuer) { i.RequestHeaders = map[string]string{"Bad Header": "x"} }, "header name"},
		"duplicate header": {func(i *models.TokenIssuer) {
			i.RequestHeaders = map[string]string{"authorization": "a", "Authorization": "b"}
		}, "given twice"},
		"good header":          {func(i *models.TokenIssuer) { i.RequestHeaders = map[string]string{"Authorization": "Bearer x"} }, ""},
		"dot path extra claim": {func(i *models.TokenIssuer) { i.AdditionalClaims = map[string]string{"ext.org": "tyk"} }, ""},
		"generic adapter":      {func(i *models.TokenIssuer) { i.Adapter = "generic" }, ""},
		"entra adapter":        {func(i *models.TokenIssuer) { i.Adapter = "entra" }, ""},
		"unknown adapter":      {func(i *models.TokenIssuer) { i.Adapter = "okta" }, `adapter "okta" is not supported; use one of: generic, entra`},
		"subject mode always":  {func(i *models.TokenIssuer) { i.SubjectMode = "always" }, ""},
		"subject mode never":   {func(i *models.TokenIssuer) { i.SubjectMode = "never" }, ""},
		"unknown subject mode": {func(i *models.TokenIssuer) { i.SubjectMode = "sometimes" }, `subject mode "sometimes" is not supported; use one of: auto, always, never`},
	} {
		t.Run(name, func(t *testing.T) {
			i := newTestIssuer("idp")
			i.ApplyDefaults()
			tc.mut(i)
			err := i.Validate()
			if tc.err == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}

	assert.NoError(t, models.ValidateTokenIssuerURL("https://login.example.com/tenant/v2.0"))
	assert.Error(t, models.ValidateTokenIssuerURL("http://login.example.com"))
	assert.Error(t, models.ValidateTokenIssuerURL("https://"))
}

func TestTokenIssuerClaimDefaults(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	i := newTestIssuer("defaults")
	i.PermissionsClaim = "roles"
	require.NoError(t, db.Create(i).Error)

	var got models.TokenIssuer
	require.NoError(t, db.First(&got, i.ID).Error)
	assert.Equal(t, "tid", got.TenantClaim)
	assert.Equal(t, "azp", got.ClientIDClaim)
	assert.Equal(t, "sub", got.SubjectClaim)
	assert.Equal(t, "roles", got.PermissionsClaim, "a set claim name is kept")
	assert.Equal(t, "generic", got.Adapter)
	assert.Equal(t, "auto", got.SubjectMode)

}

// A literal header value is stored encrypted, a reference as written; both
// read back as written; one that does not decrypt reads as
// RefusedCredential.
func TestTokenIssuerRequestHeadersAtRest(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", tokenAuthTestKey)
	db := pgtest.OpenSQLite(t)

	headers := map[string]string{"Authorization": "Bearer private-jwks-token", "X-Ref": "$SECRET/JWKS_TOKEN"}
	i := newTestIssuer("headers")
	i.RequestHeaders = headers
	require.NoError(t, db.Create(i).Error)
	assert.Equal(t, "Bearer private-jwks-token", i.RequestHeaders["Authorization"], "the caller gets plaintext back")
	assert.Equal(t, "Bearer private-jwks-token", headers["Authorization"], "the caller's map is not changed")

	var raw string
	require.NoError(t, db.Raw("SELECT request_headers FROM token_issuers WHERE id = ?", i.ID).Scan(&raw).Error)
	assert.NotContains(t, raw, "private-jwks-token")
	assert.Contains(t, raw, "$ENC/")
	assert.Contains(t, raw, "$SECRET/JWKS_TOKEN")

	var got models.TokenIssuer
	require.NoError(t, db.First(&got, i.ID).Error)
	assert.Equal(t, headers, got.RequestHeaders)

	// An unchanged save does not encrypt twice.
	require.NoError(t, db.Save(&got).Error)
	var again models.TokenIssuer
	require.NoError(t, db.First(&again, i.ID).Error)
	assert.Equal(t, headers, again.RequestHeaders)

	t.Setenv("TYK_AI_SECRET_KEY", "another-unit-test-key")
	var other models.TokenIssuer
	require.NoError(t, db.First(&other, i.ID).Error)
	assert.Equal(t, secrets.RefusedCredential, other.RequestHeaders["Authorization"])
	assert.Equal(t, "$SECRET/JWKS_TOKEN", other.RequestHeaders["X-Ref"])
}

// The issuer's references are recorded, survive the startup backfill, and
// go with the issuer.
func TestTokenIssuerSecretReferences(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	refs := func() []string {
		var names []string
		require.NoError(t, db.Model(&models.SecretReference{}).
			Where("object_type = ?", models.SecretRefObjectTokenIssuer).Order("secret_name").
			Pluck("secret_name", &names).Error)
		return names
	}

	i := newTestIssuer("refs")
	i.IssuerURL = "$SECRET/IDP_ISSUER"
	i.JWKSURI = "$SECRET/IDP_JWKS"
	i.RequestHeaders = map[string]string{"Authorization": "$SECRET/IDP_TOKEN", "X-Literal": "plain"}
	require.NoError(t, db.Create(i).Error)
	assert.Equal(t, []string{"IDP_ISSUER", "IDP_JWKS", "IDP_TOKEN"}, refs())

	require.NoError(t, models.BackfillSecretReferences(db))
	assert.Equal(t, []string{"IDP_ISSUER", "IDP_JWKS", "IDP_TOKEN"}, refs(), "kept by the startup backfill")

	i.JWKSURI = ""
	require.NoError(t, db.Save(i).Error)
	assert.Equal(t, []string{"IDP_ISSUER", "IDP_TOKEN"}, refs())

	require.NoError(t, db.Delete(i).Error)
	assert.Empty(t, refs())
}

// A client belongs to one App, and an App has one binding, on both
// engines.
func TestAppTokenBindingUnique_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		bind := func(appID, issuerID uint, tenant, client string) error {
			return db.Create(&models.AppTokenBinding{AppID: appID, IssuerID: issuerID, TenantID: tenant, ClientID: client, ApprovalStatus: models.TokenBindingApproved}).Error
		}
		require.NoError(t, bind(1, 1, "t1", "client-a"))
		assert.Error(t, bind(2, 1, "t1", "client-a"), "same issuer, tenant and client")
		require.NoError(t, bind(3, 1, "t2", "client-a"), "another tenant")
		require.NoError(t, bind(4, 2, "t1", "client-a"), "another issuer")
		require.NoError(t, bind(5, 1, "", "client-a"), "no tenant claim")
		assert.Error(t, bind(6, 1, "", "client-a"), "no tenant claim, same client")
		assert.Error(t, bind(1, 1, "t1", "client-b"), "an App has one binding")

		var n int64
		require.NoError(t, db.Model(&models.AppTokenBinding{}).Count(&n).Error)
		assert.Equal(t, int64(4), n)
	})
}

func TestAppTokenBindingRoundTrip(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	b := &models.AppTokenBinding{
		AppID: 9, IssuerID: 1, TenantID: "t", ClientID: "c", ApprovalStatus: models.TokenBindingPending,
		ProvisionedPermissions: []string{"ai.chat", "ai.tools"}, ProvisionedTemplateIDs: []uint{3, 4}, AutoProvisioned: true,
	}
	require.NoError(t, db.Create(b).Error)
	got, err := models.GetAppTokenBinding(db, 9)
	require.NoError(t, err)
	assert.Equal(t, b.ProvisionedPermissions, got.ProvisionedPermissions)
	assert.Equal(t, b.ProvisionedTemplateIDs, got.ProvisionedTemplateIDs)
	assert.True(t, got.AutoProvisioned)
	assert.Equal(t, models.TokenBindingPending, got.ApprovalStatus)
}

func TestAppDeleteDeletesTokenBinding(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	keep := &models.App{Name: "keep"}
	gone := &models.App{Name: "gone"}
	require.NoError(t, db.Create(keep).Error)
	require.NoError(t, db.Create(gone).Error)
	for _, a := range []*models.App{keep, gone} {
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, ClientID: a.Name, ApprovalStatus: models.TokenBindingApproved}).Error)
	}

	require.NoError(t, gone.Delete(db))

	_, err := models.GetAppTokenBinding(db, gone.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = models.GetAppTokenBinding(db, keep.ID)
	assert.NoError(t, err)
	// The client is free for another App.
	assert.NoError(t, db.Create(&models.AppTokenBinding{AppID: 99, IssuerID: 1, ClientID: "gone", ApprovalStatus: models.TokenBindingApproved}).Error)
}

func TestEndpointTokenAuthRoundTrip(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	_, err := models.GetEndpointTokenAuth(db, models.EndpointTypeLLM, 1)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound, "no row: token auth is off")

	e := &models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: 1, Enabled: true, IssuerIDs: []uint{2, 5}}
	require.NoError(t, models.SaveEndpointTokenAuth(db, e))
	e.AllowAppKeys = true
	require.NoError(t, models.SaveEndpointTokenAuth(db, e))
	got, err := models.GetEndpointTokenAuth(db, models.EndpointTypeLLM, 1)
	require.NoError(t, err)
	assert.True(t, got.Enabled)
	assert.True(t, got.AllowAppKeys)
	assert.Equal(t, []uint{2, 5}, got.IssuerIDs)

	all, err := models.ListEndpointTokenAuth(db)
	require.NoError(t, err)
	assert.Len(t, all, 1)
	assert.ElementsMatch(t, []string{"llm", "datasource", "tool", "model_router", "semantic_router", "plugin"}, models.TokenAuthEndpointTypes)
}

// Deleting an endpoint deletes its token auth row, and only its own.
func TestEndpointDeleteDeletesTokenAuth(t *testing.T) {
	db := pgtest.OpenSQLite(t)

	llm := &models.LLM{Name: "llm"}
	require.NoError(t, db.Create(llm).Error)
	tool := &models.Tool{Name: "tool"}
	require.NoError(t, db.Create(tool).Error)
	ds := &models.Datasource{Name: "ds"}
	require.NoError(t, db.Create(ds).Error)
	mr := &models.ModelRouter{Name: "mr", Slug: "mr"}
	require.NoError(t, db.Create(mr).Error)
	sr := &models.SemanticRouter{Name: "sr", Slug: "sr"}
	require.NoError(t, db.Create(sr).Error)

	cases := []struct {
		typ string
		id  uint
		del func() error
	}{
		{models.EndpointTypeLLM, llm.ID, func() error { return llm.Delete(db) }},
		{models.EndpointTypeTool, tool.ID, func() error { return tool.Delete(db) }},
		{models.EndpointTypeDatasource, ds.ID, func() error { return ds.Delete(db) }},
		{models.EndpointTypeModelRouter, mr.ID, func() error { return mr.Delete(db) }},
		{models.EndpointTypeSemanticRouter, sr.ID, func() error { return sr.Delete(db) }},
	}
	for _, c := range cases {
		require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: c.typ, ObjectID: c.id, Enabled: true}))
		// Another kind of endpoint with the same id keeps its row.
		require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypePlugin, ObjectID: c.id, Enabled: true}))
	}
	for _, c := range cases {
		t.Run(c.typ, func(t *testing.T) {
			require.NoError(t, c.del())
			_, err := models.GetEndpointTokenAuth(db, c.typ, c.id)
			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
			_, err = models.GetEndpointTokenAuth(db, models.EndpointTypePlugin, c.id)
			assert.NoError(t, err)
		})
	}
}

func TestTokenAuthTemplateMappingUniqueTag(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	yes := true
	require.NoError(t, db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "ai.chat", TemplateAppID: 1, RequireApproval: &yes}).Error)
	require.NoError(t, db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "ai.tools", TemplateAppID: 1}).Error)
	assert.Error(t, db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "ai.chat", TemplateAppID: 2}).Error)

	got, err := models.ListTokenAuthTemplateMappings(db)
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, "ai.chat", got[0].PermissionTag)
	require.NotNil(t, got[0].RequireApproval)
	assert.True(t, *got[0].RequireApproval)
	assert.Nil(t, got[1].RequireApproval, "nil follows the settings default")
}

func TestTokenIssuerSlugUnique(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.Create(newTestIssuer("dup")).Error)
	err := db.Create(newTestIssuer("dup")).Error
	require.Error(t, err)
	assert.True(t, strings.Contains(strings.ToLower(err.Error()), "unique"))
}

// Issuers stored without an audience before 2.4.0 accepted any audience:
// the start-up backfill gives them the waiver, so they keep doing so and
// still validate; issuers with an audience are left alone.
func TestBackfillTokenIssuerAudienceWaiver(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	old := newTestIssuer("old")
	old.Audience = ""
	blank := newTestIssuer("blank")
	blank.Audience = " "
	withAud := newTestIssuer("with-aud")
	for _, i := range []*models.TokenIssuer{old, blank, withAud} {
		require.NoError(t, db.Create(i).Error)
	}
	require.NoError(t, db.Exec("UPDATE token_issuers SET audience = NULL WHERE id = ?", old.ID).Error)

	require.NoError(t, models.BackfillTokenIssuerAudienceWaiver(db))
	require.NoError(t, models.BackfillTokenIssuerAudienceWaiver(db), "runs on every start")

	for _, tc := range []struct {
		i    *models.TokenIssuer
		want bool
	}{{old, true}, {blank, true}, {withAud, false}} {
		var got models.TokenIssuer
		require.NoError(t, db.First(&got, tc.i.ID).Error)
		assert.Equal(t, tc.want, got.AllowAnyAudience, tc.i.Slug)
		assert.NoError(t, got.Validate(), tc.i.Slug)
	}
}

// The settings an issuer that accepts WAGs needs: sub as the client id
// claim, a fixed tenant and a token lifetime of 60 to 3600 seconds.
func TestTokenIssuerValidateWAG(t *testing.T) {
	pinned := func(i *models.TokenIssuer) {
		i.ClientIDClaim, i.TenantClaim, i.AdditionalClaims = "sub", "org.id", map[string]string{"org.id": "tyk"}
	}
	for name, tc := range map[string]struct {
		mut func(*models.TokenIssuer)
		err string
	}{
		"pinned tenant":      {func(*models.TokenIssuer) {}, ""},
		"tenant is iss":      {func(i *models.TokenIssuer) { i.TenantClaim, i.AdditionalClaims = "iss", nil }, ""},
		"client id azp":      {func(i *models.TokenIssuer) { i.ClientIDClaim = "azp" }, "client id claim"},
		"client id SUB":      {func(i *models.TokenIssuer) { i.ClientIDClaim = "SUB" }, "client id claim"},
		"tenant not pinned":  {func(i *models.TokenIssuer) { i.AdditionalClaims = nil }, "fix the tenant"},
		"other claim pinned": {func(i *models.TokenIssuer) { i.AdditionalClaims = map[string]string{"org": "tyk"} }, "fix the tenant"},
		"blank tenant":       {func(i *models.TokenIssuer) { i.AdditionalClaims = map[string]string{"org.id": " "} }, "fix the tenant"},
		"lifetime 59":        {func(i *models.TokenIssuer) { i.WAGTokenTTLSeconds = 59 }, "between 60 and 3600"},
		"lifetime 60":        {func(i *models.TokenIssuer) { i.WAGTokenTTLSeconds = 60 }, ""},
		"lifetime 3600":      {func(i *models.TokenIssuer) { i.WAGTokenTTLSeconds = 3600 }, ""},
		"lifetime 3601":      {func(i *models.TokenIssuer) { i.WAGTokenTTLSeconds = 3601 }, "between 60 and 3600"},
		"negative lifetime":  {func(i *models.TokenIssuer) { i.WAGTokenTTLSeconds = -1 }, "between 60 and 3600"},
	} {
		t.Run(name, func(t *testing.T) {
			i := newTestIssuer("wag")
			pinned(i)
			i.ApplyDefaults()
			assert.Equal(t, 600, i.WAGTokenTTLSeconds, "the default lifetime")
			tc.mut(i)
			assert.NoError(t, i.Validate(), "not checked while the issuer does not accept WAGs")
			i.AcceptWAG = true
			err := i.Validate()
			if tc.err == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.err)
		})
	}
}

// A database from before the WAG columns upgrades with WAG off, the default
// lifetime and an empty origin on its rows.
func TestWAGColumnsUpgrade_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		issuer := newTestIssuer("before-wag")
		require.NoError(t, db.Create(issuer).Error)
		binding := &models.AppTokenBinding{AppID: 1, IssuerID: issuer.ID, TenantID: "t", ClientID: "c", ApprovalStatus: models.TokenBindingApproved}
		require.NoError(t, db.Create(binding).Error)
		for _, stmt := range []string{
			"ALTER TABLE token_issuers DROP COLUMN accept_wag",
			"ALTER TABLE token_issuers DROP COLUMN wag_token_ttl_seconds",
			"ALTER TABLE app_token_bindings DROP COLUMN origin",
		} {
			require.NoError(t, db.Exec(stmt).Error)
		}

		require.NoError(t, db.AutoMigrate(&models.TokenIssuer{}, &models.AppTokenBinding{}))

		var i models.TokenIssuer
		require.NoError(t, db.First(&i, issuer.ID).Error)
		assert.False(t, i.AcceptWAG)
		assert.Equal(t, 600, i.WAGTokenTTLSeconds)
		i.AcceptWAG, i.WAGTokenTTLSeconds = true, 1800
		require.NoError(t, db.Save(&i).Error)
		i = models.TokenIssuer{}
		require.NoError(t, db.First(&i, issuer.ID).Error)
		assert.True(t, i.AcceptWAG)
		assert.Equal(t, 1800, i.WAGTokenTTLSeconds, "a set lifetime is kept")
		var b models.AppTokenBinding
		require.NoError(t, db.First(&b, binding.ID).Error)
		assert.Empty(t, b.Origin)
		assert.Equal(t, "c", b.ClientID)
	})
}

// The stored identity of a token carries a binding for a WAG only: an
// ID-JAG token's stays as it was.
func TestAccessTokenIdentityBindingJSON(t *testing.T) {
	idjag, err := json.Marshal(models.AccessTokenIdentity{})
	require.NoError(t, err)
	assert.JSONEq(t, `{}`, string(idjag))
	wag, err := json.Marshal(models.AccessTokenIdentity{Binding: &models.AccessTokenBinding{IssuerID: 3, ClientID: "agent"}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"binding":{"issuer_id":3,"tenant_id":"","client_id":"agent"}}`, string(wag))
}
