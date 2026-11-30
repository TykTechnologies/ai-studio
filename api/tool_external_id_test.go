package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PUT, GET and DELETE /tools/by-external-id/..., and external_id on POST,
// PATCH and the list (tool_external_id_handlers.go).

const toolByExt = "/api/v1/tools/by-external-id/"

func toolApplyBody(name string, extra map[string]interface{}) map[string]interface{} {
	attrs := map[string]interface{}{
		"name": name, "description": "d", "tool_type": models.ToolTypeREST, "oas_spec": testToolSpec,
		"privacy_score": 10, "auth_key": "tool-key", "auth_schema_name": "bearer",
		"operations": []string{"listItems"}, "rest_access_enabled": true,
	}
	for k, v := range extra {
		if v == nil {
			delete(attrs, k)
			continue
		}
		attrs[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "tools", "attributes": attrs}}
}

func recordToolEvents(t *testing.T, api *API) func(topic string) []services.ObjectEventPayload {
	return recordTopics(t, api, services.TopicToolCreated, services.TopicToolUpdated, services.TopicToolDeleted)
}

func TestToolExternalID_ApplyGetDelete(t *testing.T) {
	api, db := setupTestAPI(t)
	events := recordToolEvents(t, api)
	const extID = "team-a/tools/items"
	body := toolApplyBody("Ext Items", map[string]interface{}{"managed_by": "tyk-operator"})

	w := performRequest(api.router, http.MethodPut, toolByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodeTool(t, w)
	assert.Equal(t, extID, created.Attributes.ExternalID)
	assert.Equal(t, "tyk-operator", created.Attributes.ManagedBy)
	assert.Equal(t, services.REDACTED_VALUE, created.Attributes.AuthKey)
	assert.NotContains(t, w.Body.String(), "tool-key")
	assert.True(t, created.Attributes.Active, "omitted active is live")

	for i := 0; i < 2; i++ {
		w = performRequest(api.router, http.MethodPut, toolByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.ID, decodeTool(t, w).ID)
		assert.Equal(t, created.Attributes.ResourceVersion, decodeTool(t, w).Attributes.ResourceVersion)
	}
	assert.Len(t, events(services.TopicToolCreated), 1)
	assert.Empty(t, events(services.TopicToolUpdated))
	var n int64
	require.NoError(t, db.Model(&models.Tool{}).Where("external_id = ?", extID).Count(&n).Error)
	assert.Equal(t, int64(1), n)

	// Full replace: explicit false, omitted switches and key reset.
	w = performRequest(api.router, http.MethodPut, toolByExt+extID, toolApplyBody("Ext Items", map[string]interface{}{
		"active": false, "rest_access_enabled": nil, "auth_key": nil, "operations": nil,
	}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	replaced := decodeTool(t, w)
	assert.False(t, replaced.Attributes.Active)
	assert.False(t, replaced.Attributes.HasAuthKey)
	assert.Empty(t, replaced.Attributes.Operations)
	assert.Len(t, events(services.TopicToolUpdated), 1)
	stored := models.NewTool()
	require.NoError(t, stored.Get(db, extTestID(t, created.ID)))
	assert.False(t, stored.Active)
	assert.False(t, stored.RESTAccessEnabled())

	// An omitted active keeps the stored value on update: the same body
	// without it is a no-op, the tool stays a draft.
	w = performRequest(api.router, http.MethodPut, toolByExt+extID, toolApplyBody("Ext Items", map[string]interface{}{
		"rest_access_enabled": nil, "auth_key": nil, "operations": nil,
	}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, decodeTool(t, w).Attributes.Active)
	assert.Len(t, events(services.TopicToolUpdated), 1, "a no-op")

	// GET, list filter, DELETE twice, then D2 re-apply.
	w = performRequest(api.router, http.MethodGet, toolByExt+extID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodGet, "/api/v1/tools?external_id=team-a%2Ftools%2Fitems", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list struct{ Data []ToolResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Data, 1)
	w = performRequest(api.router, http.MethodDelete, toolByExt+extID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	deleted := events(services.TopicToolDeleted)
	require.Len(t, deleted, 1)
	assert.Equal(t, extID, deleted[0].ExternalID)
	w = performRequest(api.router, http.MethodDelete, toolByExt+extID, nil)
	assert.Equal(t, http.StatusNoContent, w.Code)
	w = performRequest(api.router, http.MethodGet, toolByExt+extID, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
	w = performRequest(api.router, http.MethodPut, toolByExt+extID, body)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.NotEqual(t, created.ID, decodeTool(t, w).ID)
}

func TestToolExternalID_References(t *testing.T) {
	api, _ := setupTestAPI(t)
	f := &models.Filter{Name: "tool ext filter", Description: "d", Script: []byte("x")}
	f.ExternalID = "filters/tool"
	require.NoError(t, api.service.DB.Create(f).Error)
	w := performRequest(api.router, http.MethodPut, toolByExt+"tools/dep", toolApplyBody("Dep Tool", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	w = performRequest(api.router, http.MethodPut, toolByExt+"tools/main", toolApplyBody("Main Tool", map[string]interface{}{
		"filter_external_ids": []string{"filters/tool"}, "dependency_external_ids": []string{"tools/dep"},
	}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	main := decodeTool(t, w)
	require.Len(t, main.Attributes.Filters, 1)
	require.Len(t, main.Attributes.Dependencies, 1)
	assert.Equal(t, "Dep Tool", main.Attributes.Dependencies[0].Attributes.Name)

	// Unknown: 422 naming it, nothing changed.
	w = performRequest(api.router, http.MethodPut, toolByExt+"tools/main", toolApplyBody("Main Tool", map[string]interface{}{
		"filter_external_ids": []string{"filters/tool"}, "dependency_external_ids": []string{"tools/missing"}, "description": "changed",
	}))
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Equal(t, []interface{}{"tools/missing"}, decodeExternalIDError(t, w).Errors[0].Meta["missing"])
	w = performRequest(api.router, http.MethodGet, toolByExt+"tools/main", nil)
	assert.Equal(t, "d", decodeTool(t, w).Attributes.Description)

	// Unknown numeric ids: 422 naming them, no tool created.
	for attr, kind := range map[string]string{"filters": "filter", "dependencies": "tool"} {
		w = performRequest(api.router, http.MethodPut, toolByExt+"tools/bad-ids", toolApplyBody("Bad Ids Tool", map[string]interface{}{
			attr: []uint{99999},
		}))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, "%s: %s", attr, w.Body.String())
		meta := decodeExternalIDError(t, w).Errors[0].Meta
		assert.Equal(t, []interface{}{"99999"}, meta["missing"], attr)
		assert.Equal(t, kind, meta["kind"], attr)
		w = performRequest(api.router, http.MethodGet, toolByExt+"tools/bad-ids", nil)
		assert.Equal(t, http.StatusNotFound, w.Code, attr)
	}
	var n int64
	require.NoError(t, api.service.DB.Model(&models.Tool{}).Where("name = ?", "Bad Ids Tool").Count(&n).Error)
	assert.Zero(t, n, "no tool row left behind")

	// Both forms: 400. A cycle: 400, nothing written.
	w = performRequest(api.router, http.MethodPut, toolByExt+"tools/main", toolApplyBody("Main Tool", map[string]interface{}{
		"filter_external_ids": []string{"filters/tool"}, "filters": []uint{f.ID},
	}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodPut, toolByExt+"tools/dep", toolApplyBody("Dep Tool", map[string]interface{}{
		"dependency_external_ids": []string{"tools/main"}, "description": "changed",
	}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodGet, toolByExt+"tools/dep", nil)
	assert.Equal(t, "d", decodeTool(t, w).Attributes.Description)
}

func TestToolExternalID_RefusalsPostAndAdoption(t *testing.T) {
	api, _ := setupTestAPI(t)

	w := performRequest(api.router, http.MethodPut, toolByExt+"tools/redacted", toolApplyBody("Redacted", map[string]interface{}{"auth_key": services.REDACTED_VALUE}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// Same slug, other external_id: 409 naming the tool.
	w = performRequest(api.router, http.MethodPut, toolByExt+"ns-a/items", toolApplyBody("Same Tool", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	first := decodeTool(t, w)
	w = performRequest(api.router, http.MethodPut, toolByExt+"ns-b/items", toolApplyBody("same-tool", nil))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, float64(extTestID(t, first.ID)), decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])
	w = performRequest(api.router, http.MethodPut, toolByExt+"ns-a/items", toolApplyBody("Same Tool", map[string]interface{}{"workspace_id": 987654}))
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	// POST and PATCH do not set relationships: their external_id forms
	// are refused rather than dropped, and nothing is created.
	for _, attr := range []string{"filter_external_ids", "dependency_external_ids"} {
		w = performRequest(api.router, http.MethodPost, "/api/v1/tools", toolApplyBody("Refs On Post", map[string]interface{}{attr: []string{"x"}}))
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", attr, w.Body.String())
		assert.Contains(t, w.Body.String(), "by-external-id", attr)
	}
	var refsOnPost int64
	require.NoError(t, api.service.DB.Model(&models.Tool{}).Where("name = ?", "Refs On Post").Count(&refsOnPost).Error)
	assert.Zero(t, refsOnPost)

	// POST with an external_id, its duplicate; adoption by PATCH.
	w = performRequest(api.router, http.MethodPost, "/api/v1/tools", toolApplyBody("Posted Tool", map[string]interface{}{"external_id": "tools/posted"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	posted := decodeTool(t, w)
	assert.Equal(t, "tools/posted", posted.Attributes.ExternalID)
	w = performRequest(api.router, http.MethodPost, "/api/v1/tools", toolApplyBody("Posted Tool 2", map[string]interface{}{"external_id": "tools/posted"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, float64(extTestID(t, posted.ID)), decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])

	w = performRequest(api.router, http.MethodPost, "/api/v1/tools", toolApplyBody("Legacy Tool", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	legacy := decodeTool(t, w)
	patch := func(attrs map[string]interface{}) *httptest.ResponseRecorder {
		return performRequest(api.router, http.MethodPatch, "/api/v1/tools/"+legacy.ID,
			map[string]interface{}{"data": map[string]interface{}{"type": "tools", "attributes": attrs}})
	}
	w = patch(map[string]interface{}{"external_id": "tools/legacy"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "tools/legacy", decodeTool(t, w).Attributes.ExternalID)
	w = patch(map[string]interface{}{"description": "kept"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "tools/legacy", decodeTool(t, w).Attributes.ExternalID)
	w = patch(map[string]interface{}{"external_id": "tools/other"})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	w = patch(map[string]interface{}{"filter_external_ids": []string{"x"}})
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodPut, toolByExt+"tools/legacy", toolApplyBody("Legacy Tool", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, legacy.ID, decodeTool(t, w).ID)
}

func TestToolExternalID_Permissions(t *testing.T) {
	api, _ := setupTestAPI(t)
	path := "/api/v1/tools/by-external-id/*external_id"
	for method, want := range map[string]authz.Permission{
		http.MethodPut:    api.routePerms[routeKey(http.MethodPatch, "/api/v1/tools/:id")].perm,
		http.MethodGet:    api.routePerms[routeKey(http.MethodGet, "/api/v1/tools/:id")].perm,
		http.MethodDelete: api.routePerms[routeKey(http.MethodDelete, "/api/v1/tools/:id")].perm,
	} {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, method)
		assert.NotEmpty(t, want, method)
		assert.Equal(t, want, e.perm, method)
	}
}

func TestToolExternalID_NonAdminDenied(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, http.MethodPut, toolByExt+"tools/rbac", toolApplyBody("RBAC Tool", nil), admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		w := apitest.PerformAuthRequest(api.router, method, toolByExt+"tools/rbac", toolApplyBody("RBAC Tool", nil), member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", method, w.Body.String())
	}
}

// recordTopics subscribes to topics on the API's service events.
func recordTopics(t *testing.T, api *API, topics ...string) func(topic string) []services.ObjectEventPayload {
	bus := eventbridge.NewBus()
	api.service.SystemEvents = services.NewSystemEventEmitter(bus, "control")
	var mu sync.Mutex
	got := map[string][]services.ObjectEventPayload{}
	for _, topic := range topics {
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

// The tool routes through the real handlers on SQLite and Postgres (CI's
// external-ids-api suite).
func TestToolByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		api := newExternalIDTestAPI(t, db)
		extID := "tools/pg-" + string(e)
		name := "PG Tool " + string(e)
		w := performRequest(api.router, http.MethodPut, toolByExt+"tools/pg-dep-"+string(e), toolApplyBody(name+" dep", nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		body := toolApplyBody(name, map[string]interface{}{"dependency_external_ids": []string{"tools/pg-dep-" + string(e)}})

		w = performRequest(api.router, http.MethodPut, toolByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeTool(t, w)
		require.Len(t, created.Attributes.Dependencies, 1)
		w = performRequest(api.router, http.MethodPut, toolByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.Attributes.ResourceVersion, decodeTool(t, w).Attributes.ResourceVersion, "a no-op keeps the version")

		// Explicit false survives the default:true column.
		w = performRequest(api.router, http.MethodPut, toolByExt+extID, toolApplyBody(name, map[string]interface{}{"active": false}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.False(t, decodeTool(t, w).Attributes.Active)

		w = performRequest(api.router, http.MethodPut, toolByExt+extID, toolApplyBody(name, map[string]interface{}{
			"dependency_external_ids": []string{"tools/missing"}}))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		w = performRequest(api.router, http.MethodPut, toolByExt+extID+"-other", toolApplyBody(name, nil))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

		w = performRequest(api.router, http.MethodDelete, toolByExt+extID, nil)
		require.Equal(t, http.StatusNoContent, w.Code)
		w = performRequest(api.router, http.MethodPut, toolByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.NotEqual(t, created.ID, decodeTool(t, w).ID)

		concurrent := "tools/pg-concurrent-" + string(e)
		codes := make([]int, 8)
		pgtest.Concurrently(8, func(i int) error {
			codes[i] = performRequest(api.router, http.MethodPut, toolByExt+concurrent, toolApplyBody("PG Concurrent Tool "+string(e), nil)).Code
			return nil
		})
		for i, code := range codes {
			assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "PUT %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "tools", concurrent, true))
	})
}
