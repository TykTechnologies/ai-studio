package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	midsommargrpc "github.com/TykTechnologies/midsommar/v2/grpc"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"google.golang.org/protobuf/encoding/protojson"
)

// The by-external-id routes of Apps (app_external_id_handlers.go), on
// SQLite and Postgres (the *_Postgres tests run in CI's external-ids-api
// Postgres suite).

const appByExt = "/api/v1/apps/by-external-id/"

var appExtSeq atomic.Int64

type appExtFixture struct {
	api    *API
	db     *gorm.DB
	userID uint
	mu     sync.Mutex
	events map[string]int
}

func newAppExtFixture(t *testing.T, db *gorm.DB) *appExtFixture {
	t.Helper()
	api := newExternalIDTestAPI(t, db)
	service := api.service
	f := &appExtFixture{api: api, db: db, events: map[string]int{}}
	bus := eventbridge.NewBus()
	service.SystemEvents = services.NewSystemEventEmitter(bus, "control")
	for _, topic := range []string{services.TopicAppCreated, services.TopicAppUpdated, services.TopicAppDeleted} {
		bus.Subscribe(topic, func(ev eventbridge.Event) {
			f.mu.Lock()
			f.events[ev.Topic]++
			f.mu.Unlock()
		})
	}
	user := models.NewUser()
	user.Email = fmt.Sprintf("owner-%d@example.com", appExtSeq.Add(1))
	user.Name = "Owner"
	user.Password = "hash"
	require.NoError(t, user.Create(db))
	f.userID = user.ID
	return f
}

func (f *appExtFixture) count(topic string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.events[topic]
}

func (f *appExtFixture) do(method, path string, body interface{}) *httptest.ResponseRecorder {
	return performRequest(f.api.router, method, path, body)
}

// refs creates an LLM, a tool and a datasource with external IDs.
func (f *appExtFixture) refs(t *testing.T) (llm, tool, ds string) {
	t.Helper()
	n := appExtSeq.Add(1)
	llm, tool, ds = fmt.Sprintf("llms/l-%d", n), fmt.Sprintf("tools/t-%d", n), fmt.Sprintf("datasources/d-%d", n)
	l := &models.LLM{Name: fmt.Sprintf("App ext LLM %d", n), Vendor: "openai", PrivacyScore: 100, Active: true}
	l.ExternalID = llm
	require.NoError(t, f.db.Create(l).Error)
	tl := &models.Tool{Name: fmt.Sprintf("App ext tool %d", n)}
	tl.ExternalID = tool
	require.NoError(t, f.db.Create(tl).Error)
	d := &models.Datasource{Name: fmt.Sprintf("App ext ds %d", n)}
	d.ExternalID = ds
	require.NoError(t, f.db.Create(d).Error)
	return
}

func (f *appExtFixture) body(name string, attrs map[string]interface{}) map[string]interface{} {
	a := map[string]interface{}{"name": name, "description": "managed", "user_id": f.userID}
	for k, v := range attrs {
		a[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "apps", "attributes": a}}
}

type appDoc struct {
	Data AppResponse `json:"data"`
}

func decodeApp(t *testing.T, w *httptest.ResponseRecorder) AppResponse {
	t.Helper()
	var d appDoc
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &d), w.Body.String())
	return d.Data
}

func (f *appExtFixture) liveApps(t *testing.T, extID string) int64 {
	var n int64
	require.NoError(t, f.db.Model(&models.App{}).Where("external_id = ?", extID).Count(&n).Error)
	return n
}

func sortedIDs(ids []uint) []uint {
	out := append([]uint(nil), ids...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Apply x3 is idempotent and never re-mints the credential; references by
// external_id resolve; an omitted relationship is reset; an explicit
// is_active false persists; DELETE then the same PUT creates a new App.
func TestAppByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		f := newAppExtFixture(t, db)
		llm, tool, ds := f.refs(t)
		extID := fmt.Sprintf("apps/team-a/%d", appExtSeq.Add(1))
		body := f.body("Managed app", map[string]interface{}{
			"llm_external_ids": []string{llm}, "tool_external_ids": []string{tool}, "datasource_external_ids": []string{ds},
			"managed_by": "tyk-operator", "metadata": map[string]interface{}{"team": "a"},
		})

		w := f.do(http.MethodPut, appByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		created := decodeApp(t, w)
		assert.Equal(t, extID, created.Attributes.ExternalID)
		assert.Equal(t, "tyk-operator", created.Attributes.ManagedBy)
		require.Len(t, created.Attributes.LLMIDs, 1)
		require.Len(t, created.Attributes.ToolIDs, 1)
		require.Len(t, created.Attributes.DatasourceIDs, 1)
		stored := &models.App{}
		require.NoError(t, db.Preload("Credential").First(stored, extTestID(t, created.ID)).Error)
		require.NotZero(t, stored.CredentialID)
		keyID, secretHash, updatedAt := stored.Credential.KeyID, stored.Credential.SecretHash, stored.UpdatedAt
		var credentials int64
		require.NoError(t, db.Model(&models.Credential{}).Count(&credentials).Error)

		for i := 0; i < 2; i++ {
			w = f.do(http.MethodPut, appByExt+extID, body)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, created.ID, decodeApp(t, w).ID)
		}
		assert.Equal(t, 1, f.count(services.TopicAppCreated))
		assert.Equal(t, 0, f.count(services.TopicAppUpdated), "no-op applies write nothing")
		again := &models.App{}
		require.NoError(t, db.Preload("Credential").First(again, stored.ID).Error)
		assert.Equal(t, keyID, again.Credential.KeyID, "same credential")
		assert.Equal(t, secretHash, again.Credential.SecretHash, "same secret")
		assert.Equal(t, updatedAt.UnixMicro(), again.UpdatedAt.UnixMicro(), "no write")
		var credentialsAfter int64
		require.NoError(t, db.Model(&models.Credential{}).Count(&credentialsAfter).Error)
		assert.Equal(t, credentials, credentialsAfter, "no new credential row")
		assert.Equal(t, int64(1), f.liveApps(t, extID))

		// Full replace: tools and datasources omitted are reset; an
		// explicit is_active false persists.
		replaced := f.body("Managed app", map[string]interface{}{"llm_external_ids": []string{llm}, "is_active": false})
		delete(replaced["data"].(map[string]interface{})["attributes"].(map[string]interface{}), "description")
		w = f.do(http.MethodPut, appByExt+extID, replaced)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		got := decodeApp(t, w)
		assert.Empty(t, got.Attributes.ToolIDs)
		assert.Empty(t, got.Attributes.DatasourceIDs)
		assert.False(t, got.Attributes.IsActive)
		assert.Empty(t, got.Attributes.Description)
		assert.Equal(t, "tyk-operator", got.Attributes.ManagedBy, "an omitted managed_by is kept")
		// The update emits as PATCH does (the update, and the publish
		// switch); the same body again is a no-op and emits nothing.
		updates := f.count(services.TopicAppUpdated)
		assert.NotZero(t, updates)
		w = f.do(http.MethodPut, appByExt+extID, replaced)
		require.Equal(t, http.StatusOK, w.Code)
		assert.False(t, decodeApp(t, w).Attributes.IsActive, "false stays false")
		assert.Equal(t, updates, f.count(services.TopicAppUpdated), "the second is a no-op")
		cred := &models.App{}
		require.NoError(t, db.Preload("Credential").First(cred, stored.ID).Error)
		assert.Equal(t, keyID, cred.Credential.KeyID, "an update keeps the credential")

		// GET, list filter.
		w = f.do(http.MethodGet, appByExt+extID, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, created.ID, decodeApp(t, w).ID)
		w = f.do(http.MethodGet, "/api/v1/apps?external_id="+extID, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var list struct{ Data []AppResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
		require.Len(t, list.Data, 1)

		// D2: DELETE then PUT of the same body: a new App, no unique error.
		w = f.do(http.MethodDelete, appByExt+extID, nil)
		require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
		assert.Equal(t, 1, f.count(services.TopicAppDeleted), "one deleted event")
		w = f.do(http.MethodDelete, appByExt+extID, nil)
		assert.Equal(t, http.StatusNoContent, w.Code)
		w = f.do(http.MethodPut, appByExt+extID, body)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		assert.NotEqual(t, created.ID, decodeApp(t, w).ID)
		assert.Equal(t, int64(1), f.liveApps(t, extID))
	})
}

// Unknown references are a 422 listing them, with no App written; both
// forms of one relationship are a 400.
func TestAppByExternalIDReferences_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		f := newAppExtFixture(t, db)
		llm, _, _ := f.refs(t)
		extID := fmt.Sprintf("apps/refs/%d", appExtSeq.Add(1))
		var before int64
		require.NoError(t, db.Model(&models.App{}).Count(&before).Error)

		w := f.do(http.MethodPut, appByExt+extID, f.body("Refs app", map[string]interface{}{
			"llm_external_ids": []string{llm, "llms/missing"}, "tool_external_ids": []string{"tools/missing"},
		}))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		meta := decodeExternalIDError(t, w).Errors[0].Meta
		assert.Equal(t, "llm", meta["kind"])
		assert.Equal(t, []interface{}{"llms/missing"}, meta["missing"])
		var after int64
		require.NoError(t, db.Model(&models.App{}).Count(&after).Error)
		assert.Equal(t, before, after, "no partial write")

		w = f.do(http.MethodPut, appByExt+extID, f.body("Refs app", map[string]interface{}{
			"llm_external_ids": []string{llm}, "llm_ids": []uint{1},
		}))
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	})
}

// Adoption: PATCH sets an external_id on an existing App once; a second,
// different one is a 409; a PUT then finds it.
func TestAppAdoptionByPatch(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	f := newAppExtFixture(t, db)
	w := f.do(http.MethodPost, "/api/v1/apps", f.body("Pre-existing", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	app := decodeApp(t, w)
	assert.Empty(t, app.Attributes.ExternalID)

	w = f.do(http.MethodPatch, "/api/v1/apps/"+app.ID, map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"external_id": "apps/adopted"}}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	adopted := decodeApp(t, w)
	assert.Equal(t, "apps/adopted", adopted.Attributes.ExternalID)
	assert.Equal(t, "Pre-existing", adopted.Attributes.Name, "a PATCH keeps the omitted attributes")

	w = f.do(http.MethodPatch, "/api/v1/apps/"+app.ID, map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"external_id": "apps/other"}}})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	w = f.do(http.MethodGet, appByExt+"apps/adopted", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, app.ID, decodeApp(t, w).ID)

	// POST with a taken external_id: 409 naming the App.
	w = f.do(http.MethodPost, "/api/v1/apps", f.body("Second", map[string]interface{}{"external_id": "apps/adopted"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, float64(extTestID(t, app.ID)), decodeExternalIDError(t, w).Errors[0].Meta["existing_id"])
}

// Budget and is_active are context-derived (design 4.4): an omitted one
// keeps the stored value, a sent one changes it. Team bindings sent in the
// body are part of the no-op compare. Unknown numeric references are a 422
// before anything is written. A no-op apply leaves the edge configuration
// snapshot, and its checksum, as it was.
func TestAppByExternalIDContextFields_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		f := newAppExtFixture(t, db)
		extID := fmt.Sprintf("apps/ctx/%d", appExtSeq.Add(1))
		limit := 25.0

		w := f.do(http.MethodPut, appByExt+extID, f.body("Ctx app", map[string]interface{}{"monthly_budget": limit}))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		require.NotNil(t, decodeApp(t, w).Attributes.MonthlyBudget)

		// Omitted: the limit is kept, and the apply is a no-op.
		updates := f.count(services.TopicAppUpdated)
		w = f.do(http.MethodPut, appByExt+extID, f.body("Ctx app", nil))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		got := decodeApp(t, w).Attributes.MonthlyBudget
		require.NotNil(t, got, "an omitted budget keeps the limit")
		assert.Equal(t, limit, *got)
		assert.Equal(t, updates, f.count(services.TopicAppUpdated), "no-op")

		// Sent: it changes.
		w = f.do(http.MethodPut, appByExt+extID, f.body("Ctx app", map[string]interface{}{"monthly_budget": 40.0}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, 40.0, *decodeApp(t, w).Attributes.MonthlyBudget)
		assert.Greater(t, f.count(services.TopicAppUpdated), updates)

		// A team sent in the body is compared: a change is applied, the
		// same again is a no-op.
		team := &models.Group{Name: fmt.Sprintf("Team %d", appExtSeq.Add(1))}
		require.NoError(t, db.Create(team).Error)
		updates = f.count(services.TopicAppUpdated)
		w = f.do(http.MethodPut, appByExt+extID, f.body("Ctx app", map[string]interface{}{"monthly_budget": 40.0, "team_id": team.ID}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotNil(t, decodeApp(t, w).Attributes.TeamID)
		assert.Equal(t, team.ID, *decodeApp(t, w).Attributes.TeamID)
		assert.Greater(t, f.count(services.TopicAppUpdated), updates, "a team change is not a no-op")
		updates = f.count(services.TopicAppUpdated)
		w = f.do(http.MethodPut, appByExt+extID, f.body("Ctx app", map[string]interface{}{"monthly_budget": 40.0, "team_id": team.ID}))
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, updates, f.count(services.TopicAppUpdated))

		// Unknown numeric references: 422, nothing written.
		other := fmt.Sprintf("apps/ctx-unknown/%d", appExtSeq.Add(1))
		w = f.do(http.MethodPut, appByExt+other, f.body("Unknown refs", map[string]interface{}{"llm_ids": []uint{999999}}))
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		assert.Equal(t, "llm", decodeExternalIDError(t, w).Errors[0].Meta["kind"])
		assert.Equal(t, int64(0), f.liveApps(t, other))

		// The edge snapshot is unchanged by no-op applies. Apps are left out
		// of the snapshot checksum (they also sync on demand,
		// grpc/snapshot_checksum.go), so the App's own entry is compared.
		server, err := midsommargrpc.NewControlServer(&midsommargrpc.Config{GRPCHost: "localhost", AuthToken: "ext-ids", EncryptionKey: "external-ids-test-key-32-chars!!"}, db)
		require.NoError(t, err)
		// NewControlServer starts the budget sync; Stop ends it, so it does not
		// log into a later test's capture.
		t.Cleanup(server.Stop)
		appID := extTestID(t, decodeApp(t, f.do(http.MethodGet, appByExt+extID, nil)).ID)
		entry := func() string {
			snap, err := server.GetFullConfiguration(midsommargrpc.EdgeContext(context.Background(), models.DefaultNamespace), &pb.ConfigurationRequest{})
			require.NoError(t, err)
			for _, app := range snap.Apps {
				if uint(app.Id) == appID {
					b, err := protojson.Marshal(app)
					require.NoError(t, err)
					return string(b)
				}
			}
			t.Fatalf("App %d is not in the edge snapshot", appID)
			return ""
		}
		body := f.body("Ctx app", map[string]interface{}{"monthly_budget": 40.0, "team_id": team.ID})
		before := entry()
		for i := 0; i < 2; i++ {
			require.Equal(t, http.StatusOK, f.do(http.MethodPut, appByExt+extID, body).Code)
			assert.Equal(t, before, entry(), "no-op apply %d", i+1)
		}
		require.Equal(t, http.StatusOK, f.do(http.MethodPut, appByExt+extID, f.body("Ctx app renamed", map[string]interface{}{"monthly_budget": 40.0, "team_id": team.ID})).Code)
		assert.NotEqual(t, before, entry(), "a real change does change it")
	})
}

// Community Edition route gate: a non-admin is refused all three.
func TestAppByExternalIDNonAdminDenied(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	w := apitest.PerformAuthRequest(api.router, http.MethodPost, "/api/v1/apps", map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"name": "CE gate", "user_id": admin.ID, "external_id": "apps/ce-gate"}}}, admin.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	for _, method := range []string{http.MethodPut, http.MethodGet, http.MethodDelete} {
		w := apitest.PerformAuthRequest(api.router, method, appByExt+"apps/ce-gate", map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"name": "CE gate"}}}, member.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", method, w.Body.String())
	}
}

// Unknown numeric references in POST and PATCH are a 422 naming them
// before anything is written, as in a PUT (midsommar-clean-p8a.73).
func TestAppNumericReferencesByExternalID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		f := newAppExtFixture(t, db)
		var apps, credentials int64
		count := func() (int64, int64) {
			require.NoError(t, db.Model(&models.App{}).Count(&apps).Error)
			require.NoError(t, db.Model(&models.Credential{}).Count(&credentials).Error)
			return apps, credentials
		}
		a0, c0 := count()
		for _, attr := range []string{"llm_ids", "tool_ids", "datasource_ids"} {
			w := f.do(http.MethodPost, "/api/v1/apps", f.body("Unknown "+attr, map[string]interface{}{attr: []uint{999999}, "external_id": fmt.Sprintf("apps/num-%d", appExtSeq.Add(1))}))
			require.Equal(t, http.StatusUnprocessableEntity, w.Code, "%s: %s", attr, w.Body.String())
			assert.Equal(t, []interface{}{"999999"}, decodeExternalIDError(t, w).Errors[0].Meta["missing"], attr)
		}
		a1, c1 := count()
		assert.Equal(t, a0, a1, "no App")
		assert.Equal(t, c0, c1, "no credential")

		w := f.do(http.MethodPost, "/api/v1/apps", f.body("Numeric", nil))
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		app := decodeApp(t, w)
		w = f.do(http.MethodPatch, "/api/v1/apps/"+app.ID, map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"tool_ids": []uint{999999}}}})
		require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
		assert.Equal(t, "tool", decodeExternalIDError(t, w).Errors[0].Meta["kind"])
	})
}

// POST and PATCH /apps do not resolve references by external_id: a body
// with llm/tool/datasource_external_ids is a 400 naming PUT
// by-external-id, and nothing is written (midsommar-clean-p8a.80).
func TestAppRefsByExternalIDRefusedOnPostAndPatch(t *testing.T) {
	db := apitest.SetupTestDB(t)
	f := newAppExtFixture(t, db)
	for _, attr := range []string{"llm_external_ids", "tool_external_ids", "datasource_external_ids"} {
		t.Run(attr, func(t *testing.T) {
			name := fmt.Sprintf("Refs refused %s %d", attr, appExtSeq.Add(1))
			w := f.do(http.MethodPost, "/api/v1/apps", f.body(name, map[string]interface{}{attr: []string{"x/missing"}}))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "PUT /apps/by-external-id/")
			var n int64
			require.NoError(t, db.Model(&models.App{}).Where("name = ?", name).Count(&n).Error)
			assert.Zero(t, n, "POST wrote nothing")

			w = f.do(http.MethodPost, "/api/v1/apps", f.body(name, nil))
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			id := decodeApp(t, w).ID
			w = f.do(http.MethodPatch, "/api/v1/apps/"+id, f.body(name+" renamed", map[string]interface{}{attr: []string{"x/missing"}}))
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.NoError(t, db.Model(&models.App{}).Where("name = ?", name).Count(&n).Error)
			assert.Equal(t, int64(1), n, "PATCH wrote nothing")
		})
	}
}
