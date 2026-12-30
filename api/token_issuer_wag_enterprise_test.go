//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const tokenIssuersPath = "/api/v1/token-auth/issuers"

// wagIssuer is an issuer write that accepts Workload Authorization Grants,
// with changes; a nil value leaves the field out.
func wagIssuer(slug string, changes map[string]any) map[string]any {
	in := map[string]any{"name": "IdP " + slug, "slug": slug, "issuer_url": "https://" + slug + ".example.com",
		"audience": "api://ai-gateway", "tenant_claim": "iss", "client_id_claim": "sub", "enabled": true,
		"accept_wag": true, "wag_token_ttl_seconds": 900}
	maps.Copy(in, changes)
	maps.DeleteFunc(in, func(_ string, v any) bool { return v == nil })
	return in
}

// writeTokenIssuer sends an issuer write and returns the issuer answered.
func writeTokenIssuer(t *testing.T, api *API, method, path string, in map[string]any, want int) models.TokenIssuer {
	t.Helper()
	w := performRequest(api.router, method, path, in)
	require.Equal(t, want, w.Code, w.Body.String())
	return decodeTokenIssuer(t, w.Body.Bytes())
}

func decodeTokenIssuer(t *testing.T, body []byte) models.TokenIssuer {
	t.Helper()
	// Pointers: both fields must be in the answer, also when off.
	var out struct {
		Data struct {
			ID        uint  `json:"id"`
			AcceptWAG *bool `json:"accept_wag"`
			TTL       *int  `json:"wag_token_ttl_seconds"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(body, &out), string(body))
	require.NotNil(t, out.Data.AcceptWAG, string(body))
	require.NotNil(t, out.Data.TTL, string(body))
	return models.TokenIssuer{ID: out.Data.ID, AcceptWAG: *out.Data.AcceptWAG, WAGTokenTTLSeconds: *out.Data.TTL}
}

// The WAG settings of the token issuer API (TAS-154), with the Enterprise
// service, on SQLite and Postgres (CI: the ent-token-auth-api suite).
func TestTokenAuthAPI_IssuerWAG_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		api := newExternalIDTestAPI(t, db)
		require.NotNil(t, api.tokenAuth)
		path := func(id uint) string { return fmt.Sprintf("%s/%d", tokenIssuersPath, id) }
		// check compares the answer to a write with what is read and stored.
		check := func(t *testing.T, got models.TokenIssuer, accept bool, ttl int) {
			t.Helper()
			w := performRequest(api.router, "GET", path(got.ID), nil)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var stored models.TokenIssuer
			require.NoError(t, db.First(&stored, got.ID).Error)
			for from, i := range map[string]models.TokenIssuer{"write": got, "read": decodeTokenIssuer(t, w.Body.Bytes()), "stored": stored} {
				assert.Equal(t, accept, i.AcceptWAG, from)
				assert.Equal(t, ttl, i.WAGTokenTTLSeconds, from)
			}
		}

		t.Run("round trip", func(t *testing.T) {
			got := writeTokenIssuer(t, api, "POST", tokenIssuersPath, wagIssuer("round", nil), http.StatusCreated)
			check(t, got, true, 900)
			got = writeTokenIssuer(t, api, "PUT", path(got.ID), wagIssuer("round", map[string]any{"wag_token_ttl_seconds": 3600}), http.StatusOK)
			check(t, got, true, 3600)
		})

		t.Run("left out", func(t *testing.T) {
			got := writeTokenIssuer(t, api, "POST", tokenIssuersPath, wagIssuer("left", map[string]any{"wag_token_ttl_seconds": nil}), http.StatusCreated)
			check(t, got, true, 600)
			got = writeTokenIssuer(t, api, "PUT", path(got.ID), wagIssuer("left", nil), http.StatusOK)
			check(t, got, true, 900)
			got = writeTokenIssuer(t, api, "PUT", path(got.ID), wagIssuer("left", map[string]any{"accept_wag": nil, "wag_token_ttl_seconds": nil}), http.StatusOK)
			check(t, got, false, 600)
			got = writeTokenIssuer(t, api, "POST", tokenIssuersPath, wagIssuer("never", map[string]any{"accept_wag": nil, "wag_token_ttl_seconds": nil}), http.StatusCreated)
			check(t, got, false, 600)
		})

		row := func(t *testing.T, id uint) models.TokenIssuer {
			t.Helper()
			var i models.TokenIssuer
			require.NoError(t, db.First(&i, id).Error)
			return i
		}

		// Each is refused on create and on update; says is what the message
		// tells the administrator to change.
		stored := writeTokenIssuer(t, api, "POST", tokenIssuersPath, wagIssuer("refused", nil), http.StatusCreated)
		studio := config.Get("").AuthServerURL
		for name, tc := range map[string]struct {
			changes map[string]any
			says    []string
		}{
			"B1 client id claim":       {map[string]any{"client_id_claim": "azp"}, []string{"client id claim", `"sub"`}},
			"B1 default claim":         {map[string]any{"client_id_claim": nil}, []string{"client id claim", `"sub"`}},
			"B2 tenant not pinned":     {map[string]any{"tenant_claim": "tid"}, []string{`tenant claim "tid"`, "additional claims"}},
			"B3 any audience":          {map[string]any{"audience": nil, "allow_any_audience": true}, []string{"set an audience", "allow_any_audience off"}},
			"B3 Studio's URL":          {map[string]any{"audience": studio}, []string{studio, "use another audience"}},
			"B3 Studio's token URL":    {map[string]any{"audience": studio + "/oauth/token"}, []string{studio, "use another audience"}},
			"B5 lifetime too short":    {map[string]any{"wag_token_ttl_seconds": 59}, []string{"wag_token_ttl_seconds", "60 and 3600"}},
			"B5 lifetime too long":     {map[string]any{"wag_token_ttl_seconds": 3601}, []string{"wag_token_ttl_seconds", "60 and 3600"}},
			"B5 lifetime not positive": {map[string]any{"wag_token_ttl_seconds": -1}, []string{"wag_token_ttl_seconds", "60 and 3600"}},
		} {
			t.Run(name, func(t *testing.T) {
				before := row(t, stored.ID)
				for _, write := range []struct{ method, path, slug string }{{"POST", tokenIssuersPath, "new"}, {"PUT", path(stored.ID), "refused"}} {
					w := performRequest(api.router, write.method, write.path, wagIssuer(write.slug, tc.changes))
					require.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", write.method, w.Body.String())
					var out ErrorResponse
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
					require.Len(t, out.Errors, 1)
					for _, s := range tc.says {
						assert.Contains(t, out.Errors[0].Detail, s, write.method)
					}
				}
				assert.Equal(t, before, row(t, stored.ID), "nothing is changed")
				var n int64
				require.NoError(t, db.Model(&models.TokenIssuer{}).Where("slug = ?", "new").Count(&n).Error)
				assert.Zero(t, n, "nothing is created")
			})
		}

		t.Run("S1 claim change with bound clients", func(t *testing.T) {
			got := writeTokenIssuer(t, api, "POST", tokenIssuersPath, wagIssuer("bound", nil), http.StatusCreated)
			user := &models.User{Email: "probe-wag-issuer@tyk.io", Name: "Probe"}
			require.NoError(t, db.Create(user).Error)
			app := &models.App{Name: "Bound", UserID: user.ID}
			require.NoError(t, app.Create(db))
			require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingTokenClient, IssuerID: got.ID,
				TenantID: "https://bound.example.com", ClientID: "agent-1", ApprovalStatus: models.TokenBindingApproved}).Error)
			before := row(t, got.ID)
			w := performRequest(api.router, "PUT", path(got.ID), wagIssuer("bound", map[string]any{"issuer_url": "https://other.example.com"}))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "remove their App bindings first")
			assert.Equal(t, before, row(t, got.ID), "nothing is changed")
		})
	})
}
