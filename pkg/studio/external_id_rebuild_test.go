//go:build !enterprise

package studio

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gosimple/slug"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	grpclib "google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/sqlitedsn"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	gormlogger "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// Rebuild from manifests (TAS-49 DoD-7, midsommar-clean-p8a.15), Community
// Edition half: a real Studio over HTTP, its AI gateway and its edge gRPC
// API. A manifest set cross-referenced only by external_id (Secret -> LLM
// with a $SECRET/ key -> Tool, Datasource -> App -> ModelPrice) is applied
// to an empty database, serves a proxied call, is deleted by external_id,
// re-applied (no unique-constraint error from the soft-deleted rows) and
// serves the call again with no manual ID edits. Three more applies change
// nothing: no event, no cluster event, the same edge configuration
// checksum. On Postgres, 10 concurrent applies of each manifest leave one
// row per external_id.
//
// Activating the App's credential (POST /credentials/:id/activate) after
// the App's apply is a deliberate approval step, not a workaround: the
// credential is server-owned and its activation stays a privileged call.
//
// The Enterprise-only types (Filters, the three catalogue types, Groups)
// are covered by TestRebuildFromManifestsByExternalID_Postgres in package
// api (-tags enterprise): an Enterprise Studio does not start without a
// license, which CI's Postgres job does not hold.

const (
	rebuildUpstreamKey = "sk-rebuild-upstream-key"
	rebuildModel       = "gpt-4o"
)

var rebuildOAS = base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"Items","version":"1"},` +
	`"servers":[{"url":"https://api.example.com"}],` +
	`"paths":{"/items":{"get":{"operationId":"listItems","responses":{"200":{"description":"OK"}}}}}}`))

// rebuildManifest is one object: its type's path and its PUT body.
type rebuildManifest struct {
	resource, externalID, table string
	attrs                       map[string]interface{}
}

func (m rebuildManifest) path() string {
	return "/" + m.resource + "/by-external-id/" + url.PathEscape(m.externalID)
}

func (m rebuildManifest) body() map[string]interface{} {
	return map[string]interface{}{"data": map[string]interface{}{"type": m.resource, "attributes": m.attrs}}
}

// rebuildManifests is the manifest set in apply order; suffix keeps the
// names and external_ids of one set apart from another's.
func rebuildManifests(suffix, upstream string, owner uint) []rebuildManifest {
	ext := func(s string) string { return "rebuild" + suffix + "/" + s }
	secretName := strings.ToUpper("REBUILD_UPSTREAM" + strings.ReplaceAll(suffix, "-", "_"))
	return []rebuildManifest{
		{"secrets", ext("upstream-key"), "secrets", map[string]interface{}{
			"var_name": secretName, "value": rebuildUpstreamKey,
		}},
		{"llms", ext("openai"), "llms", map[string]interface{}{
			"name": "Rebuild OpenAI" + suffix, "vendor": "openai", "api_key": "$SECRET/" + secretName,
			"api_endpoint": upstream + "/v1", "privacy_score": 100, "active": true,
			"default_model": rebuildModel, "allowed_models": []string{rebuildModel}, "allow_internal_host": true,
		}},
		{"tools", ext("items"), "tools", map[string]interface{}{
			"name": "Rebuild Items" + suffix, "description": "items", "tool_type": "REST", "oas_spec": rebuildOAS,
			"privacy_score": 10, "operations": []string{"listItems"}, "rest_access_enabled": true,
		}},
		{"datasources", ext("docs"), "datasources", map[string]interface{}{
			"name": "Rebuild Docs" + suffix, "short_description": "docs", "privacy_score": 10,
			"db_source_type": "pinecone", "db_conn_string": "https://vec.example", "db_conn_api_key": "vec-key", "db_name": "idx",
			"embed_vendor": "openai", "embed_url": "https://api.openai.com/v1", "embed_api_key": "embed-key",
			"embed_model": "text-embedding-3-small", "tags": []string{"docs"}, "active": true,
		}},
		{"apps", ext("client"), "apps", map[string]interface{}{
			"name": "Rebuild Client" + suffix, "description": "managed", "user_id": owner, "is_active": true,
			"llm_external_ids": []string{ext("openai")}, "tool_external_ids": []string{ext("items")},
			"datasource_external_ids": []string{ext("docs")},
		}},
		{"model-prices", ext("gpt-4o"), "model_prices", map[string]interface{}{
			"model_name": rebuildModel + suffix, "vendor": "openai", "cpt": 0.002, "cpit": 0.001, "currency": "USD",
		}},
	}
}

// rebuildClient drives the Studio's API over HTTP with an admin API key.
type rebuildClient struct {
	t    *testing.T
	base string
	key  string
}

type rebuildResp struct {
	status int
	raw    string
	body   map[string]interface{}
}

func (c rebuildClient) do(method, path string, body interface{}) rebuildResp {
	c.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		require.NoError(c.t, err)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, r)
	require.NoError(c.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.key)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(c.t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := rebuildResp{status: resp.StatusCode, raw: string(raw)}
	_ = json.Unmarshal(raw, &out.body)
	return out
}

func (r rebuildResp) attr(name string) interface{} {
	d, _ := r.body["data"].(map[string]interface{})
	a, _ := d["attributes"].(map[string]interface{})
	return a[name]
}

// rebuildTopics are the system events of the manifest types.
var rebuildTopics = []string{
	services.TopicSecretCreated, services.TopicSecretUpdated, services.TopicSecretDeleted,
	services.TopicLLMCreated, services.TopicLLMUpdated, services.TopicLLMDeleted,
	services.TopicToolCreated, services.TopicToolUpdated, services.TopicToolDeleted,
	services.TopicDatasourceCreated, services.TopicDatasourceUpdated, services.TopicDatasourceDeleted,
	services.TopicAppCreated, services.TopicAppUpdated, services.TopicAppDeleted,
	services.TopicModelPriceCreated, services.TopicModelPriceUpdated, services.TopicModelPriceDeleted,
	services.TopicEmbedderCreated, services.TopicEmbedderUpdated, services.TopicEmbedderDeleted,
}

func TestExternalIDRebuildFromManifests_Postgres(t *testing.T) {
	forEachStudioDatabase(t, func(t *testing.T, opts Options) {
		if opts.DB.Dialector.Name() == "sqlite" {
			// Open SQLite as Studio does (sqlitedsn.Normalize: WAL,
			// _txlock=immediate). With the test helper's bare _busy_timeout
			// DSN, a background writer committing between an apply's read
			// and its write fails the apply with "database is locked".
			tuned, _ := sqlitedsn.Normalize(opts.Config.DatabaseURL)
			tunedDB, err := gorm.Open(sqlite.Open(tuned), &gorm.Config{Logger: gormlogger.Default.LogMode(gormlogger.Silent)})
			require.NoError(t, err)
			t.Cleanup(func() {
				if sqlDB, err := tunedDB.DB(); err == nil {
					sqlDB.Close()
				}
			})
			opts.DB = tunedDB
		}
		db := opts.DB
		// slowPriceReads delays every model price read while set, so the
		// analysis of step 2's call reads the price late, as on a loaded CI
		// runner. Without settle, its unpriced row then lands after step 3's
		// delete. Registered before Studio starts: its workers read the
		// callbacks.
		var slowPriceReads atomic.Bool
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:slow-price-reads", func(tx *gorm.DB) {
			if slowPriceReads.Load() && tx.Statement.Schema != nil && tx.Statement.Schema.Table == "model_prices" {
				time.Sleep(300 * time.Millisecond)
			}
		}))
		opts.Config.GatewayMode = "control"
		opts.Config.MicrogatewayEncryptionKey = "0123456789abcdef0123456789abcdef"
		opts.Config.GRPCAuthToken = cpTestAuthToken
		opts.Config.GRPCTLSEnabled = false
		s, err := New(opts)
		require.NoError(t, err)
		t.Cleanup(func() { stopStudio(t, s) })
		api := httptest.NewServer(s.HTTPHandler())
		t.Cleanup(api.Close)
		// The gateway analyzes each response (analytics, pricing) after the
		// handler wrote it. The analysis looks up the model's price and, for a
		// model without one, creates an unpriced row. One that lands after
		// step 3's delete makes step 4's apply of the price a 409 (Apply never
		// adopts an unpriced row; midsommar-clean-1see). inflight counts the
		// gateway's handlers, which start their analysis before returning, so
		// settle can wait for both.
		var inflight sync.WaitGroup
		proxyHandler := s.ProxyHandler()
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			inflight.Add(1)
			defer inflight.Done()
			proxyHandler.ServeHTTP(w, r)
		}))
		t.Cleanup(gateway.Close)
		settle := func() {
			t.Helper()
			inflight.Wait()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			require.NoError(t, s.proxy.WaitForAnalytics(ctx), "the gateway's analysis of the call")
		}

		// The edge API: the configuration checksum an edge is compared with.
		lis, err := listenLocal()
		require.NoError(t, err)
		go func() { _ = s.StartGRPC(lis) }()
		conn, err := grpclib.NewClient(lis.Addr().String(), grpclib.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		t.Cleanup(func() { conn.Close() })
		edge := pb.NewConfigurationSyncServiceClient(conn)
		checksum := func() string {
			t.Helper()
			var snap *pb.ConfigurationSnapshot
			require.Eventually(t, func() bool {
				var err error
				snap, err = edge.GetFullConfiguration(edgeContext(context.Background()), &pb.ConfigurationRequest{})
				return err == nil
			}, 10*time.Second, 50*time.Millisecond)
			require.NotEmpty(t, snap.Checksum)
			return snap.Checksum
		}

		// The upstream records the key the gateway sends it.
		var upMu sync.Mutex
		var upstreamAuth []string
		mock := mockllm.NewServer(mockllm.Profile{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			upMu.Lock()
			upstreamAuth = append(upstreamAuth, r.Header.Get("Authorization"))
			upMu.Unlock()
			mock.ServeHTTP(w, r)
		}))
		t.Cleanup(upstream.Close)

		admin := models.NewUser()
		admin.Email, admin.Name, admin.IsAdmin, admin.EmailVerified = "rebuild-probe@example.com", "Rebuild probe", true, true
		require.NoError(t, admin.Create(db))
		c := rebuildClient{t: t, base: api.URL + "/api/v1", key: admin.APIKey}

		var evMu sync.Mutex
		events := map[string]int{}
		for _, topic := range rebuildTopics {
			s.service.EventBus.Subscribe(topic, func(e eventbridge.Event) {
				evMu.Lock()
				events[e.Topic]++
				evMu.Unlock()
			})
		}
		eventCount := func() int {
			time.Sleep(100 * time.Millisecond) // the bus delivers asynchronously
			evMu.Lock()
			defer evMu.Unlock()
			n := 0
			for _, v := range events {
				n += v
			}
			return n
		}

		manifests := rebuildManifests("", upstream.URL, admin.ID)
		var appManifest rebuildManifest
		for _, m := range manifests {
			if m.resource == "apps" {
				appManifest = m
			}
		}

		// applyAll applies every manifest in order and returns the answers.
		applyAll := func(want int) map[string]rebuildResp {
			t.Helper()
			out := map[string]rebuildResp{}
			for _, m := range manifests {
				r := c.do(http.MethodPut, m.path(), m.body())
				require.Equal(t, want, r.status, "PUT %s: %s", m.path(), r.raw)
				assert.Equal(t, m.externalID, r.attr("external_id"), m.path())
				out[m.externalID] = r
			}
			return out
		}
		// approve activates the applied App's credential (the documented
		// post-apply approval step) and returns its key, found by the App's
		// external_id only.
		approve := func() string {
			t.Helper()
			app := c.do(http.MethodGet, appManifest.path(), nil)
			require.Equal(t, http.StatusOK, app.status, app.raw)
			credID := fmt.Sprint(app.attr("credential_id"))
			act := c.do(http.MethodPost, "/credentials/"+credID+"/activate", nil)
			require.Equal(t, http.StatusOK, act.status, act.raw)
			cred := c.do(http.MethodGet, "/credentials/"+credID, nil)
			require.Equal(t, http.StatusOK, cred.status, cred.raw)
			key, _ := cred.attr("secret").(string)
			require.NotEmpty(t, key)
			return key
		}
		// call makes a chat completion through the gateway with an App key.
		call := func(key string) (int, string) {
			t.Helper()
			llm := c.do(http.MethodGet, manifests[1].path(), nil)
			require.Equal(t, http.StatusOK, llm.status, llm.raw)
			// The gateway path takes the slug of the LLM's name, read by
			// external_id.
			name, _ := llm.attr("name").(string)
			require.NotEmpty(t, name)
			req, err := http.NewRequest(http.MethodPost, gateway.URL+"/llm/rest/"+slug.Make(name)+"/v1/chat/completions",
				strings.NewReader(`{"model":"`+rebuildModel+`","messages":[{"role":"user","content":"hi"}]}`))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+key)
			var code int
			var body string
			// The gateway picks up the applied LLM and App asynchronously.
			require.Eventually(t, func() bool {
				resp, err := http.DefaultClient.Do(req.Clone(context.Background()))
				if err != nil {
					return false
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				req.Body = io.NopCloser(strings.NewReader(`{"model":"` + rebuildModel + `","messages":[{"role":"user","content":"hi"}]}`))
				code, body = resp.StatusCode, string(b)
				return code == http.StatusOK
			}, 10*time.Second, 100*time.Millisecond, "proxied call")
			settle()
			return code, body
		}
		upstreamSawKey := func() bool {
			upMu.Lock()
			defer upMu.Unlock()
			return len(upstreamAuth) > 0 && upstreamAuth[len(upstreamAuth)-1] == "Bearer "+rebuildUpstreamKey
		}

		// 1. Apply everything to an empty database.
		first := applyAll(http.StatusCreated)
		// 2. A proxied call through the App; the upstream gets the Secret's
		// value, resolved from the LLM's $SECRET/ reference.
		key1 := approve()
		slowPriceReads.Store(true)
		code, out := call(key1)
		slowPriceReads.Store(false)
		require.Equal(t, http.StatusOK, code, out)
		assert.True(t, upstreamSawKey(), "the upstream gets the Secret's value")

		// 3. Delete everything by external_id, in reverse order; again: 204.
		for i := len(manifests) - 1; i >= 0; i-- {
			for j := 0; j < 2; j++ {
				r := c.do(http.MethodDelete, manifests[i].path(), nil)
				require.Equal(t, http.StatusNoContent, r.status, "DELETE %s: %s", manifests[i].path(), r.raw)
			}
			assert.Equal(t, http.StatusNotFound, c.do(http.MethodGet, manifests[i].path(), nil).status)
		}

		// 4. Re-apply the same manifests: new objects, no unique-constraint
		// error from the soft-deleted ones (D2).
		second := applyAll(http.StatusCreated)
		for _, m := range manifests {
			assert.NotEqual(t, first[m.externalID].body["data"].(map[string]interface{})["id"],
				second[m.externalID].body["data"].(map[string]interface{})["id"], "%s is a new object", m.externalID)
		}

		// 5. The call again, with the re-applied App's key.
		key2 := approve()
		assert.NotEqual(t, key1, key2, "a new App, a new key")
		code, out = call(key2)
		require.Equal(t, http.StatusOK, code, out)
		assert.True(t, upstreamSawKey())

		// 6. Three more applies change nothing: 200 with the same
		// resource_version, no event, no cluster event, the same checksum.
		sum := checksum()
		evBefore := eventCount()
		// Every event of the writes so far is in the cluster log before it
		// is counted: the entitlement event is debounced
		// (services.TopicEntitlementsChanged) and the relay writes the log
		// in the background.
		flushEvents := func() {
			s.service.FlushEntitlementEvents()
			s.relay.Flush()
		}
		flushEvents()
		clusterBefore := pgtest.ClusterEvents(t, db, "%")
		require.Positive(t, evBefore, "the watch sees the applies' events")
		t.Logf("before the no-op applies: %d events, %d cluster events, checksum %s", evBefore, clusterBefore, sum)
		for i := 0; i < 3; i++ {
			again := applyAll(http.StatusOK)
			for _, m := range manifests {
				assert.Equal(t, second[m.externalID].attr("resource_version"), again[m.externalID].attr("resource_version"),
					"apply %d of %s is a no-op", i+1, m.externalID)
			}
		}
		assert.Equal(t, evBefore, eventCount(), "no-op applies emit no event")
		flushEvents()
		assert.Equal(t, clusterBefore, pgtest.ClusterEvents(t, db, "%"), "no-op applies write no cluster event")
		assert.Equal(t, sum, checksum(), "no-op applies leave the edge configuration checksum")

		// 7. Postgres: 10 concurrent applies of each manifest of a second set
		// leave exactly one live row per external_id.
		if db.Dialector.Name() != "postgres" {
			return
		}
		const n = 10
		pgtest.WarmPool(t, db, 2*n)
		for _, m := range rebuildManifests("-concurrent", upstream.URL, admin.ID) {
			codes := make([]int, n)
			pgtest.Concurrently(n, func(i int) error {
				codes[i] = c.do(http.MethodPut, m.path(), m.body()).status
				return nil
			})
			created := 0
			for i, code := range codes {
				assert.Contains(t, []int{http.StatusCreated, http.StatusOK}, code, "%s apply %d", m.externalID, i)
				if code == http.StatusCreated {
					created++
				}
			}
			assert.Equal(t, 1, created, "%s: one apply creates it", m.externalID)
			assert.Equal(t, int64(1), pgtest.LiveRows(t, db, m.table, m.externalID, true), m.externalID)
		}
	})
}

