package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

func identityReqs(t *testing.T, body []byte) map[string]any {
	t.Helper()
	r, _ := tracingAttrs(t, body)["identity_requirements"].(map[string]any)
	return r
}

// TAS-123: an LLM's and a datasource's identity requirements round-trip,
// an absent key keeps them, bad values are 400, and without Enterprise
// token authentication setting them is 402 while clearing them is allowed.
func TestIdentityRequirementsAttribute(t *testing.T) {
	for _, kind := range []struct {
		path  string
		attrs map[string]any
	}{
		{"/api/v1/llms", map[string]any{"name": "Req LLM", "vendor": "openai", "api_endpoint": "https://api.openai.com", "privacy_score": 5}},
		{"/api/v1/datasources", map[string]any{"name": "Req DS", "privacy_score": 5, "db_source_type": "pgvector"}},
	} {
		t.Run(kind.path, func(t *testing.T) {
			api, db := setupTestAPI(t)
			api.tokenAuth = statusesService{} // Enterprise token authentication
			reqs := map[string]any{"min_assurance": "delegated", "require_subject": "verified", "max_delegation_depth": 2, "required_acr": " mfa  phr "}
			attrs := map[string]any{"identity_requirements": reqs}
			for k, v := range kind.attrs {
				attrs[k] = v
			}
			w := performRequest(api.router, http.MethodPost, kind.path, map[string]any{"data": map[string]any{"attributes": attrs}})
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			got := identityReqs(t, w.Body.Bytes())
			assert.Equal(t, "delegated", got["min_assurance"])
			assert.Equal(t, "mfa phr", got["required_acr"], "stored with single spaces")
			var id struct {
				Data struct{ ID string } `json:"data"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &id))
			path := kind.path + "/" + id.Data.ID
			patch := func(a map[string]any) *httptest.ResponseRecorder {
				return performRequest(api.router, http.MethodPatch, path, map[string]any{"data": map[string]any{"attributes": a}})
			}
			stored := func() models.IdentityRequirements {
				if kind.path == "/api/v1/llms" {
					var l models.LLM
					require.NoError(t, db.First(&l, id.Data.ID).Error)
					return l.IdentityRequirements
				}
				var d models.Datasource
				require.NoError(t, db.First(&d, id.Data.ID).Error)
				return d.IdentityRequirements
			}
			want := models.IdentityRequirements{MinAssurance: "delegated", RequireSubject: "verified", MaxDelegationDepth: 2, RequiredACR: "mfa phr"}
			assert.Equal(t, want, stored())

			base := map[string]any{}
			for k, v := range kind.attrs {
				base[k] = v
			}
			w = patch(base)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, want, stored(), "a PATCH that omits them keeps them")

			for name, bad := range map[string]map[string]any{
				"assurance": {"min_assurance": "high"},
				"subject":   {"require_subject": "sometimes"},
				"depth":     {"max_delegation_depth": -1},
			} {
				a := map[string]any{"identity_requirements": bad}
				for k, v := range kind.attrs {
					a[k] = v
				}
				w = patch(a)
				assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
			}
			assert.Equal(t, want, stored())

			// Community Edition: changing them is 402; writing back the
			// stored ones, or clearing them, is allowed.
			api.tokenAuth = nil
			change := func(r map[string]any) *httptest.ResponseRecorder {
				a := map[string]any{"identity_requirements": r}
				for k, v := range kind.attrs {
					a[k] = v
				}
				return patch(a)
			}
			w = change(map[string]any{"min_assurance": "jwt"})
			require.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())
			assert.Equal(t, authz.CodeEnterpriseRequired, decodeErrorCode(t, w.Body.Bytes()))
			w = change(reqs)
			assert.Equal(t, http.StatusOK, w.Code, "the stored ones written back: %s", w.Body.String())
			w = change(map[string]any{})
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, models.IdentityRequirements{}, stored(), "cleared")

			// And creating with them is 402.
			a := map[string]any{"identity_requirements": map[string]any{"min_assurance": "jwt"}}
			for k, v := range kind.attrs {
				a[k] = v
			}
			a["name"] = "Another"
			w = performRequest(api.router, http.MethodPost, kind.path, map[string]any{"data": map[string]any{"attributes": a}})
			assert.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())
		})
	}
}
