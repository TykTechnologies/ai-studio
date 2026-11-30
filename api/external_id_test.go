package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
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

// The by-external-id routes of the reference adopter, model prices
// (prices_external_id_handlers.go), through the shared framework
// (external_id.go).

const priceByExt = "/api/v1/model-prices/by-external-id/"

func priceBody(model string, cpt float64, extra map[string]interface{}) map[string]interface{} {
	attrs := map[string]interface{}{
		"model_name": model, "vendor": "openai", "cpt": cpt, "cpit": cpt / 2, "currency": "USD",
	}
	for k, v := range extra {
		attrs[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "model-prices", "attributes": attrs}}
}

type priceDoc struct {
	Data ModelPriceResponse `json:"data"`
}

func decodePrice(t *testing.T, w *httptest.ResponseRecorder) ModelPriceResponse {
	t.Helper()
	var doc priceDoc
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc), w.Body.String())
	return doc.Data
}

type externalIDErrorDoc struct {
	Errors []struct {
		Title  string                 `json:"title"`
		Detail string                 `json:"detail"`
		Meta   map[string]interface{} `json:"meta"`
	} `json:"errors"`
}

func decodeExternalIDError(t *testing.T, w *httptest.ResponseRecorder) externalIDErrorDoc {
	t.Helper()
	var doc externalIDErrorDoc
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &doc), w.Body.String())
	require.NotEmpty(t, doc.Errors)
	return doc
}

// recordEvents subscribes to the model price events of the API's service.
func recordEvents(t *testing.T, api *API) func(topic string) []services.ObjectEventPayload {
	bus := eventbridge.NewBus()
	api.service.SystemEvents = services.NewSystemEventEmitter(bus, "control")
	var mu sync.Mutex
	got := map[string][]services.ObjectEventPayload{}
	for _, topic := range []string{services.TopicModelPriceCreated, services.TopicModelPriceUpdated, services.TopicModelPriceDeleted} {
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

func TestExternalIDRoutes_ApplyGetDelete(t *testing.T) {
	api, db := setupTestAPI(t)
	events := recordEvents(t, api)
	const extID = "prices/gpt-ext"

	// 201 on create, with the external_id, managed_by, version and ETag.
	w := performRequest(api.router, http.MethodPut, priceByExt+extID, priceBody("gpt-ext", 0.002, map[string]interface{}{"managed_by": "tyk-operator"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	created := decodePrice(t, w)
	assert.Equal(t, extID, created.Attributes.ExternalID)
	assert.Equal(t, "tyk-operator", created.Attributes.ManagedBy)
	assert.NotEmpty(t, created.Attributes.ResourceVersion)
	assert.Equal(t, `"`+created.Attributes.ResourceVersion+`"`, w.Header().Get("ETag"))
	assert.Len(t, events(services.TopicModelPriceCreated), 1)

	// 200 no-op: same id, nothing written, no event.
	w = performRequest(api.router, http.MethodPut, priceByExt+extID, priceBody("gpt-ext", 0.002, map[string]interface{}{"managed_by": "tyk-operator"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	same := decodePrice(t, w)
	assert.Equal(t, created.ID, same.ID)
	assert.Equal(t, created.Attributes.ResourceVersion, same.Attributes.ResourceVersion)
	assert.Empty(t, events(services.TopicModelPriceUpdated))

	// 200 update: full replace (cpit omitted is 0), one updated event.
	body := priceBody("gpt-ext", 0.003, nil)
	delete(body["data"].(map[string]interface{})["attributes"].(map[string]interface{}), "cpit")
	w = performRequest(api.router, http.MethodPut, priceByExt+extID, body)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	updated := decodePrice(t, w)
	assert.Equal(t, created.ID, updated.ID)
	assert.Equal(t, 0.003, updated.Attributes.CPT)
	assert.Equal(t, 0.0, updated.Attributes.CPIT)
	assert.Equal(t, "tyk-operator", updated.Attributes.ManagedBy, "an omitted managed_by is kept")
	assert.Len(t, events(services.TopicModelPriceUpdated), 1)

	// GET 200.
	w = performRequest(api.router, http.MethodGet, priceByExt+extID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, created.ID, decodePrice(t, w).ID)
	assert.NotEmpty(t, w.Header().Get("ETag"))

	// The list filter.
	w = performRequest(api.router, http.MethodGet, "/api/v1/model-prices?external_id="+extID, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var list struct{ Data []ModelPriceResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	require.Len(t, list.Data, 1)
	assert.Equal(t, created.ID, list.Data[0].ID)
	w = performRequest(api.router, http.MethodGet, "/api/v1/model-prices?external_id=nobody", nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Empty(t, list.Data)
	w = performRequest(api.router, http.MethodGet, "/api/v1/model-prices?external_id=Bad%20ID", nil)
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// DELETE 204, the deleted event carries the external_id; then 204
	// again, GET 404.
	w = performRequest(api.router, http.MethodDelete, priceByExt+extID, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	deleted := events(services.TopicModelPriceDeleted)
	require.Len(t, deleted, 1)
	assert.Equal(t, extID, deleted[0].ExternalID)
	assert.Equal(t, extTestID(t, created.ID), deleted[0].ObjectID)
	assert.Equal(t, "model_price", deleted[0].ObjectType)
	w = performRequest(api.router, http.MethodDelete, priceByExt+extID, nil)
	assert.Equal(t, http.StatusNoContent, w.Code)
	assert.Len(t, events(services.TopicModelPriceDeleted), 1, "no event for an absent object")
	w = performRequest(api.router, http.MethodGet, priceByExt+extID, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// Re-apply after delete: a new object (D2).
	w = performRequest(api.router, http.MethodPut, priceByExt+extID, priceBody("gpt-ext", 0.002, nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.NotEqual(t, created.ID, decodePrice(t, w).ID)
	var n int64
	require.NoError(t, db.Model(&models.ModelPrice{}).Where("external_id = ?", extID).Count(&n).Error)
	assert.Equal(t, int64(1), n)
}

func TestExternalIDRoutes_BadRequests(t *testing.T) {
	api, _ := setupTestAPI(t)
	for name, tc := range map[string]struct {
		path string
		body interface{}
	}{
		"invalid path id":   {priceByExt + "Not_Valid", priceBody("gpt-bad", 0.001, nil)},
		"empty path id":     {priceByExt, priceBody("gpt-bad", 0.001, nil)},
		"double-encoded /":  {priceByExt + "a%252Fb", priceBody("gpt-bad", 0.001, nil)},
		"body id mismatch":  {priceByExt + "prices/a", priceBody("gpt-bad", 0.001, map[string]interface{}{"external_id": "prices/b"})},
		"managed_by length": {priceByExt + "prices/a", priceBody("gpt-bad", 0.001, map[string]interface{}{"managed_by": string(make([]byte, 65))})},
		"invalid body":      {priceByExt + "prices/a", priceBody("", 0.001, nil)},
		"implausible price": {priceByExt + "prices/a", priceBody("gpt-bad", 3, nil)},
	} {
		w := performRequest(api.router, http.MethodPut, tc.path, tc.body)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", name, w.Body.String())
	}
	// A body external_id equal to the path's is fine.
	w := performRequest(api.router, http.MethodPut, priceByExt+"prices/a", priceBody("gpt-ok", 0.001, map[string]interface{}{"external_id": "prices/a"}))
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

// IDs containing '/' work URL-encoded and plain; the server decodes once.
func TestExternalIDRoutes_SlashInExternalID(t *testing.T) {
	api, _ := setupTestAPI(t)
	w := performRequest(api.router, http.MethodPut, priceByExt+"team%2Fa%2Fgpt-slash", priceBody("gpt-slash", 0.001, nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "team/a/gpt-slash", decodePrice(t, w).Attributes.ExternalID)
	w = performRequest(api.router, http.MethodGet, priceByExt+"team/a/gpt-slash", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodGet, "/api/v1/model-prices?external_id=team%2Fa%2Fgpt-slash", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "team/a/gpt-slash")
}

func TestExternalIDRoutes_Conflicts(t *testing.T) {
	api, _ := setupTestAPI(t)

	// PUT for a model and vendor an unmanaged price already has: 409
	// naming it; PUT never matches by name.
	w := performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody("gpt-taken", 0.001, nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	unmanaged := decodePrice(t, w)
	w = performRequest(api.router, http.MethodPut, priceByExt+"prices/taken", priceBody("gpt-taken", 0.002, nil))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, float64(extTestID(t, unmanaged.ID)), decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])

	// Adoption: PATCH sets the external_id once; then PUT updates it.
	w = performRequest(api.router, http.MethodPatch, "/api/v1/model-prices/"+unmanaged.ID, priceBody("gpt-taken", 0.001, map[string]interface{}{"external_id": "prices/taken"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "prices/taken", decodePrice(t, w).Attributes.ExternalID)
	w = performRequest(api.router, http.MethodPut, priceByExt+"prices/taken", priceBody("gpt-taken", 0.002, nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, unmanaged.ID, decodePrice(t, w).ID)

	// A PATCH that leaves it out keeps it; one that changes it is a 409.
	w = performRequest(api.router, http.MethodPatch, "/api/v1/model-prices/"+unmanaged.ID, map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"currency": "EUR"}}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "prices/taken", decodePrice(t, w).Attributes.ExternalID)
	w = performRequest(api.router, http.MethodPatch, "/api/v1/model-prices/"+unmanaged.ID, priceBody("gpt-taken", 0.001, map[string]interface{}{"external_id": "prices/other"}))
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// POST with an external_id; a second POST with it is a 409 naming the
	// existing price and the external_id.
	w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody("gpt-post", 0.001, map[string]interface{}{"external_id": "prices/post", "managed_by": "terraform"}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	posted := decodePrice(t, w)
	assert.Equal(t, "prices/post", posted.Attributes.ExternalID)
	assert.Equal(t, "terraform", posted.Attributes.ManagedBy)
	w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody("gpt-post-2", 0.001, map[string]interface{}{"external_id": "prices/post"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	meta := decodeExternalIDError(t, w).Errors[0].Meta
	assert.Equal(t, float64(extTestID(t, posted.ID)), meta["existing_id"])
	assert.Equal(t, "prices/post", meta["external_id"])
	w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody("gpt-post-3", 0.001, map[string]interface{}{"external_id": "Bad"}))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

// The shared mapping of the errors no model price route produces yet: 412
// (If-Match, p8a.13) and 422 (unknown references).
func TestWriteExternalIDError(t *testing.T) {
	api, _ := setupTestAPI(t)
	run := func(err error) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		api.writeExternalIDError(c, services.ExternalKindApp, "apps/x", err)
		return w
	}
	assert.Equal(t, http.StatusPreconditionFailed, run(services.ErrPreconditionFailed).Code)
	assert.Equal(t, http.StatusServiceUnavailable, run(services.ErrApplyLockTimeout).Code)
	w := run(&services.ErrUnknownReferences{Kind: services.ExternalKindLLM, Missing: []string{"llms/a", "llms/b"}})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code)
	meta := decodeExternalIDError(t, w).Errors[0].Meta
	assert.Equal(t, "llm", meta["kind"])
	assert.Equal(t, []interface{}{"llms/a", "llms/b"}, meta["missing"])
	assert.Equal(t, http.StatusNotFound, run(services.ErrExternalIDNotFound).Code)
	assert.Equal(t, http.StatusConflict, run(models.ErrExternalIDImmutable).Code)
	assert.Equal(t, http.StatusBadRequest, run(models.ErrInvalidExternalID).Code)
	w = run(errors.New("boom: pq secret detail"))
	assert.Equal(t, http.StatusInternalServerError, w.Code)
	assert.NotContains(t, w.Body.String(), "secret detail", "an unmapped error is logged, not sent")
}

// The routes carry the permissions of the type's create/update, read and
// delete routes.
func TestExternalIDRoutes_Permissions(t *testing.T) {
	api, _ := setupTestAPI(t)
	path := "/api/v1/model-prices/by-external-id/*external_id"
	for method, want := range map[string]authz.Permission{
		http.MethodPut:    api.routePerms[routeKey(http.MethodPatch, "/api/v1/model-prices/:id")].perm,
		http.MethodGet:    api.routePerms[routeKey(http.MethodGet, "/api/v1/model-prices/:id")].perm,
		http.MethodDelete: api.routePerms[routeKey(http.MethodDelete, "/api/v1/model-prices/:id")].perm,
	} {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, method)
		assert.Equal(t, want, e.perm, method)
		assert.NotEmpty(t, want, method)
	}
	assert.Equal(t, authz.Write("model-prices"), api.routePerms[routeKey(http.MethodPut, path)].perm)
}

// Community Edition: a non-admin is refused all three.
func TestExternalIDRoutes_NonAdminDenied(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, http.MethodPut, priceByExt+"prices/rbac", priceBody("gpt-rbac", 0.001, nil), admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		w := apitest.PerformAuthRequest(api.router, method, priceByExt+"prices/rbac", priceBody("gpt-rbac", 0.002, nil), member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", method, w.Body.String())
	}
}

func extTestID(t *testing.T, s string) uint {
	t.Helper()
	n, err := strconv.ParseUint(s, 10, 64)
	require.NoError(t, err)
	return uint(n)
}

// The version is to the microsecond, what Postgres stores: the object a
// create returns (UpdatedAt in memory, with nanoseconds) and the same
// object read back have the same version (midsommar-clean-p8a.61).
func TestResourceVersionIsToTheMicrosecond(t *testing.T) {
	at := time.Date(2026, 11, 30, 5, 0, 9, 631891403, time.UTC)
	assert.Equal(t, "2026-11-30T05:00:09.631891Z", resourceVersion(at))
	assert.Equal(t, resourceVersion(at), resourceVersion(at.Truncate(time.Microsecond)), "written and read back agree")
	assert.Equal(t, "", resourceVersion(time.Time{}))
}

// newExternalIDTestAPI builds an API on db (a pgtest database).
func newExternalIDTestAPI(t *testing.T, db *gorm.DB) *API {
	t.Helper()
	service := apitest.SetupTestService(db)
	return NewAPI(service, true, apitest.SetupTestAuthService(db, service), apitest.SetupTestAuthConfig(db, service), nil, emptyFile, nil)
}

// The model price by-external-id routes through the real handlers on
// SQLite and Postgres (CI: the external-ids-api suite): the version is the
// same on create, read and no-op (Postgres stores microseconds,
// midsommar-clean-p8a.61); delete then the same PUT creates a new row
// (D2); concurrent PUTs give one row and no 5xx; a POST with the
// external_id that loses to the PUT gets a 409 naming the existing price
// (midsommar-clean-p8a.65).
func TestModelPriceByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		api := newExternalIDTestAPI(t, db)
		extID := "prices/pg-" + string(e)
		body := priceBody("gpt-pg-"+string(e), 0.002, nil)

		w := performRequest(api.router, http.MethodPut, priceByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodePrice(t, w)
		version := created.Attributes.ResourceVersion
		w = performRequest(api.router, http.MethodGet, priceByExt+extID, nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, version, decodePrice(t, w).Attributes.ResourceVersion, "create and read agree")
		assert.Equal(t, `"`+version+`"`, w.Header().Get("ETag"))
		w = performRequest(api.router, http.MethodPut, priceByExt+extID, body)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, version, decodePrice(t, w).Attributes.ResourceVersion, "a no-op keeps the version")

		// A POST with the external_id: same model (the natural key) or
		// another one, a 409 naming the existing price.
		for _, model := range []string{"gpt-pg-" + string(e), "gpt-pg-other-" + string(e)} {
			w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody(model, 0.003, map[string]interface{}{"external_id": extID}))
			require.Equal(t, http.StatusConflict, w.Code, "%s: %s", model, w.Body.String())
			meta := decodeExternalIDError(t, w).Errors[0].Meta
			assert.Equal(t, float64(extTestID(t, created.ID)), meta["existing_id"], model)
			assert.Equal(t, extID, meta["external_id"], model)
		}

		// A clash on model and vendor names the existing price's own
		// external_id, never the request's (midsommar-clean-p8a.67).
		w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody("gpt-pg-unmanaged-"+string(e), 0.001, nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		unmanaged := decodePrice(t, w)
		w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody("gpt-pg-unmanaged-"+string(e), 0.002, map[string]interface{}{"external_id": "prices/newcomer-" + string(e)}))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		meta := decodeExternalIDError(t, w).Errors[0].Meta
		assert.Equal(t, float64(extTestID(t, unmanaged.ID)), meta["existing_id"])
		assert.NotContains(t, meta, "external_id", "the existing price has none")
		w = performRequest(api.router, http.MethodPost, "/api/v1/model-prices", priceBody("gpt-pg-"+string(e), 0.002, map[string]interface{}{"external_id": "prices/other-" + string(e)}))
		require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
		meta = decodeExternalIDError(t, w).Errors[0].Meta
		assert.Equal(t, float64(extTestID(t, created.ID)), meta["existing_id"])
		assert.Equal(t, extID, meta["external_id"], "the existing price's own external_id")

		w = performRequest(api.router, http.MethodDelete, priceByExt+extID, nil)
		require.Equal(t, http.StatusNoContent, w.Code)
		w = performRequest(api.router, http.MethodPut, priceByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

		concurrent := "prices/pg-concurrent-" + string(e)
		const racingPuts = 8
		codes := make([]int, racingPuts)
		pgtest.Concurrently(racingPuts, func(i int) error {
			codes[i] = performRequest(api.router, http.MethodPut, priceByExt+concurrent, priceBody("gpt-pg-conc-"+string(e), 0.001, nil)).Code
			return nil
		})
		for i, code := range codes {
			assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "PUT %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", concurrent, true))
	})
}

// A by-external-id adapter with a nil required hook is refused at
// registration (boot), naming the resource and the hook, not on the first
// request that reaches the hook.
func TestRegisterExternalIDRoutes_PanicsOnMissingHook(t *testing.T) {
	complete := func() externalIDRoutes[models.ModelPrice] {
		return externalIDRoutes[models.ModelPrice]{
			resource: "model-prices",
			kind:     services.ExternalKindModelPrice,
			decode:   func(*gin.Context) (*models.ModelPrice, bool) { return nil, false },
			apply: func(*gin.Context, string, *models.ModelPrice, string) (services.ApplyResult[models.ModelPrice], error) {
				return services.ApplyResult[models.ModelPrice]{}, nil
			},
			load:      func(*gin.Context, uint) (*models.ModelPrice, error) { return nil, nil },
			remove:    func(*gin.Context, *models.ModelPrice) error { return nil },
			serialize: func(*models.ModelPrice) interface{} { return nil },
			idOf:      func(p *models.ModelPrice) uint { return p.ID },
			updatedAt: func(p *models.ModelPrice) time.Time { return p.UpdatedAt },
		}
	}
	assert.NotPanics(t, func() { complete().mustBeComplete() })
	// serializeCtx stands in for serialize.
	withCtx := complete()
	withCtx.serialize = nil
	withCtx.serializeCtx = func(*gin.Context, *models.ModelPrice) interface{} { return nil }
	assert.NotPanics(t, func() { withCtx.mustBeComplete() })

	for name, clear := range map[string]func(*externalIDRoutes[models.ModelPrice]){
		"decode":    func(h *externalIDRoutes[models.ModelPrice]) { h.decode = nil },
		"apply":     func(h *externalIDRoutes[models.ModelPrice]) { h.apply = nil },
		"load":      func(h *externalIDRoutes[models.ModelPrice]) { h.load = nil },
		"remove":    func(h *externalIDRoutes[models.ModelPrice]) { h.remove = nil },
		"serialize": func(h *externalIDRoutes[models.ModelPrice]) { h.serialize = nil },
		"idOf":      func(h *externalIDRoutes[models.ModelPrice]) { h.idOf = nil },
		"updatedAt": func(h *externalIDRoutes[models.ModelPrice]) { h.updatedAt = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := complete()
			clear(&h)
			// The check runs before the router is touched: a nil router
			// would panic differently.
			assert.PanicsWithValue(t,
				`external_id: by-external-id routes of "model-prices" have no `+name+` hook`,
				func() { registerExternalIDRoutes[models.ModelPrice](nil, h) })
		})
	}

	h := complete()
	h.resource = ""
	assert.PanicsWithValue(t, "external_id: by-external-id routes registered without a resource",
		func() { registerExternalIDRoutes[models.ModelPrice](nil, h) })
}
