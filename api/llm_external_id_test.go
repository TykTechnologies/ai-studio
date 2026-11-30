package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PUT, GET and DELETE /llms/by-external-id/..., and external_id on POST,
// PATCH and the list (llm_external_id_handlers.go).

const llmByExt = "/api/v1/llms/by-external-id/"

// otherWorkspaceID is a workspace_id no test creates: a PUT naming it asks
// to move the LLM elsewhere.
const otherWorkspaceID = 987654

// concurrentPUTs is how many PUTs of one new external_id race in the
// Postgres tests: more than one, so the lock is contended, and within the
// test database's connection pool.
const concurrentPUTs = 8

func llmApplyBody(name string, extra map[string]interface{}) map[string]interface{} {
	attrs := map[string]interface{}{
		"name": name, "vendor": "openai", "api_key": "sk-apply", "api_endpoint": "https://api.openai.com/v1",
		"privacy_score": 50, "active": true, "default_model": "gpt-4o",
		"allowed_models": []string{"gpt-4o"}, "dont_log_bodies": true,
		"metadata": map[string]interface{}{"region": "eu"},
	}
	for k, v := range extra {
		if v == nil {
			delete(attrs, k)
			continue
		}
		attrs[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "llms", "attributes": attrs}}
}

type llmDoc struct {
	Data LLMResponse `json:"data"`
}

func decodeLLM(t *testing.T, w *httptest.ResponseRecorder) LLMResponse {
	t.Helper()
	var doc llmDoc
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc), w.Body.String())
	return doc.Data
}

// recordLLMEvents subscribes to the LLM events of the API's service.
func recordLLMEvents(t *testing.T, api *API) func(topic string) []services.ObjectEventPayload {
	bus := eventbridge.NewBus()
	api.service.SystemEvents = services.NewSystemEventEmitter(bus, "control")
	var mu sync.Mutex
	got := map[string][]services.ObjectEventPayload{}
	for _, topic := range []string{services.TopicLLMCreated, services.TopicLLMUpdated, services.TopicLLMDeleted} {
		bus.Subscribe(topic, func(ev eventbridge.Event) {
			var p services.ObjectEventPayload
			require.NoError(t, json.Unmarshal(ev.Payload, &p))
			mu.Lock()
			got[ev.Topic] = append(got[ev.Topic], p)
			mu.Unlock()
		})
	}
	return func(topic string) []services.ObjectEventPayload {
		mu.Lock()
		defer mu.Unlock()
		return append([]services.ObjectEventPayload(nil), got[topic]...)
	}
}

func TestLLMExternalID_ApplyGetDelete(t *testing.T) {
	api, db := setupTestAPI(t)
	events := recordLLMEvents(t, api)
	const extID = "team-a/llms/gpt"
	body := llmApplyBody("Ext GPT", map[string]interface{}{"managed_by": "tyk-operator"})

	w := performRequest(api.router, http.MethodPut, llmByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodeLLM(t, w)
	assert.Equal(t, extID, created.Attributes.ExternalID)
	assert.Equal(t, "tyk-operator", created.Attributes.ManagedBy)
	assert.NotEmpty(t, created.Attributes.ResourceVersion)
	assert.Equal(t, services.REDACTED_VALUE, created.Attributes.APIKey, "the key is never echoed")
	assert.NotContains(t, w.Body.String(), "sk-apply")

	// Twice more: 200, same LLM, nothing written.
	for i := 0; i < 2; i++ {
		w = performRequest(api.router, http.MethodPut, llmByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		same := decodeLLM(t, w)
		assert.NotContains(t, w.Body.String(), "sk-apply", "a no-op answer never echoes the key")
		assert.Equal(t, created.ID, same.ID)
		assert.Equal(t, created.Attributes.ResourceVersion, same.Attributes.ResourceVersion)
	}
	assert.Len(t, events(services.TopicLLMCreated), 1)
	assert.Empty(t, events(services.TopicLLMUpdated))
	var n int64
	require.NoError(t, db.Model(&models.LLM{}).Where("external_id = ?", extID).Count(&n).Error)
	assert.Equal(t, int64(1), n)

	// Full replace: omitted attributes reset, explicit false is false.
	w = performRequest(api.router, http.MethodPut, llmByExt+extID, llmApplyBody("Ext GPT", map[string]interface{}{
		"allowed_models": nil, "metadata": nil, "dont_log_bodies": false, "active": false,
	}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	replaced := decodeLLM(t, w)
	assert.Equal(t, created.ID, replaced.ID)
	assert.Empty(t, replaced.Attributes.AllowedModels)
	assert.Empty(t, replaced.Attributes.Metadata)
	assert.False(t, replaced.Attributes.DontLogBodies)
	assert.False(t, replaced.Attributes.Active)
	assert.Equal(t, "tyk-operator", replaced.Attributes.ManagedBy, "an omitted managed_by is kept")
	assert.Len(t, events(services.TopicLLMUpdated), 1)

	// GET, and the list filter.
	w = performRequest(api.router, http.MethodGet, llmByExt+extID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, created.ID, decodeLLM(t, w).ID)
	w = performRequest(api.router, http.MethodGet, "/api/v1/llms?external_id=team-a%2Fllms%2Fgpt", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list struct{ Data []LLMResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Data, 1)
	assert.Equal(t, created.ID, list.Data[0].ID)

	// DELETE 204 with one deleted event carrying the external_id; again 204.
	w = performRequest(api.router, http.MethodDelete, llmByExt+extID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	deleted := events(services.TopicLLMDeleted)
	require.Len(t, deleted, 1)
	assert.Equal(t, extID, deleted[0].ExternalID)
	w = performRequest(api.router, http.MethodDelete, llmByExt+extID, nil)
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Len(t, events(services.TopicLLMDeleted), 1)
	w = performRequest(api.router, http.MethodGet, llmByExt+extID, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// D2: the same body again creates a new LLM (same name, same
	// external_id; the soft-deleted row blocks neither).
	w = performRequest(api.router, http.MethodPut, llmByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.NotEqual(t, created.ID, decodeLLM(t, w).ID)
}

func TestLLMExternalID_FilterExternalIDs(t *testing.T) {
	api, _ := setupTestAPI(t)
	var ids []string
	for _, n := range []string{"a", "b"} {
		f := &models.Filter{Name: "ext filter " + n, Description: "d", Script: []byte("x"), Kind: models.FilterKindScript}
		f.ExternalID = "filters/" + n
		require.NoError(t, api.service.DB.Create(f).Error)
		ids = append(ids, f.ExternalID)
	}

	w := performRequest(api.router, http.MethodPut, llmByExt+"llms/filtered", llmApplyBody("Filtered", map[string]interface{}{
		"filter_external_ids": []string{ids[1], ids[0]},
	}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	got := decodeLLM(t, w)
	require.Len(t, got.Attributes.Filters, 2)
	assert.Equal(t, "ext filter b", got.Attributes.Filters[0].Attributes.Name, "chain order as given")
	assert.Equal(t, "ext filter a", got.Attributes.Filters[1].Attributes.Name)

	// Unknown: 422 naming it, nothing changed.
	w = performRequest(api.router, http.MethodPut, llmByExt+"llms/filtered", llmApplyBody("Filtered", map[string]interface{}{
		"filter_external_ids": []string{ids[0], "filters/missing"}, "default_model": "changed",
	}))
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	meta := decodeExternalIDError(t, w).Errors[0].Meta
	assert.Equal(t, []interface{}{"filters/missing"}, meta["missing"])
	w = performRequest(api.router, http.MethodGet, llmByExt+"llms/filtered", nil)
	assert.Equal(t, "gpt-4o", decodeLLM(t, w).Attributes.DefaultModel)
	assert.Len(t, decodeLLM(t, w).Attributes.Filters, 2)

	// An unknown filter id: 422 naming it, nothing created.
	w = performRequest(api.router, http.MethodPut, llmByExt+"llms/bad-filter-id", llmApplyBody("Bad Filter Id", map[string]interface{}{
		"filters": []uint{99999},
	}))
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Equal(t, []interface{}{"99999"}, decodeExternalIDError(t, w).Errors[0].Meta["missing"])
	w = performRequest(api.router, http.MethodGet, llmByExt+"llms/bad-filter-id", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// POST and PATCH check filter ids the same way.
	w = performRequest(api.router, http.MethodPost, "/api/v1/llms", llmApplyBody("Posted Bad Filter", map[string]interface{}{
		"filters": []uint{99999},
	}))
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	var n int64
	require.NoError(t, api.service.DB.Model(&models.LLM{}).Where("name = ?", "Posted Bad Filter").Count(&n).Error)
	assert.Zero(t, n, "no LLM created")
	w = performRequest(api.router, http.MethodGet, llmByExt+"llms/filtered", nil)
	filtered := decodeLLM(t, w)
	w = performRequest(api.router, http.MethodPatch, "/api/v1/llms/"+filtered.ID, map[string]interface{}{
		"data": map[string]interface{}{"attributes": map[string]interface{}{"filters": []uint{99999}}}})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())

	// Both filters and filter_external_ids: 400.
	w = performRequest(api.router, http.MethodPut, llmByExt+"llms/filtered", llmApplyBody("Filtered", map[string]interface{}{
		"filter_external_ids": []string{ids[0]}, "filters": []uint{1},
	}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// POST takes them too.
	w = performRequest(api.router, http.MethodPost, "/api/v1/llms", llmApplyBody("Posted Filtered", map[string]interface{}{
		"filter_external_ids": []string{ids[0]},
	}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	require.Len(t, decodeLLM(t, w).Attributes.Filters, 1)
}

func TestLLMExternalID_Refusals(t *testing.T) {
	api, _ := setupTestAPI(t)

	// The response placeholder is not a credential.
	for name, extra := range map[string]map[string]interface{}{
		"api_key":  {"api_key": services.REDACTED_VALUE},
		"metadata": {"metadata": map[string]interface{}{"aws_secret_access_key": services.REDACTED_VALUE}},
	} {
		w := performRequest(api.router, http.MethodPut, llmByExt+"llms/redacted", llmApplyBody("Redacted", extra))
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
	}

	// A name whose slug another LLM has: 409 naming it, whatever the
	// external_ids.
	w := performRequest(api.router, http.MethodPut, llmByExt+"ns-a/gpt", llmApplyBody("Same Name", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	first := decodeLLM(t, w)
	w = performRequest(api.router, http.MethodPut, llmByExt+"ns-b/gpt", llmApplyBody("same-name", nil))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	doc := decodeExternalIDError(t, w)
	assert.Equal(t, float64(extTestID(t, first.ID)), doc.Errors[0].Meta["existing_id"])
	assert.Contains(t, doc.Errors[0].Detail, "slug")

	// A PUT does not move the LLM to another Workspace.
	w = performRequest(api.router, http.MethodPut, llmByExt+"ns-a/gpt", llmApplyBody("Same Name", map[string]interface{}{"workspace_id": otherWorkspaceID}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
}

// POST with an external_id, its duplicate, and adoption by PATCH.
func TestLLMExternalID_PostAndAdoption(t *testing.T) {
	api, _ := setupTestAPI(t)

	w := performRequest(api.router, http.MethodPost, "/api/v1/llms", llmApplyBody("Posted", map[string]interface{}{"external_id": "llms/posted", "managed_by": "terraform"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	posted := decodeLLM(t, w)
	assert.Equal(t, "llms/posted", posted.Attributes.ExternalID)
	assert.Equal(t, "terraform", posted.Attributes.ManagedBy)
	w = performRequest(api.router, http.MethodPost, "/api/v1/llms", llmApplyBody("Posted Again", map[string]interface{}{"external_id": "llms/posted"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, float64(extTestID(t, posted.ID)), decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])

	// An unmanaged LLM is adopted once by PATCH; PUT then updates it.
	w = performRequest(api.router, http.MethodPost, "/api/v1/llms", llmApplyBody("Legacy", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	legacy := decodeLLM(t, w)
	assert.Empty(t, legacy.Attributes.ExternalID)
	patch := func(attrs map[string]interface{}) *httptest.ResponseRecorder {
		return performRequest(api.router, http.MethodPatch, "/api/v1/llms/"+legacy.ID,
			map[string]interface{}{"data": map[string]interface{}{"type": "llms", "attributes": attrs}})
	}
	w = patch(map[string]interface{}{"external_id": "llms/legacy"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "llms/legacy", decodeLLM(t, w).Attributes.ExternalID)
	assert.Equal(t, "Legacy", decodeLLM(t, w).Attributes.Name, "the rest of the LLM is untouched")

	w = patch(map[string]interface{}{"short_description": "kept id"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "llms/legacy", decodeLLM(t, w).Attributes.ExternalID, "PATCH without it keeps it")
	w = patch(map[string]interface{}{"external_id": "llms/other"})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	w = patch(map[string]interface{}{"external_id": "Not Valid"})
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = performRequest(api.router, http.MethodPut, llmByExt+"llms/legacy", llmApplyBody("Legacy", map[string]interface{}{"default_model": "gpt-4o-mini"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, legacy.ID, decodeLLM(t, w).ID)
}

// The routes carry the permissions of PATCH, GET and DELETE /llms/:id.
func TestLLMExternalID_Permissions(t *testing.T) {
	api, _ := setupTestAPI(t)
	path := "/api/v1/llms/by-external-id/*external_id"
	for method, want := range map[string]authz.Permission{
		http.MethodPut:    api.routePerms[routeKey(http.MethodPatch, "/api/v1/llms/:id")].perm,
		http.MethodGet:    api.routePerms[routeKey(http.MethodGet, "/api/v1/llms/:id")].perm,
		http.MethodDelete: api.routePerms[routeKey(http.MethodDelete, "/api/v1/llms/:id")].perm,
	} {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, method)
		assert.NotEmpty(t, want, method)
		assert.Equal(t, want, e.perm, method)
	}
}

// Community Edition: a non-admin is refused all three.
func TestLLMExternalID_NonAdminDenied(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, http.MethodPut, llmByExt+"llms/rbac", llmApplyBody("RBAC", nil), admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		w := apitest.PerformAuthRequest(api.router, method, llmByExt+"llms/rbac", llmApplyBody("RBAC", nil), member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", method, w.Body.String())
	}
}

// The shared mapping of errors an adapter has mapped itself, and of the
// licence limit.
func TestWriteExternalIDError_MappedAndQuota(t *testing.T) {
	api, _ := setupTestAPI(t)
	run := func(err error) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		api.writeExternalIDError(c, services.ExternalKindLLM, "llms/x", err)
		return w
	}
	w := run(withStatus(http.StatusConflict, errors.New("linked to embedders")))
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "linked to embedders")
	assert.Equal(t, http.StatusBadRequest, run(withStatus(http.StatusBadRequest, errors.New("bad rung"))).Code)
	w = run(fmt.Errorf("create: %w", entitlements.NewExceededError("licensed limit of 1 LLM")))
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), entitlements.CodeQuotaExceeded)
}

// The LLM routes through the real handlers on SQLite and Postgres (CI's
// external-ids-api suite): apply, no-op, filter_external_ids, the slug
// conflict, adoption, POST duplicate, D2 delete then re-apply, and
// concurrent PUTs of one new external_id.
func TestLLMByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		api := newExternalIDTestAPI(t, db)
		extID := "llms/pg-" + string(e)
		name := "PG LLM " + string(e)
		f := &models.Filter{Name: "pg filter " + string(e), Description: "d", Script: []byte("x")}
		f.ExternalID = "filters/pg-" + string(e)
		require.NoError(t, db.Create(f).Error)
		body := llmApplyBody(name, map[string]interface{}{"filter_external_ids": []string{f.ExternalID}})

		w := performRequest(api.router, http.MethodPut, llmByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeLLM(t, w)
		require.Len(t, created.Attributes.Filters, 1)
		w = performRequest(api.router, http.MethodPut, llmByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeLLM(t, w).Attributes.ResourceVersion, "a no-op keeps the version")

		// Unknown reference: 422, nothing changed.
		w = performRequest(api.router, http.MethodPut, llmByExt+extID, llmApplyBody(name, map[string]interface{}{
			"filter_external_ids": []string{"filters/missing"}, "default_model": "changed",
		}))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		w = performRequest(api.router, http.MethodGet, llmByExt+extID, nil)
		assert.Equal(t, "gpt-4o", decodeLLM(t, w).Attributes.DefaultModel)

		// Same slug, another external_id: 409 naming it. POST with the
		// external_id: 409.
		w = performRequest(api.router, http.MethodPut, llmByExt+extID+"-other", llmApplyBody(name, nil))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		assert.Equal(t, float64(extTestID(t, created.ID)), decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])
		w = performRequest(api.router, http.MethodPost, "/api/v1/llms", llmApplyBody(name+" posted", map[string]interface{}{"external_id": extID}))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

		// Adoption of an unmanaged LLM by PATCH, once.
		w = performRequest(api.router, http.MethodPost, "/api/v1/llms", llmApplyBody(name+" legacy", nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		legacy := decodeLLM(t, w)
		w = performRequest(api.router, http.MethodPatch, "/api/v1/llms/"+legacy.ID, map[string]interface{}{
			"data": map[string]interface{}{"attributes": map[string]interface{}{"external_id": extID + "-legacy"}}})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		w = performRequest(api.router, http.MethodPatch, "/api/v1/llms/"+legacy.ID, map[string]interface{}{
			"data": map[string]interface{}{"attributes": map[string]interface{}{"external_id": extID + "-changed"}}})
		assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

		// D2: delete, then the same body again.
		w = performRequest(api.router, http.MethodDelete, llmByExt+extID, nil)
		require.Equal(t, http.StatusNoContent, w.Code)
		w = performRequest(api.router, http.MethodPut, llmByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.NotEqual(t, created.ID, decodeLLM(t, w).ID)

		concurrent := "llms/pg-concurrent-" + string(e)
		codes := make([]int, concurrentPUTs)
		pgtest.Concurrently(concurrentPUTs, func(i int) error {
			codes[i] = performRequest(api.router, http.MethodPut, llmByExt+concurrent, llmApplyBody("PG Concurrent "+string(e), nil)).Code
			return nil
		})
		for i, code := range codes {
			assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "PUT %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "llms", concurrent, true))
	})
}
