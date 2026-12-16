package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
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

// registerEdge stores a registered Microgateway in namespace, reporting
// identity_requirements_enforced when capable.
func registerEdge(t *testing.T, api *API, id, namespace, status string, capable bool) *models.EdgeInstance {
	t.Helper()
	caps := models.EdgeCapabilityProjects
	if capable {
		caps += "," + models.EdgeCapabilityIdentityRequirements
	}
	e := &models.EdgeInstance{EdgeID: id, Namespace: namespace, Version: "v2.3.1", Status: status,
		Metadata: map[string]interface{}{models.EdgeMetadataCapabilities: caps}}
	require.NoError(t, api.service.DB.Create(e).Error)
	return e
}

// edgeGuardAPI is an API with Enterprise token authentication, and a
// request helper acting as a full administrator (assigning a namespace
// needs one).
func edgeGuardAPI(t *testing.T) (*API, func(method, path string, body any) *httptest.ResponseRecorder) {
	t.Helper()
	api, admin, _ := setupAuthzAPI(t)
	api.tokenAuth = statusesService{}
	return api, func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.PerformAuthRequest(api.router, method, path, body, admin.APIKey)
	}
}

func edgeIDsOf(t *testing.T, w *httptest.ResponseRecorder) []string {
	t.Helper()
	var body IdentityRequirementsEdgesError
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	ids := []string{}
	for _, e := range body.Edges {
		ids = append(ids, e.EdgeID)
	}
	return ids
}

// TAS-123: identity requirements are refused (409, naming them) while a
// Microgateway that would receive the resource has not reported that it
// enforces them; older ones ignore them. Every write path checks it.
func TestIdentityRequirementsRefusedForOlderEdges(t *testing.T) {
	reqs := map[string]any{"min_assurance": "jwt", "require_subject": "", "max_delegation_depth": 0, "required_acr": ""}
	llm := func(ns string, extra map[string]any) map[string]any {
		a := map[string]any{"name": "Req LLM " + ns, "vendor": "openai", "api_endpoint": "https://api.openai.com", "privacy_score": 5, "namespace": ns}
		for k, v := range extra {
			a[k] = v
		}
		return map[string]any{"data": map[string]any{"attributes": a}}
	}
	ds := func(ns string, extra map[string]any) map[string]any {
		a := map[string]any{"name": "Req DS " + ns, "privacy_score": 5, "db_source_type": "pgvector", "namespace": ns}
		for k, v := range extra {
			a[k] = v
		}
		return map[string]any{"data": map[string]any{"attributes": a}}
	}
	withReqs := map[string]any{"identity_requirements": reqs}

	t.Run("global resource: every edge counts, until it reports the capability", func(t *testing.T) {
		api, do := edgeGuardAPI(t)
		old := registerEdge(t, api, "edge-eu-old", "eu", models.EdgeStatusConnected, false)
		registerEdge(t, api, "edge-default-new", "default", models.EdgeStatusConnected, true)

		for path, body := range map[string]map[string]any{"/api/v1/llms": llm("", withReqs), "/api/v1/datasources": ds("", withReqs)} {
			w := do(http.MethodPost, path, body)
			require.Equal(t, http.StatusConflict, w.Code, path+": "+w.Body.String())
			assert.Equal(t, []string{"edge-eu-old"}, edgeIDsOf(t, w), path)
			assert.Contains(t, w.Body.String(), "Upgrade them")
		}
		var n int64
		api.service.DB.Model(&models.LLM{}).Count(&n)
		assert.Zero(t, n, "nothing was created")

		// The edge upgrades: it registers with the capability.
		old.Metadata = map[string]interface{}{models.EdgeMetadataCapabilities: models.EdgeCapabilityProjects + "," + models.EdgeCapabilityIdentityRequirements}
		require.NoError(t, api.service.DB.Save(old).Error)
		for path, body := range map[string]map[string]any{"/api/v1/llms": llm("", withReqs), "/api/v1/datasources": ds("", withReqs)} {
			w := do(http.MethodPost, path, body)
			require.Equal(t, http.StatusCreated, w.Code, path+": "+w.Body.String())
		}
	})

	t.Run("namespaced resource: an edge of another namespace does not block", func(t *testing.T) {
		api, do := edgeGuardAPI(t)
		registerEdge(t, api, "edge-eu-old", "eu", models.EdgeStatusConnected, false)
		registerEdge(t, api, "edge-us-new", "us", models.EdgeStatusConnected, true)
		registerEdge(t, api, "edge-us-gone", "us", models.EdgeStatusDisconnected, false)

		w := do(http.MethodPost, "/api/v1/llms", llm("us", withReqs))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		w = do(http.MethodPost, "/api/v1/datasources", ds("us", withReqs))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		w = do(http.MethodPost, "/api/v1/llms", llm("eu", withReqs))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Equal(t, []string{"edge-eu-old"}, edgeIDsOf(t, w))
	})

	t.Run("PATCH: setting, changing or moving is checked; other edits are not", func(t *testing.T) {
		api, do := edgeGuardAPI(t)
		w := do(http.MethodPost, "/api/v1/llms", llm("us", withReqs))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var id struct {
			Data struct{ ID string } `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &id))
		w = do(http.MethodPost, "/api/v1/llms", llm("eu", nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var plain struct {
			Data struct{ ID string } `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &plain))
		// An older edge joins both namespaces after the requirements were set.
		registerEdge(t, api, "edge-us-old", "us", models.EdgeStatusRegistered, false)
		registerEdge(t, api, "edge-eu-old", "eu", models.EdgeStatusRegistered, false)
		patch := func(id string, a map[string]any) *httptest.ResponseRecorder {
			return do(http.MethodPatch, "/api/v1/llms/"+id, map[string]any{"data": map[string]any{"attributes": a}})
		}

		w = patch(id.Data.ID, map[string]any{"short_description": "edited", "identity_requirements": reqs})
		assert.Equal(t, http.StatusOK, w.Code, "unchanged requirements are not checked: "+w.Body.String())
		w = patch(id.Data.ID, map[string]any{"identity_requirements": map[string]any{"min_assurance": "delegated"}})
		assert.Equal(t, http.StatusConflict, w.Code, "changed requirements: "+w.Body.String())
		w = patch(id.Data.ID, map[string]any{"namespace": "eu"})
		assert.Equal(t, http.StatusConflict, w.Code, "a move takes them to other edges: "+w.Body.String())
		assert.Equal(t, []string{"edge-eu-old"}, edgeIDsOf(t, w))
		w = patch(id.Data.ID, map[string]any{"identity_requirements": map[string]any{}})
		assert.Equal(t, http.StatusOK, w.Code, "clearing them is allowed: "+w.Body.String())
		w = patch(plain.Data.ID, map[string]any{"identity_requirements": reqs})
		assert.Equal(t, http.StatusConflict, w.Code, "setting them: "+w.Body.String())
	})

	t.Run("datasource PATCH: a move takes them to other edges", func(t *testing.T) {
		api, do := edgeGuardAPI(t)
		w := do(http.MethodPost, "/api/v1/datasources", ds("us", withReqs))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var id struct {
			Data struct{ ID string } `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &id))
		registerEdge(t, api, "edge-eu-old", "eu", models.EdgeStatusConnected, false)
		patch := func(ns string) *httptest.ResponseRecorder {
			return do(http.MethodPatch, "/api/v1/datasources/"+id.Data.ID, ds(ns, map[string]any{"name": "Req DS us"}))
		}
		w = patch("us")
		assert.Equal(t, http.StatusOK, w.Code, "staying in us: "+w.Body.String())
		w = patch("eu")
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Equal(t, []string{"edge-eu-old"}, edgeIDsOf(t, w))
	})

	t.Run("PUT by external_id", func(t *testing.T) {
		api, do := edgeGuardAPI(t)
		registerEdge(t, api, "edge-old", "", models.EdgeStatusConnected, false)
		w := do(http.MethodPut, llmByExt+"req-llm", llmApplyBody("Req LLM", withReqs))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Equal(t, []string{"edge-old"}, edgeIDsOf(t, w))
		w = do(http.MethodPut, dsByExt+"req-ds", dsApplyBody("Req DS", withReqs))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Equal(t, []string{"edge-old"}, edgeIDsOf(t, w))

		w = do(http.MethodPut, llmByExt+"req-llm", llmApplyBody("Req LLM", nil))
		require.True(t, w.Code < 300, w.Body.String())
		w = do(http.MethodPut, llmByExt+"req-llm", llmApplyBody("Req LLM", withReqs))
		assert.Equal(t, http.StatusConflict, w.Code, "update by external_id: "+w.Body.String())
	})
}

// TAS-123: PUT by external_id without identity_requirements keeps the
// stored ones, so a client that predates them never drops a security
// requirement; an explicit {} clears them.
func TestIdentityRequirementsPUTByExternalIDKeepsAbsent(t *testing.T) {
	reqs := map[string]any{"min_assurance": "jwt", "require_subject": "verified", "max_delegation_depth": 1, "required_acr": "mfa"}
	want := models.IdentityRequirements{MinAssurance: "jwt", RequireSubject: "verified", MaxDelegationDepth: 1, RequiredACR: "mfa"}
	for _, kind := range []struct {
		path   string
		body   func(extra map[string]interface{}) map[string]interface{}
		stored func(api *API) models.IdentityRequirements
	}{
		{llmByExt + "keep-llm", func(e map[string]interface{}) map[string]interface{} { return llmApplyBody("Keep LLM", e) },
			func(api *API) models.IdentityRequirements {
				var l models.LLM
				require.NoError(t, api.service.DB.Where("name = ?", "Keep LLM").First(&l).Error)
				return l.IdentityRequirements
			}},
		{dsByExt + "keep-ds", func(e map[string]interface{}) map[string]interface{} { return dsApplyBody("Keep DS", e) },
			func(api *API) models.IdentityRequirements {
				var d models.Datasource
				require.NoError(t, api.service.DB.Where("name = ?", "Keep DS").First(&d).Error)
				return d.IdentityRequirements
			}},
	} {
		t.Run(kind.path, func(t *testing.T) {
			api, do := edgeGuardAPI(t)
			w := do(http.MethodPut, kind.path, kind.body(map[string]interface{}{"identity_requirements": reqs}))
			require.True(t, w.Code < 300, w.Body.String())
			require.Equal(t, want, kind.stored(api))

			w = do(http.MethodPut, kind.path, kind.body(map[string]interface{}{"short_description": "again"}))
			require.True(t, w.Code < 300, w.Body.String())
			assert.Equal(t, want, kind.stored(api), "absent keeps them")

			w = do(http.MethodPut, kind.path, kind.body(map[string]interface{}{"identity_requirements": map[string]any{}}))
			require.True(t, w.Code < 300, w.Body.String())
			assert.Equal(t, models.IdentityRequirements{}, kind.stored(api), "{} clears them")
		})
	}
}
