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
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PUT, GET and DELETE /datasources/by-external-id/..., and external_id on
// POST, PATCH and the list (datasource_external_id_handlers.go).

const dsByExt = "/api/v1/datasources/by-external-id/"

func dsApplyBody(name string, extra map[string]interface{}) map[string]interface{} {
	attrs := map[string]interface{}{
		"name": name, "short_description": "s", "privacy_score": 10,
		"db_source_type": "pinecone", "db_conn_string": "https://vec.example", "db_conn_api_key": "vec-key", "db_name": "idx",
		"embed_vendor": "openai", "embed_url": "https://api.openai.com/v1", "embed_api_key": "embed-key", "embed_model": "text-embedding-3-small",
		"tags": []string{"b", "a"}, "active": true,
	}
	for k, v := range extra {
		if v == nil {
			delete(attrs, k)
			continue
		}
		attrs[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "datasources", "attributes": attrs}}
}

func decodeDS(t *testing.T, w *httptest.ResponseRecorder) DatasourceResponse {
	t.Helper()
	var doc struct{ Data DatasourceResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc), w.Body.String())
	return doc.Data
}

func countEmbedders(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.Embedder{}).Count(&n).Error)
	return n
}

func TestDatasourceExternalID_ApplyGetDelete(t *testing.T) {
	api, db := setupTestAPI(t)
	events := recordTopics(t, api, services.TopicDatasourceCreated, services.TopicDatasourceUpdated, services.TopicDatasourceDeleted)
	const extID = "datasources/docs"
	body := dsApplyBody("Ext Docs", map[string]interface{}{"managed_by": "tyk-operator", "user_id": 1})

	w := performRequest(api.router, http.MethodPut, dsByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodeDS(t, w)
	assert.Equal(t, extID, created.Attributes.ExternalID)
	assert.NotContains(t, w.Body.String(), "vec-key")
	assert.NotContains(t, w.Body.String(), "embed-key")
	embedders := countEmbedders(t, db)

	// Twice more: a no-op, no embedder resolved or created, no event.
	for i := 0; i < 2; i++ {
		w = performRequest(api.router, http.MethodPut, dsByExt+extID, dsApplyBody("Ext Docs", map[string]interface{}{"tags": []string{"a", "b"}}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeDS(t, w).Attributes.ResourceVersion)
	}
	// A repeated tag is stored once, so it is a no-op too (p8a.86).
	for i := 0; i < 2; i++ {
		w = performRequest(api.router, http.MethodPut, dsByExt+extID, dsApplyBody("Ext Docs", map[string]interface{}{"tags": []string{"a", "b", "a"}}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeDS(t, w).Attributes.ResourceVersion, "repeated tag, apply %d", i+1)
	}
	assert.Equal(t, embedders, countEmbedders(t, db), "a no-op creates no embedder")
	assert.Len(t, events(services.TopicDatasourceCreated), 1)
	assert.Empty(t, events(services.TopicDatasourceUpdated))

	// Full replace: omitted tags, active false, no embedder; the owner kept.
	w = performRequest(api.router, http.MethodPut, dsByExt+extID, dsApplyBody("Ext Docs", map[string]interface{}{
		"tags": nil, "active": false, "embed_vendor": nil, "embed_url": nil, "embed_api_key": nil, "embed_model": nil, "user_id": 2,
	}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	replaced := decodeDS(t, w)
	assert.Empty(t, replaced.Attributes.Tags)
	assert.False(t, replaced.Attributes.Active)
	assert.Nil(t, replaced.Attributes.EmbedderID)
	assert.Equal(t, created.Attributes.UserID, replaced.Attributes.UserID, "an update keeps the owner")
	assert.Len(t, events(services.TopicDatasourceUpdated), 1)

	w = performRequest(api.router, http.MethodGet, "/api/v1/datasources?external_id=datasources%2Fdocs", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), extID)
	require.Equal(t, http.StatusNoContent, performRequest(api.router, http.MethodDelete, dsByExt+extID, nil).Code)
	deleted := events(services.TopicDatasourceDeleted)
	require.Len(t, deleted, 1)
	assert.Equal(t, extID, deleted[0].ExternalID)
	assert.Equal(t, http.StatusNoContent, performRequest(api.router, http.MethodDelete, dsByExt+extID, nil).Code)
	w = performRequest(api.router, http.MethodPut, dsByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.NotEqual(t, created.ID, decodeDS(t, w).ID)
}

func TestDatasourceExternalID_RefusalsPostAndAdoption(t *testing.T) {
	api, _ := setupTestAPI(t)
	for name, extra := range map[string]map[string]interface{}{
		"conn key":  {"db_conn_api_key": services.REDACTED_VALUE},
		"embed key": {"embed_api_key": services.REDACTED_VALUE},
		"conn pass": {"db_conn_string": "postgres://u:" + models.CredentialRedacted + "@h/db"},
		"embedder":  {"embedder_id": 99999},
		"bad score": {"privacy_score": 1000},
	} {
		w := performRequest(api.router, http.MethodPut, dsByExt+"datasources/bad", dsApplyBody("Bad DS", extra))
		assert.Contains(t, []int{http.StatusBadRequest, http.StatusUnprocessableEntity}, w.Code, "%s: %s", name, w.Body.String())
	}
	assert.Equal(t, http.StatusNotFound, performRequest(api.router, http.MethodGet, dsByExt+"datasources/bad", nil).Code)

	w := performRequest(api.router, http.MethodPost, "/api/v1/datasources", dsApplyBody("Posted DS", map[string]interface{}{"external_id": "datasources/posted"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "datasources/posted", decodeDS(t, w).Attributes.ExternalID)
	w = performRequest(api.router, http.MethodPost, "/api/v1/datasources", dsApplyBody("Posted DS 2", map[string]interface{}{"external_id": "datasources/posted"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	w = performRequest(api.router, http.MethodPost, "/api/v1/datasources", dsApplyBody("Legacy DS", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	legacy := decodeDS(t, w)
	patch := func(attrs map[string]interface{}) *httptest.ResponseRecorder {
		return performRequest(api.router, http.MethodPatch, "/api/v1/datasources/"+legacy.ID,
			map[string]interface{}{"data": map[string]interface{}{"attributes": attrs}})
	}
	w = patch(map[string]interface{}{"external_id": "datasources/legacy"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "datasources/legacy", decodeDS(t, w).Attributes.ExternalID)
	w = patch(map[string]interface{}{"short_description": "kept"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "datasources/legacy", decodeDS(t, w).Attributes.ExternalID)
	w = patch(map[string]interface{}{"external_id": "datasources/other", "short_description": "not written"})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodGet, "/api/v1/datasources/"+legacy.ID, nil)
	assert.Equal(t, "kept", decodeDS(t, w).Attributes.ShortDescription, "a refused PATCH writes nothing")
}

func TestDatasourceExternalID_PermissionsAndNonAdmin(t *testing.T) {
	api, _ := setupTestAPI(t)
	path := "/api/v1/datasources/by-external-id/*external_id"
	for method, want := range map[string]authz.Permission{
		http.MethodPut:    api.routePerms[routeKey(http.MethodPatch, "/api/v1/datasources/:id")].perm,
		http.MethodGet:    api.routePerms[routeKey(http.MethodGet, "/api/v1/datasources/:id")].perm,
		http.MethodDelete: api.routePerms[routeKey(http.MethodDelete, "/api/v1/datasources/:id")].perm,
	} {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, method)
		assert.NotEmpty(t, want, method)
		assert.Equal(t, want, e.perm, method)
	}
	aapi, admin, member := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(aapi.router, http.MethodPut, dsByExt+"datasources/rbac", dsApplyBody("RBAC DS", nil), admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		w := apitest.PerformAuthRequest(aapi.router, method, dsByExt+"datasources/rbac", dsApplyBody("RBAC DS", nil), member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", method, w.Body.String())
	}
}

// The datasource routes on SQLite and Postgres (CI: external-ids-api).
func TestDatasourceByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		api := newExternalIDTestAPI(t, db)
		extID := "datasources/pg-" + string(e)
		body := dsApplyBody("PG DS "+string(e), nil)
		w := performRequest(api.router, http.MethodPut, dsByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeDS(t, w)
		embedders := countEmbedders(t, db)
		w = performRequest(api.router, http.MethodPut, dsByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeDS(t, w).Attributes.ResourceVersion)
		assert.Equal(t, embedders, countEmbedders(t, db))
		require.Equal(t, http.StatusNoContent, performRequest(api.router, http.MethodDelete, dsByExt+extID, nil).Code)
		w = performRequest(api.router, http.MethodPut, dsByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.Equal(t, embedders, countEmbedders(t, db), "D2 re-apply reuses the embedder")

		concurrent := "datasources/pg-concurrent-" + string(e)
		codes := make([]int, concurrentPUTs)
		pgtest.Concurrently(concurrentPUTs, func(i int) error {
			codes[i] = performRequest(api.router, http.MethodPut, dsByExt+concurrent, dsApplyBody("PG Concurrent DS "+string(e), nil)).Code
			return nil
		})
		for i, code := range codes {
			assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "PUT %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "datasources", concurrent, true))
	})
}

// A PATCH adopting an external_id another datasource holds is refused
// before anything is written (p8a.82).
func TestDatasourceExternalID_AdoptingATakenIDWritesNothing(t *testing.T) {
	api, _ := setupTestAPI(t)
	w := performRequest(api.router, http.MethodPut, dsByExt+"datasources/taken", dsApplyBody("Holder DS", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	holder := decodeDS(t, w)
	w = performRequest(api.router, http.MethodPost, "/api/v1/datasources", dsApplyBody("Other DS", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	other := decodeDS(t, w)

	w = performRequest(api.router, http.MethodPatch, "/api/v1/datasources/"+other.ID, map[string]interface{}{
		"data": map[string]interface{}{"attributes": map[string]interface{}{"external_id": "datasources/taken", "name": "Renamed DS"}}})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, float64(extTestID(t, holder.ID)), decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])
	w = performRequest(api.router, http.MethodGet, "/api/v1/datasources/"+other.ID, nil)
	got := decodeDS(t, w)
	assert.Equal(t, "Other DS", got.Attributes.Name, "nothing written")
	assert.Empty(t, got.Attributes.ExternalID)
	assert.Equal(t, other.Attributes.ResourceVersion, got.Attributes.ResourceVersion)
}
