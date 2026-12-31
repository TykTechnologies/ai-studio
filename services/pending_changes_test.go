package services_test

import (
	"fmt"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Pending-changes preview: created / updated / deleted since the last push,
// global objects visible from every namespace, and no reference point
// before the first push. Timestamps are written explicitly so the test
// does not depend on wall-clock ordering.

func setTimes(t *testing.T, db *gorm.DB, model interface{}, id uint, created, updated time.Time) {
	t.Helper()
	require.NoError(t, db.Model(model).Where("id = ?", id).
		Updates(map[string]interface{}{"created_at": created, "updated_at": updated}).Error)
}

// pendingChangesTestDB is a test database without the sign-in clients
// Studio seeds (models.EnsureSignInClients), so the listings hold only what
// a test writes.
func pendingChangesTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := apitest.SetupTestDB(t)
	require.NoError(t, db.Unscoped().Where("agent_type <> ''").Delete(&models.OAuthClient{}).Error)
	return db
}

func changeKeys(pc *services.PendingChanges) map[string]string {
	out := map[string]string{}
	for _, c := range pc.Changes {
		out[c.Type+":"+c.Name] = c.Change
	}
	return out
}

func TestPendingChanges(t *testing.T) {
	db := pendingChangesTestDB(t)
	svc := services.NewSyncStatusService(db)

	push := time.Now().Add(-time.Hour)
	before := push.Add(-time.Hour)
	after := push.Add(10 * time.Minute)

	// Namespaced objects in "edge-1", one in another namespace, one global.
	untouched := &models.LLM{Name: "Untouched", Namespace: "edge-1"}
	updated := &models.LLM{Name: "Updated", Namespace: "edge-1"}
	created := &models.Filter{Name: "Created", Namespace: "edge-1"}
	deleted := &models.Tool{Name: "Deleted", Namespace: "edge-1"}
	elsewhere := &models.Filter{Name: "Elsewhere", Namespace: "edge-2"}
	global := &models.Datasource{Name: "Global"}
	price := &models.ModelPrice{ModelName: "gpt-x", Vendor: "openai"}
	// An App reaches edges without a push: it is never listed.
	app := &models.App{Name: "New App", Namespace: "edge-1"}
	for _, m := range []interface{}{app, untouched, updated, created, deleted, elsewhere, global, price} {
		require.NoError(t, db.Create(m).Error)
	}
	setTimes(t, db, &models.LLM{}, untouched.ID, before, before)
	setTimes(t, db, &models.LLM{}, updated.ID, before, after)
	setTimes(t, db, &models.Filter{}, created.ID, after, after)
	setTimes(t, db, &models.Tool{}, deleted.ID, before, before)
	setTimes(t, db, &models.Filter{}, elsewhere.ID, after, after)
	setTimes(t, db, &models.Datasource{}, global.ID, after, after)
	setTimes(t, db, &models.ModelPrice{}, price.ID, before, before)
	require.NoError(t, db.Delete(deleted).Error)

	t.Run("no push yet: everything alive counts as created", func(t *testing.T) {
		pc, err := svc.GetPendingChanges("edge-1")
		require.NoError(t, err)
		assert.Nil(t, pc.Since)
		assert.Nil(t, pc.LastPushAt)
		assert.Equal(t, "edge-1", pc.Namespace)
		keys := changeKeys(pc)
		assert.Equal(t, map[string]string{
			"llm:Untouched":            services.PendingChangeCreated,
			"llm:Updated":              services.PendingChangeCreated,
			"filter:Created":           services.PendingChangeCreated,
			"datasource:Global":        services.PendingChangeCreated,
			"model_price:openai/gpt-x": services.PendingChangeCreated,
		}, keys, "deleted rows and other namespaces are absent")
		assert.Equal(t, len(keys), pc.Total)
	})

	require.NoError(t, models.MarkNamespacePushed(db, "edge-1", push))

	t.Run("since last push", func(t *testing.T) {
		pc, err := svc.GetPendingChanges("edge-1")
		require.NoError(t, err)
		require.NotNil(t, pc.Since)
		assert.WithinDuration(t, push, *pc.Since, time.Second)
		require.NotNil(t, pc.LastPushAt)
		assert.Equal(t, map[string]string{
			"llm:Updated":       services.PendingChangeUpdated,
			"filter:Created":    services.PendingChangeCreated,
			"tool:Deleted":      services.PendingChangeDeleted,
			"datasource:Global": services.PendingChangeCreated,
		}, changeKeys(pc))
		assert.Equal(t, 4, pc.Total)
		// Newest first.
		for i := 1; i < len(pc.Changes); i++ {
			assert.False(t, pc.Changes[i].At.After(pc.Changes[i-1].At), "ordered by at desc")
		}
		var del services.PendingChange
		for _, c := range pc.Changes {
			if c.Type == "tool" {
				del = c
			}
		}
		assert.Equal(t, deleted.ID, del.ID)
		assert.True(t, del.At.After(push))
	})

	t.Run("global namespace sees only global objects", func(t *testing.T) {
		require.NoError(t, models.MarkNamespacePushed(db, "", push))
		pc, err := svc.GetPendingChanges("global")
		require.NoError(t, err)
		assert.Equal(t, models.DefaultNamespace, pc.Namespace, "one canonical spelling on the wire")
		assert.Equal(t, map[string]string{"datasource:Global": services.PendingChangeCreated}, changeKeys(pc))
	})

	t.Run("a fresh push empties the list", func(t *testing.T) {
		require.NoError(t, models.MarkNamespacePushed(db, "edge-1", time.Now()))
		pc, err := svc.GetPendingChanges("edge-1")
		require.NoError(t, err)
		assert.Equal(t, 0, pc.Total)
		assert.Equal(t, []services.PendingChange{}, pc.Changes, "[] not null")
	})
}

// Semantic Routers ship in the snapshot, so a change to one is a pending
// change like any other router's.
func TestPendingChanges_SemanticRouters(t *testing.T) {
	db := pendingChangesTestDB(t)
	svc := services.NewSyncStatusService(db)

	push := time.Now().Add(-time.Hour)
	before := push.Add(-time.Hour)
	after := push.Add(10 * time.Minute)

	untouched := &models.SemanticRouter{Name: "Untouched", Slug: "untouched", Namespace: "edge-1"}
	edited := &models.SemanticRouter{Name: "Edited", Slug: "edited", Namespace: "edge-1"}
	global := &models.SemanticRouter{Name: "Global", Slug: "global-router"}
	elsewhere := &models.SemanticRouter{Name: "Elsewhere", Slug: "elsewhere", Namespace: "edge-2"}
	for _, m := range []*models.SemanticRouter{untouched, edited, global, elsewhere} {
		require.NoError(t, db.Create(m).Error)
	}
	setTimes(t, db, &models.SemanticRouter{}, untouched.ID, before, before)
	setTimes(t, db, &models.SemanticRouter{}, edited.ID, before, after)
	setTimes(t, db, &models.SemanticRouter{}, global.ID, after, after)
	setTimes(t, db, &models.SemanticRouter{}, elsewhere.ID, after, after)
	require.NoError(t, models.MarkNamespacePushed(db, "edge-1", push))

	pc, err := svc.GetPendingChanges("edge-1")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"semantic_router:Edited": services.PendingChangeUpdated,
		"semantic_router:Global": services.PendingChangeCreated,
	}, changeKeys(pc))
}

// Embedders reach edges flattened into the datasources that use them, so an
// embedder edit is a pending change for every namespace (they are global).
func TestPendingChanges_Embedders(t *testing.T) {
	db := pendingChangesTestDB(t)
	svc := services.NewSyncStatusService(db)

	push := time.Now().Add(-time.Hour)
	before := push.Add(-time.Hour)
	after := push.Add(10 * time.Minute)

	untouched := &models.Embedder{Name: "Untouched", Vendor: models.OPENAI, ModelName: "m"}
	edited := &models.Embedder{Name: "Rotated", Vendor: models.OPENAI, ModelName: "m"}
	for _, m := range []*models.Embedder{untouched, edited} {
		require.NoError(t, db.Create(m).Error)
	}
	setTimes(t, db, &models.Embedder{}, untouched.ID, before, before)
	setTimes(t, db, &models.Embedder{}, edited.ID, before, after)
	require.NoError(t, models.MarkNamespacePushed(db, "edge-1", push))

	pc, err := svc.GetPendingChanges("edge-1")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"embedder:Rotated": services.PendingChangeUpdated}, changeKeys(pc))
}

func TestMarkNamespacePushed_UpdatesOrCreatesRow(t *testing.T) {
	db := pendingChangesTestDB(t)
	now := time.Now()

	// Existing row keeps its checksum and gains the stamp.
	existing := &models.NamespaceSyncStatus{Namespace: "ns", ExpectedChecksum: "abc", ConfigVersion: "1", LastConfigChange: now}
	require.NoError(t, existing.Upsert(db))
	require.NoError(t, models.MarkNamespacePushed(db, "ns", now))
	var row models.NamespaceSyncStatus
	require.NoError(t, row.GetByNamespace(db, "ns"))
	assert.Equal(t, "abc", row.ExpectedChecksum)
	require.NotNil(t, row.LastPushAt)
	assert.WithinDuration(t, now, *row.LastPushAt, time.Second)

	// The snapshot upsert does not clear the stamp.
	existing.ExpectedChecksum = "def"
	require.NoError(t, existing.Upsert(db))
	require.NoError(t, row.GetByNamespace(db, "ns"))
	assert.Equal(t, "def", row.ExpectedChecksum)
	assert.NotNil(t, row.LastPushAt)

	// No row yet: one is created.
	require.NoError(t, models.MarkNamespacePushed(db, "new-ns", now))
	var created models.NamespaceSyncStatus
	require.NoError(t, created.GetByNamespace(db, "new-ns"))
	require.NotNil(t, created.LastPushAt)

	// And the sync summary carries it.
	summary, err := services.NewSyncStatusService(db).GetNamespaceSyncSummary()
	require.NoError(t, err)
	for _, s := range summary {
		assert.NotNil(t, s.LastPushAt, s.Namespace)
	}
}

func TestReload_StampsLastPush(t *testing.T) {
	db := pendingChangesTestDB(t)
	edgeService := services.NewEdgeService(db)
	nsService := services.NewNamespaceService(db, edgeService)
	nsService.SetPushes(pushes.New(db, "test-node", nil, pushes.Options{}))

	edge := &models.EdgeInstance{EdgeID: "edge-a", Namespace: "default", Status: models.EdgeStatusConnected}
	require.NoError(t, db.Create(edge).Error)

	_, err := nsService.TriggerNamespaceReload("nowhere", "admin@test")
	assert.Error(t, err, "no edges, no push")
	var row models.NamespaceSyncStatus
	assert.ErrorIs(t, row.GetByNamespace(db, "nowhere"), gorm.ErrRecordNotFound)

	_, err = nsService.TriggerNamespaceReload("default", "admin@test")
	require.NoError(t, err)
	var afterNamespace models.NamespaceSyncStatus
	require.NoError(t, afterNamespace.GetByNamespace(db, "default"))
	require.NotNil(t, afterNamespace.LastPushAt)
	first := *afterNamespace.LastPushAt

	time.Sleep(5 * time.Millisecond)
	_, err = nsService.TriggerEdgeReload("edge-a", "admin@test")
	require.NoError(t, err)
	var afterEdge models.NamespaceSyncStatus
	require.NoError(t, afterEdge.GetByNamespace(db, "default"))
	assert.True(t, afterEdge.LastPushAt.After(first), "a single-edge reload also counts as a push")

	// The stamp is taken before the push is issued, never after it: Push
	// starts delivery before it returns, so a later stamp could hide a
	// change made after an edge fetched its snapshot (midsommar-clean-uise.136).
	var op models.PushOperation
	require.NoError(t, db.Order("created_at DESC").First(&op).Error)
	assert.False(t, afterEdge.LastPushAt.After(op.CreatedAt), "stamped %v, push recorded %v", *afterEdge.LastPushAt, op.CreatedAt)
}

func TestEnsurePendingChangeIndexes_IsIdempotent(t *testing.T) {
	db := pendingChangesTestDB(t)
	require.NoError(t, services.EnsurePendingChangeIndexes(db))
	require.NoError(t, services.EnsurePendingChangeIndexes(db), "second run is a no-op")
	assert.True(t, db.Migrator().HasIndex(&models.LLM{}, "idx_llms_ns_updated_at"), "namespaced tables index (namespace, updated_at)")
	assert.True(t, db.Migrator().HasIndex(&models.ModelPrice{}, "idx_model_prices_updated_at"), "global tables index updated_at alone")
	assert.True(t, db.Migrator().HasIndex(&models.App{}, "idx_apps_ns_guardrail_capability_changed_at"), "a property's changes are listed by their own time")
}

// A table with more changes than the cap returns the newest ones and still
// reports the true total, without loading every row.
func TestPendingChanges_CapsPerSourceAndKeepsTotal(t *testing.T) {
	db := pendingChangesTestDB(t)
	svc := services.NewSyncStatusService(db)

	push := time.Now().Add(-time.Hour)
	require.NoError(t, models.MarkNamespacePushed(db, "edge-1", push))

	const extra = 5
	for i := 0; i < 200+extra; i++ {
		llm := &models.LLM{Name: fmt.Sprintf("llm %d", i), Namespace: "edge-1"}
		require.NoError(t, db.Create(llm).Error)
		// Older ids changed earlier; the newest id is the newest change.
		at := push.Add(time.Duration(i+1) * time.Second)
		setTimes(t, db, &models.LLM{}, llm.ID, at, at)
	}
	// One deleted tool, newer than every LLM, must survive the cap.
	tool := &models.Tool{Name: "Gone", Namespace: "edge-1"}
	require.NoError(t, db.Create(tool).Error)
	setTimes(t, db, &models.Tool{}, tool.ID, push.Add(-time.Hour), push.Add(-time.Hour))
	require.NoError(t, db.Delete(tool).Error)

	pc, err := svc.GetPendingChanges("edge-1")
	require.NoError(t, err)
	assert.Equal(t, 200+extra+1, pc.Total)
	require.Len(t, pc.Changes, 200)
	assert.Equal(t, "tool", pc.Changes[0].Type, "the newest change leads")
	assert.Equal(t, services.PendingChangeDeleted, pc.Changes[0].Change)
	for i := 1; i < len(pc.Changes); i++ {
		assert.False(t, pc.Changes[i].At.After(pc.Changes[i-1].At), "ordered by at desc")
	}
	// The oldest `extra` LLM changes are the ones dropped.
	oldest := pc.Changes[len(pc.Changes)-1]
	assert.True(t, oldest.At.After(push.Add(extra*time.Second)), "the newest 199 LLM changes are kept")
}
