//go:build enterprise
// +build enterprise

package api

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// wagPlatform signs the grants of an agent platform, whose keys it serves
// over TLS.
type wagPlatform struct {
	*httptest.Server
	key    *ecdsa.PrivateKey
	grants int
}

func newWAGPlatform(t *testing.T) *wagPlatform {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	coordinate := func(n *big.Int) string {
		return base64.RawURLEncoding.EncodeToString(n.FillBytes(make([]byte, 32)))
	}
	p := &wagPlatform{key: key}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "EC", "use": "sig", "alg": "ES256", "kid": "k1",
			"crv": "P-256", "x": coordinate(key.X), "y": coordinate(key.Y)}}})
	}))
	t.Cleanup(p.Close)
	return p
}

// grant signs a new grant of agent from issuer, with changes to its claims.
func (p *wagPlatform) grant(t *testing.T, issuer, audience, agent string, changes map[string]any) string {
	t.Helper()
	p.grants++
	claims := map[string]any{"iss": issuer, "aud": audience, "sub": agent, "org": "acme", "permissions": []string{"llm.call"},
		"jti": fmt.Sprintf("grant-%d", p.grants), "iat": time.Now().Unix(), "exp": time.Now().Add(5 * time.Minute).Unix()}
	maps.Copy(claims, changes)
	c, err := json.Marshal(claims)
	require.NoError(t, err)
	b64 := base64.RawURLEncoding.EncodeToString
	input := b64([]byte(`{"alg":"ES256","kid":"k1","typ":"`+ta.WAGType+`"}`)) + "." + b64(c)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, p.key, digest[:])
	require.NoError(t, err)
	return input + "." + b64(append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...))
}

// Workload Authorization Grants (TAS-154) at the token endpoint with the
// Enterprise validator and provisioning, administered through the API, on
// SQLite and Postgres (CI: the ent-token-auth-api suite), with Studio at the
// root and under BASE_PATH. The audiences core gives the validator are the
// two URLs in Studio's metadata, and the Enterprise service refuses both as
// the audience of an issuer's access tokens. The Microgateway's side is in
// microgateway/tests/projectse2e.
func TestTokenAuthWAG_Endpoint_Postgres(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the platform is on 127.0.0.1
	platform := newWAGPlatform(t)
	ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: platform.Certificate().Raw}))
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		admin, system := models.NewUser(), models.NewUser()
		admin.Email, admin.Name, admin.Password, admin.IsAdmin, admin.EmailVerified = "admin-wag@tyk.io", "Admin", "hash", true, true
		require.NoError(t, admin.Create(db))
		system.Email, system.Name, system.Password, system.EmailVerified = "system-wag@tyk.io", "System", "hash", true
		require.NoError(t, system.Create(db))
		template := &models.App{Name: "Template", UserID: system.ID}
		require.NoError(t, template.Create(db))
		require.NoError(t, db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "llm.call", TemplateAppID: template.ID}).Error)
		settings := models.DefaultTokenAuthSettings()
		settings.AutoProvisionEnabled, settings.SystemUserID = true, &system.ID
		require.NoError(t, models.SaveTokenAuthSettings(db, &settings))

		for slug, basePath := range map[string]string{"root": "", "prefixed": "/ai-studio"} {
			t.Run("BASE_PATH "+slug, func(t *testing.T) {
				old := config.Get("")
				conf := *old
				conf.AuthServerURL, conf.BasePath = "https://studio.example.com"+basePath, basePath
				config.Set(&conf)
				t.Cleanup(func() { config.Set(old) })

				service := apitest.SetupTestService(db)
				authConfig := apitest.SetupTestAuthConfig(db, service)
				authConfig.TestMode = false // the administrator signs in
				authService := apitest.SetupTestAuthService(db, service)
				authService.Config.TestMode = false
				api := NewAPI(service, true, authService, authConfig, nil, emptyFile, nil)
				t.Cleanup(api.StopAuditTrail) // it runs because TestMode is off
				studio := api.Handler()

				do := func(method, path string, body any, want int) []byte {
					t.Helper()
					w := apitest.PerformAuthRequest(studio, method, basePath+"/api/v1"+path, body, admin.APIKey)
					require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
					return w.Body.Bytes()
				}
				var metadata OAuthServerMetadata
				w := performOAuthRequest(studio, http.MethodGet, basePath+oauthMetadataPath, nil, nil)
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &metadata), w.Body.String())
				require.Equal(t, "https://studio.example.com"+basePath+"/oauth/token", metadata.TokenEndpoint)
				endpoint, err := url.Parse(metadata.TokenEndpoint)
				require.NoError(t, err)

				issuerURL := "https://" + slug + ".example.com"
				issuer := wagIssuer(slug, map[string]any{"jwks_uri": platform.URL + "/keys", "ca_bundle": ca,
					"tenant_claim": "org", "additional_claims": map[string]string{"org": "acme"}, "permissions_claim": "permissions"})
				var created struct {
					Data struct {
						ID uint `json:"id"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal(do("POST", "/token-auth/issuers", issuer, http.StatusCreated), &created))
				issuerPath := fmt.Sprintf("/token-auth/issuers/%d", created.Data.ID)

				post := func(assertion string) (int, OAuthErrorResponse) {
					t.Helper()
					w := performOAuthRequest(studio, http.MethodPost, endpoint.Path,
						url.Values{"grant_type": {ta.JWTBearerGrantType}, "assertion": {assertion}}.Encode(),
						map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
					var out OAuthErrorResponse
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
					return w.Code, out
				}
				refused := func(assertion, code, description string) {
					t.Helper()
					status, got := post(assertion)
					assert.Equal(t, http.StatusBadRequest, status, got)
					assert.Equal(t, code, got.Error)
					if description != "" {
						assert.Equal(t, description, got.ErrorDescription)
					}
				}
				const (
					awaits        = "The agent awaits approval by an AI Studio administrator."
					notRegistered = "The agent is not registered. Ask an AI Studio administrator."
					notValid      = "The assertion is not valid for this server."
				)
				appOf := func(agent string) uint {
					t.Helper()
					b, err := models.FindAppBinding(db, models.AppBindingTokenClient, created.Data.ID, "acme", agent)
					require.NoError(t, err)
					return b.AppID
				}

				// Both URLs of the metadata are audiences of a grant, and
				// neither may be the audience of the issuer's access tokens.
				refused(platform.grant(t, issuerURL, metadata.Issuer, "agent-1", nil), "invalid_grant", awaits)
				do("POST", fmt.Sprintf("/apps/%d/token-binding/approve", appOf("agent-1")), nil, http.StatusOK)
				for _, audience := range []string{metadata.Issuer, metadata.TokenEndpoint} {
					status, got := post(platform.grant(t, issuerURL, audience, "agent-1", nil))
					assert.Equal(t, http.StatusOK, status, "%s: %v", audience, got)
					body := string(do("PUT", issuerPath, with(issuer, "audience", audience), http.StatusBadRequest))
					assert.Contains(t, body, "use another audience")
				}
				refused(platform.grant(t, issuerURL, "https://other.example.com", "agent-1", nil), "invalid_grant", notValid)

				// PostgreSQL stores no NUL: refused, and not a server error.
				refused(platform.grant(t, issuerURL, metadata.Issuer, "agent-1", map[string]any{"jti": "a\x00b"}), "invalid_grant", notValid)

				// A rejected agent stays rejected.
				refused(platform.grant(t, issuerURL, metadata.Issuer, "agent-2", nil), "invalid_grant", awaits)
				rejected := appOf("agent-2")
				do("POST", fmt.Sprintf("/apps/%d/token-binding/reject", rejected), nil, http.StatusNoContent)
				var before, after int64
				require.NoError(t, db.Unscoped().Model(&models.App{}).Count(&before).Error)
				refused(platform.grant(t, issuerURL, metadata.Issuer, "agent-2", nil), "invalid_grant", notRegistered)
				require.NoError(t, db.Unscoped().Model(&models.App{}).Count(&after).Error)
				assert.Equal(t, before, after, "no App is created")
				assert.Equal(t, rejected, appOf("agent-2"))

				// Switched off in the API: the tokens end, and the grant is
				// not offered.
				tokens := func() (n int64) {
					t.Helper()
					require.NoError(t, db.Model(&models.AccessToken{}).Where("client_id = ?", fmt.Sprintf("wag-issuer-%d", created.Data.ID)).Count(&n).Error)
					return n
				}
				assert.EqualValues(t, 2, tokens())
				do("PUT", issuerPath, with(issuer, "accept_wag", false), http.StatusOK)
				assert.Zero(t, tokens())
				refused(platform.grant(t, issuerURL, metadata.Issuer, "agent-1", nil), "unsupported_grant_type", "")
			})
		}
	})
}

// with is a copy of in with key set to value.
func with(in map[string]any, key string, value any) map[string]any {
	out := maps.Clone(in)
	out[key] = value
	return out
}
