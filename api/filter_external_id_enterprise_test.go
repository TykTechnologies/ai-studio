//go:build enterprise
// +build enterprise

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
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PUT, GET and DELETE /filters/by-external-id/..., and external_id on POST,
// PATCH and the list (filter_external_id_handlers.go). Filters are written
// in Enterprise only.

const filterByExt = "/api/v1/filters/by-external-id/"

func guardrailBody(name, action string, extra map[string]interface{}) map[string]interface{} {
	attrs := map[string]interface{}{
		"name": name, "description": "d", "kind": models.FilterKindGuardrail,
		"config": map[string]interface{}{"provider": "builtin", "detectors": []interface{}{map[string]interface{}{"name": "secrets"}}, "on_detect": action},
	}
	for k, v := range extra {
		if v == nil {
			delete(attrs, k)
			continue
		}
		attrs[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "filter", "attributes": attrs}}
}

func decodeFilter(t *testing.T, w *httptest.ResponseRecorder) FilterResponse {
	t.Helper()
	var doc struct{ Data FilterResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc), w.Body.String())
	if doc.Data.ID == "" { // POST and PATCH answer the object itself
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc.Data), w.Body.String())
	}
	return doc.Data
}

func TestFilterExternalID_ApplyGetDelete(t *testing.T) {
	api, db := setupTestAPI(t)
	events := recordTopics(t, api, services.TopicFilterCreated, services.TopicFilterUpdated, services.TopicFilterDeleted)
	const extID = "guardrails/secrets"
	body := guardrailBody("Ext Secrets Guard", "block", map[string]interface{}{"managed_by": "tyk-operator"})

	w := performRequest(api.router, http.MethodPut, filterByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodeFilter(t, w)
	assert.Equal(t, extID, created.Attributes.ExternalID)
	assert.Equal(t, "tyk-operator", created.Attributes.ManagedBy)
	for i := 0; i < 2; i++ {
		w = performRequest(api.router, http.MethodPut, filterByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeFilter(t, w).Attributes.ResourceVersion)
	}
	assert.Len(t, events(services.TopicFilterCreated), 1)
	assert.Empty(t, events(services.TopicFilterUpdated))

	// Full replace into a script filter; response_filter false.
	w = performRequest(api.router, http.MethodPut, filterByExt+extID, guardrailBody("Ext Secrets Guard", "", map[string]interface{}{
		"kind": nil, "config": nil, "script": []byte("x"),
	}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, models.FilterKindScript, decodeFilter(t, w).Attributes.Kind)
	assert.Len(t, events(services.TopicFilterUpdated), 1)

	w = performRequest(api.router, http.MethodGet, "/api/v1/filters?external_id=guardrails%2Fsecrets", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), extID)
	w = performRequest(api.router, http.MethodDelete, filterByExt+extID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	deleted := events(services.TopicFilterDeleted)
	require.Len(t, deleted, 1)
	assert.Equal(t, extID, deleted[0].ExternalID)
	assert.Equal(t, http.StatusNoContent, performRequest(api.router, http.MethodDelete, filterByExt+extID, nil).Code)
	assert.Equal(t, http.StatusNotFound, performRequest(api.router, http.MethodGet, filterByExt+extID, nil).Code)
	w = performRequest(api.router, http.MethodPut, filterByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.NotEqual(t, created.ID, decodeFilter(t, w).ID)
	var n int64
	require.NoError(t, db.Model(&models.Filter{}).Where("external_id = ?", extID).Count(&n).Error)
	assert.Equal(t, int64(1), n)
}

func TestFilterExternalID_RefusalsPostAndAdoption(t *testing.T) {
	api, _ := setupTestAPI(t)

	// The redaction placeholder of a connection secret, and an unknown
	// provider: 400, nothing created.
	redacted := guardrailBody("Redacted Guard", "block", map[string]interface{}{"config": map[string]interface{}{
		"provider": "openai_moderation", "on_detect": "block",
		"connection": map[string]interface{}{"api_key": services.REDACTED_VALUE},
	}})
	w := performRequest(api.router, http.MethodPut, filterByExt+"guardrails/redacted", redacted)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodPut, filterByExt+"guardrails/unknown", guardrailBody("Unknown Guard", "block",
		map[string]interface{}{"config": map[string]interface{}{"provider": "no-such-provider"}}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Equal(t, http.StatusNotFound, performRequest(api.router, http.MethodGet, filterByExt+"guardrails/unknown", nil).Code)

	// POST with an external_id, its duplicate; adoption by PATCH.
	w = performRequest(api.router, http.MethodPost, "/api/v1/filters", guardrailBody("Posted Guard", "block", map[string]interface{}{"external_id": "guardrails/posted"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	posted := decodeFilter(t, w)
	assert.Equal(t, "guardrails/posted", posted.Attributes.ExternalID)
	w = performRequest(api.router, http.MethodPost, "/api/v1/filters", guardrailBody("Posted Guard 2", "log", map[string]interface{}{"external_id": "guardrails/posted"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	w = performRequest(api.router, http.MethodPost, "/api/v1/filters", guardrailBody("Legacy Guard", "log", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	legacy := decodeFilter(t, w)
	patch := func(attrs map[string]interface{}) *httptest.ResponseRecorder {
		return performRequest(api.router, http.MethodPatch, "/api/v1/filters/"+legacy.ID,
			map[string]interface{}{"data": map[string]interface{}{"attributes": attrs}})
	}
	w = patch(map[string]interface{}{"external_id": "guardrails/legacy"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "guardrails/legacy", decodeFilter(t, w).Attributes.ExternalID)
	w = patch(map[string]interface{}{"description": "kept"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "guardrails/legacy", decodeFilter(t, w).Attributes.ExternalID)
	w = patch(map[string]interface{}{"external_id": "guardrails/other"})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodPut, filterByExt+"guardrails/legacy", guardrailBody("Legacy Guard", "log", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, legacy.ID, decodeFilter(t, w).ID)
}

func TestFilterExternalID_Permissions(t *testing.T) {
	api, _ := setupTestAPI(t)
	path := "/api/v1/filters/by-external-id/*external_id"
	for method, want := range map[string]authz.Permission{
		http.MethodPut:    api.routePerms[routeKey(http.MethodPatch, "/api/v1/filters/:id")].perm,
		http.MethodGet:    api.routePerms[routeKey(http.MethodGet, "/api/v1/filters/:id")].perm,
		http.MethodDelete: api.routePerms[routeKey(http.MethodDelete, "/api/v1/filters/:id")].perm,
	} {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, method)
		assert.NotEmpty(t, want, method)
		assert.Equal(t, want, e.perm, method)
	}
}

// An Editor with filters:write only in W1 is refused a no-op PUT, and a
// DELETE, of a filter in W2, which stays unchanged.
func TestFilterExternalID_NoOpPutChecksTheObjectsWorkspace(t *testing.T) {
	f := setupWSB4(t)
	const path = filterByExt + "guardrails/in-w2"
	owned := guardrailBody("Workspace Two Guard", "block", map[string]interface{}{"workspace_id": f.w2})
	w := f.do(http.MethodPut, path, owned, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := extTestID(t, decodeFilter(t, w).ID)
	_, before := f.stored(t, &models.Filter{}, id)
	// The same answers as the id routes give the same caller.
	idPath := "/api/v1/filters/" + decodeFilter(t, w).ID
	patchCode := f.do(http.MethodPatch, idPath, guardrailBody("Workspace Two Guard", "block", nil), f.inW1).Code
	deleteCode := f.do(http.MethodDelete, idPath, nil, f.inW1).Code
	require.Contains(t, []int{http.StatusForbidden, http.StatusNotFound}, patchCode)
	for _, b := range []map[string]interface{}{owned, guardrailBody("Workspace Two Guard", "block", nil)} {
		w := f.do(http.MethodPut, path, b, f.inW1)
		assert.Equal(t, patchCode, w.Code, w.Body.String())
	}
	w = f.do(http.MethodDelete, path, nil, f.inW1)
	assert.Equal(t, deleteCode, w.Code, w.Body.String())
	ws, after := f.stored(t, &models.Filter{}, id)
	assert.Equal(t, f.w2, ws)
	assert.Equal(t, before, after, "the filter is unchanged")
	assert.Equal(t, http.StatusOK, f.do(http.MethodPut, path, owned, f.owner).Code)
}

// The filter routes on SQLite and Postgres (CI: ent-external-ids-api).
func TestFilterByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		api := newExternalIDTestAPI(t, db)
		extID := "guardrails/pg-" + string(e)
		body := guardrailBody("PG Guard "+string(e), "block", nil)
		w := performRequest(api.router, http.MethodPut, filterByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeFilter(t, w)
		w = performRequest(api.router, http.MethodPut, filterByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeFilter(t, w).Attributes.ResourceVersion, "a no-op keeps the version")
		w = performRequest(api.router, http.MethodDelete, filterByExt+extID, nil)
		require.Equal(t, http.StatusNoContent, w.Code)
		w = performRequest(api.router, http.MethodPut, filterByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.NotEqual(t, created.ID, decodeFilter(t, w).ID)

		concurrent := "guardrails/pg-concurrent-" + string(e)
		codes := make([]int, concurrentPUTs)
		pgtest.Concurrently(concurrentPUTs, func(i int) error {
			codes[i] = performRequest(api.router, http.MethodPut, filterByExt+concurrent,
				guardrailBody("PG Concurrent Guard "+string(e), "log", nil)).Code
			return nil
		})
		for i, code := range codes {
			assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "PUT %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "filters", concurrent, true))
	})
}

// An HTTP-classifier guardrail with a connection key, given once as a value
// and once as a $SECRET/ reference, applied three times on SQLite and
// Postgres: one filter, one created event, no updated event (the config is
// compared as stored, the key included), and the key never in a response.
func TestFilterByExternalID_HTTPProvider_Postgres(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-key")
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		// A real admin request: a $SECRET/ reference needs secrets:read,
		// which only an authenticated caller holds.
		service := apitest.SetupTestService(db)
		cfg := apitest.SetupTestAuthConfig(db, service)
		cfg.TestMode = false
		authService := apitest.SetupTestAuthService(db, service)
		authService.Config.TestMode = false
		api := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)
		admin := models.NewUser()
		admin.Email, admin.Name, admin.Password, admin.IsAdmin, admin.EmailVerified = "http-guard-admin@tyk.io", "Admin", "hash", true, true
		require.NoError(t, admin.Create(db))
		events := recordTopics(t, api, services.TopicFilterCreated, services.TopicFilterUpdated)
		require.NoError(t, api.service.CreateSecret(&secrets.Secret{VarName: "CLASSIFIER_KEY_" + string(e), Value: "classifier-secret-value"}))
		const literal = "classifier-literal-key-value"

		for _, key := range []string{literal, "$SECRET/CLASSIFIER_KEY_" + string(e)} {
			extID := "guardrails/http-" + string(e) + "-" + map[bool]string{true: "literal", false: "ref"}[key == literal]
			body := map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{
				"name": "HTTP Guard " + extID, "description": "d", "kind": models.FilterKindGuardrail,
				"config": httpGuardrailConfig("https://classifier.example/v1", key),
			}}}
			created := len(events(services.TopicFilterCreated))
			var responses string
			for i := 0; i < 3; i++ {
				w := apitest.PerformAuthRequest(api.router, http.MethodPut, filterByExt+extID, body, admin.APIKey)
				want := http.StatusOK
				if i == 0 {
					want = http.StatusCreated
				}
				require.Equal(t, want, w.Code, "%s apply %d: %s", extID, i+1, w.Body.String())
				responses += w.Body.String()
			}
			assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "filters", extID, true), extID)
			assert.Len(t, events(services.TopicFilterCreated), created+1, extID)
			assert.Empty(t, events(services.TopicFilterUpdated), extID)
			assert.NotContains(t, responses, literal, "the key was echoed")
			assert.NotContains(t, responses, "classifier-secret-value")
		}
	})
}
