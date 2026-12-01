//go:build enterprise
// +build enterprise

package api

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Rebuild from manifests (TAS-49 DoD-7, midsommar-clean-p8a.15), Enterprise
// half: every phase-1 type, cross-referenced only by external_id, through
// the real handlers as an administrator. Secret -> Filter -> LLM
// (filter_external_ids, $SECRET/ key) -> Tool (filter_external_ids),
// Datasource -> LLM, Data and Tool Catalogues (member external_ids) ->
// Group (catalogue external_ids) -> App -> ModelPrice. Applied to an empty
// database, deleted by external_id, re-applied (no unique-constraint error
// from the soft-deleted rows, D2), then applied three more times with no
// change: same resource_version, no event, no cluster event. On Postgres,
// 10 concurrent applies of each manifest leave one row per external_id.
//
// The proxied calls and the edge checksum are in pkg/studio's
// TestExternalIDRebuildFromManifests_Postgres (Community Edition: an
// Enterprise Studio needs a license to start).

type rebuildEntManifest struct {
	resource, externalID, table string
	attrs                       map[string]interface{}
}

func (m rebuildEntManifest) path() string {
	return "/api/v1/" + m.resource + "/by-external-id/" + url.PathEscape(m.externalID)
}

func (m rebuildEntManifest) body() map[string]interface{} {
	return map[string]interface{}{"data": map[string]interface{}{"type": m.resource, "attributes": m.attrs}}
}

var rebuildEntOAS = base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"Items","version":"1"},` +
	`"servers":[{"url":"https://api.example.com"}],` +
	`"paths":{"/items":{"get":{"operationId":"listItems","responses":{"200":{"description":"OK"}}}}}}`))

func rebuildEntManifests(suffix string, owner uint) []rebuildEntManifest {
	ext := func(s string) string { return "rebuild" + suffix + "/" + s }
	secretName := strings.ToUpper("REBUILD_ENT_KEY" + strings.ReplaceAll(suffix, "-", "_"))
	return []rebuildEntManifest{
		{"secrets", ext("upstream-key"), "secrets", map[string]interface{}{
			"var_name": secretName, "value": "sk-rebuild-ent-upstream",
		}},
		{"filters", ext("secrets-guard"), "filters", map[string]interface{}{
			"name": "Rebuild Secrets Guard" + suffix, "description": "blocks secrets", "kind": models.FilterKindGuardrail,
			"config": map[string]interface{}{"provider": "builtin", "detectors": []interface{}{map[string]interface{}{"name": "secrets"}}, "on_detect": "block"},
		}},
		{"llms", ext("openai"), "llms", map[string]interface{}{
			"name": "Rebuild ENT OpenAI" + suffix, "vendor": "openai", "api_key": "$SECRET/" + secretName,
			"api_endpoint": "https://api.openai.com/v1", "privacy_score": 100, "active": true,
			"default_model": "gpt-4o", "allowed_models": []string{"gpt-4o"},
			"filter_external_ids": []string{ext("secrets-guard")},
		}},
		{"tools", ext("items"), "tools", map[string]interface{}{
			"name": "Rebuild ENT Items" + suffix, "description": "items", "tool_type": "REST", "oas_spec": rebuildEntOAS,
			"privacy_score": 10, "operations": []string{"listItems"}, "rest_access_enabled": true,
			"filter_external_ids": []string{ext("secrets-guard")},
		}},
		{"datasources", ext("docs"), "datasources", map[string]interface{}{
			"name": "Rebuild ENT Docs" + suffix, "short_description": "docs", "privacy_score": 10,
			"db_source_type": "pinecone", "db_conn_string": "https://vec.example", "db_conn_api_key": "vec-key", "db_name": "idx",
			"embed_vendor": "openai", "embed_url": "https://api.openai.com/v1", "embed_api_key": "embed-key",
			"embed_model": "text-embedding-3-small", "tags": []string{"docs"}, "active": true,
		}},
		{"catalogues", ext("llm-catalogue"), "catalogues", map[string]interface{}{
			"name": "Rebuild LLM Catalogue" + suffix, "llm_external_ids": []string{ext("openai")},
		}},
		{"data-catalogues", ext("data-catalogue"), "data_catalogues", map[string]interface{}{
			"name": "Rebuild Data Catalogue" + suffix, "datasource_external_ids": []string{ext("docs")},
		}},
		{"tool-catalogues", ext("tool-catalogue"), "tool_catalogues", map[string]interface{}{
			"name": "Rebuild Tool Catalogue" + suffix, "tool_external_ids": []string{ext("items")},
		}},
		{"groups", ext("team"), "groups", map[string]interface{}{
			"name": "Rebuild Team" + suffix,
			"catalogue_external_ids":      []string{ext("llm-catalogue")},
			"data_catalogue_external_ids": []string{ext("data-catalogue")},
			"tool_catalogue_external_ids": []string{ext("tool-catalogue")},
		}},
		{"apps", ext("client"), "apps", map[string]interface{}{
			"name": "Rebuild ENT Client" + suffix, "description": "managed", "user_id": owner, "is_active": true,
			"llm_external_ids": []string{ext("openai")}, "tool_external_ids": []string{ext("items")},
			"datasource_external_ids": []string{ext("docs")},
		}},
		{"model-prices", ext("gpt-4o"), "model_prices", map[string]interface{}{
			"model_name": "gpt-4o" + suffix, "vendor": "openai", "cpt": 0.002, "cpit": 0.001, "currency": "USD",
		}},
	}
}

// rebuildEntTopics are the system events of the manifest types (the
// catalogue types emit none).
var rebuildEntTopics = []string{
	services.TopicSecretCreated, services.TopicSecretUpdated, services.TopicSecretDeleted,
	services.TopicFilterCreated, services.TopicFilterUpdated, services.TopicFilterDeleted,
	services.TopicLLMCreated, services.TopicLLMUpdated, services.TopicLLMDeleted,
	services.TopicToolCreated, services.TopicToolUpdated, services.TopicToolDeleted,
	services.TopicDatasourceCreated, services.TopicDatasourceUpdated, services.TopicDatasourceDeleted,
	services.TopicGroupCreated, services.TopicGroupUpdated, services.TopicGroupDeleted,
	services.TopicAppCreated, services.TopicAppUpdated, services.TopicAppDeleted,
	services.TopicModelPriceCreated, services.TopicModelPriceUpdated, services.TopicModelPriceDeleted,
	services.TopicEmbedderCreated, services.TopicEmbedderUpdated, services.TopicEmbedderDeleted,
	services.TopicGovernedMetadataUpdated, services.TopicGovernedMetadataDeleted,
}

func TestRebuildFromManifestsByExternalID_Postgres(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "rebuild-test-key")
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		// A real administrator's requests: a $SECRET/ reference needs
		// secrets:read, which only an authenticated caller holds.
		service := apitest.SetupTestService(db)
		cfg := apitest.SetupTestAuthConfig(db, service)
		cfg.TestMode = false
		authService := apitest.SetupTestAuthService(db, service)
		authService.Config.TestMode = false
		api := NewAPI(service, true, authService, cfg, nil, emptyFile, nil)
		admin := models.NewUser()
		admin.Email, admin.Name, admin.Password, admin.IsAdmin, admin.EmailVerified = "rebuild-ent-admin@tyk.io", "Admin", "hash", true, true
		require.NoError(t, admin.Create(db))
		do := func(method, path string, body interface{}) (int, map[string]interface{}, string) {
			w := apitest.PerformAuthRequest(api.router, method, path, body, admin.APIKey)
			var doc map[string]interface{}
			_ = json.Unmarshal(w.Body.Bytes(), &doc)
			return w.Code, doc, w.Body.String()
		}
		attr := func(doc map[string]interface{}, name string) interface{} {
			d, _ := doc["data"].(map[string]interface{})
			a, _ := d["attributes"].(map[string]interface{})
			return a[name]
		}
		docID := func(doc map[string]interface{}) interface{} {
			d, _ := doc["data"].(map[string]interface{})
			return d["id"]
		}

		bus := eventbridge.NewBus()
		api.service.SystemEvents = services.NewSystemEventEmitter(bus, "control")
		var evMu sync.Mutex
		events := 0
		for _, topic := range rebuildEntTopics {
			bus.Subscribe(topic, func(eventbridge.Event) {
				evMu.Lock()
				events++
				evMu.Unlock()
			})
		}
		eventCount := func() int {
			time.Sleep(100 * time.Millisecond) // the bus delivers asynchronously
			evMu.Lock()
			defer evMu.Unlock()
			return events
		}

		manifests := rebuildEntManifests("", admin.ID)
		applyAll := func(want int) map[string]map[string]interface{} {
			t.Helper()
			out := map[string]map[string]interface{}{}
			for _, m := range manifests {
				code, doc, raw := do(http.MethodPut, m.path(), m.body())
				require.Equal(t, want, code, "PUT %s: %s", m.path(), raw)
				assert.Equal(t, m.externalID, attr(doc, "external_id"), m.path())
				out[m.externalID] = doc
			}
			return out
		}
		// The references resolved: the stored links name the objects the
		// manifests' external_ids name.
		idOf := func(table, extID string) uint {
			var id uint
			require.NoError(t, db.Table(table).Where("external_id = ? AND deleted_at IS NULL", extID).Pluck("id", &id).Error)
			require.NotZero(t, id, "%s %s", table, extID)
			return id
		}
		linked := func(table, owner, member string, ownerID uint) []uint {
			var ids []uint
			require.NoError(t, db.Table(table).Where(owner+" = ?", ownerID).Pluck(member, &ids).Error)
			return ids
		}
		checkLinks := func() {
			t.Helper()
			ext := func(s string) string { return "rebuild/" + s }
			filter := idOf("filters", ext("secrets-guard"))
			llm, tool, ds := idOf("llms", ext("openai")), idOf("tools", ext("items")), idOf("datasources", ext("docs"))
			cat, dcat, tcat := idOf("catalogues", ext("llm-catalogue")), idOf("data_catalogues", ext("data-catalogue")), idOf("tool_catalogues", ext("tool-catalogue"))
			group, app := idOf("groups", ext("team")), idOf("apps", ext("client"))
			assert.Equal(t, []uint{filter}, linked("llm_filters", "llm_id", "filter_id", llm))
			assert.Equal(t, []uint{filter}, linked("tool_filters", "tool_id", "filter_id", tool))
			assert.Equal(t, []uint{llm}, linked("catalogue_llms", "catalogue_id", "llm_id", cat))
			assert.Equal(t, []uint{ds}, linked("data_catalogue_data_sources", "data_catalogue_id", "datasource_id", dcat))
			assert.Equal(t, []uint{tool}, linked("tool_catalogue_tools", "tool_catalogue_id", "tool_id", tcat))
			assert.Equal(t, []uint{cat}, linked("group_catalogues", "group_id", "catalogue_id", group))
			assert.Equal(t, []uint{dcat}, linked("group_datacatalogues", "group_id", "data_catalogue_id", group))
			assert.Equal(t, []uint{tcat}, linked("group_toolcatalogues", "group_id", "tool_catalogue_id", group))
			assert.Equal(t, []uint{llm}, linked("app_llms", "app_id", "llm_id", app))
			assert.Equal(t, []uint{tool}, linked("app_tools", "app_id", "tool_id", app))
			assert.Equal(t, []uint{ds}, linked("app_datasources", "app_id", "datasource_id", app))
		}

		// 1. Apply everything to an empty database.
		first := applyAll(http.StatusCreated)
		checkLinks()

		// 3. Delete everything by external_id, in reverse order; again: 204.
		for i := len(manifests) - 1; i >= 0; i-- {
			for j := 0; j < 2; j++ {
				code, _, raw := do(http.MethodDelete, manifests[i].path(), nil)
				require.Equal(t, http.StatusNoContent, code, "DELETE %s: %s", manifests[i].path(), raw)
			}
			code, _, _ := do(http.MethodGet, manifests[i].path(), nil)
			assert.Equal(t, http.StatusNotFound, code, manifests[i].path())
		}

		// 4. Re-apply the same manifests: new objects, no unique-constraint
		// error from the soft-deleted ones (D2), the references resolved to
		// the new objects.
		second := applyAll(http.StatusCreated)
		for _, m := range manifests {
			assert.NotEqual(t, docID(first[m.externalID]), docID(second[m.externalID]), "%s is a new object", m.externalID)
		}
		checkLinks()

		// 6. Three more applies change nothing: 200 with the same
		// resource_version, no event, no cluster event.
		evBefore := eventCount()
		require.Positive(t, evBefore, "the watch sees the applies' events")
		clusterBefore := pgtest.ClusterEvents(t, db, "%")
		for i := 0; i < 3; i++ {
			again := applyAll(http.StatusOK)
			for _, m := range manifests {
				assert.Equal(t, attr(second[m.externalID], "resource_version"), attr(again[m.externalID], "resource_version"),
					"apply %d of %s is a no-op", i+1, m.externalID)
			}
		}
		assert.Equal(t, evBefore, eventCount(), "no-op applies emit no event")
		assert.Equal(t, clusterBefore, pgtest.ClusterEvents(t, db, "%"), "no-op applies write no cluster event")
		checkLinks()

		// 7. Postgres: 10 concurrent applies of each manifest of a second set
		// leave exactly one live row per external_id.
		if e != pgtest.Postgres {
			return
		}
		const n = 10
		pgtest.WarmPool(t, db, 2*n)
		for _, m := range rebuildEntManifests("-concurrent", admin.ID) {
			codes := make([]int, n)
			pgtest.Concurrently(n, func(i int) error {
				codes[i] = apitest.PerformAuthRequest(api.router, http.MethodPut, m.path(), m.body(), admin.APIKey).Code
				return nil
			})
			created := 0
			for i, code := range codes {
				assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "%s apply %d", m.externalID, i)
				if code == http.StatusCreated {
					created++
				}
			}
			assert.Equal(t, 1, created, fmt.Sprintf("%s: one apply creates it", m.externalID))
			assert.Equal(t, int64(1), pgtest.LiveRows(t, db, m.table, m.externalID, true), m.externalID)
		}
	})
}
