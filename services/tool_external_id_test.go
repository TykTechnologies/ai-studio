package services_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Tools through Apply with their real adapter (ToolApplyAdapter).

var applyToolSpec = base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"T","version":"1"},` +
	`"servers":[{"url":"https://api.example.com"}],` +
	`"paths":{"/items":{"get":{"operationId":"listItems","responses":{"200":{"description":"OK"}}}}}}`))

func toolEvents(t *testing.T, svc *services.Service) func(topic string) []services.ObjectEventPayload {
	bus := eventbridge.NewBus()
	svc.SystemEvents = services.NewSystemEventEmitter(bus, "control")
	var mu sync.Mutex
	got := map[string][]services.ObjectEventPayload{}
	for _, topic := range []string{services.TopicToolCreated, services.TopicToolUpdated, services.TopicToolDeleted} {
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

// desiredTool is a create input with the switches on.
func desiredTool(name string, deps ...uint) *models.Tool {
	t := &models.Tool{
		Name: name, Description: "d", ToolType: models.ToolTypeREST, OASSpec: applyToolSpec,
		PrivacyScore: 10, AuthKey: "tool-key", AuthSchemaName: "bearer", Active: true,
		TracingContentModeMax: "", AllowInternalHost: false,
	}
	t.AddOperation("listItems")
	for _, id := range deps {
		t.Dependencies = append(t.Dependencies, &models.Tool{ID: id})
	}
	return t
}

func applyTool(t *testing.T, svc *services.Service, extID string, d *models.Tool) (services.ApplyResult[models.Tool], error) {
	t.Helper()
	return services.Apply(context.Background(), svc.DB, svc.ToolApplyAdapter(), extID, d,
		services.ApplyOptions[models.Tool]{ManagedBy: "tyk-operator"})
}

func liveTools(t *testing.T, db *gorm.DB, extID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.Tool{}).Where("external_id = ?", extID).Count(&n).Error)
	return n
}

func TestToolApply_IdempotentAndReplace_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		events := toolEvents(t, svc)
		filter := &models.Filter{Name: "tool filter " + string(e), Description: "d", Script: []byte("x")}
		require.NoError(t, db.Create(filter).Error)
		dep, err := applyTool(t, svc, uniqueExtID("tools/dep"), desiredTool("Apply Dep "+string(e)))
		require.NoError(t, err)

		extID := uniqueExtID("tools/idem")
		spec := func() *models.Tool {
			d := desiredTool("Apply Tool "+string(e), dep.Object.ID)
			d.Filters = []models.Filter{{ID: filter.ID}}
			d.RESTAccessDisabled = false
			return d
		}
		first, err := applyTool(t, svc, extID, spec())
		require.NoError(t, err)
		require.True(t, first.Created)
		require.Len(t, first.Object.Filters, 1)
		require.Len(t, first.Object.Dependencies, 1)
		before := first.Object.UpdatedAt
		for i := 0; i < 2; i++ {
			res, err := applyTool(t, svc, extID, spec())
			require.NoError(t, err)
			assert.False(t, res.Changed, "apply %d", i+2)
			assert.Equal(t, first.Object.ID, res.Object.ID)
		}
		got := models.NewTool()
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.Equal(t, before, got.UpdatedAt, "a no-op writes nothing")
		assert.Equal(t, int64(1), liveTools(t, db, extID))
		assert.Len(t, events(services.TopicToolCreated), 2) // the dependency and the tool
		assert.Empty(t, events(services.TopicToolUpdated))

		// The view holds a digest of the auth key: a new key is a change.
		rekeyed := spec()
		rekeyed.AuthKey = "tool-key-2"
		res, err := applyTool(t, svc, extID, rekeyed)
		require.NoError(t, err)
		assert.True(t, res.Changed, "a new auth key is an update")
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.Equal(t, "tool-key-2", got.AuthKey)
		res, err = applyTool(t, svc, extID, spec())
		require.NoError(t, err)
		require.True(t, res.Changed)
		assert.Len(t, events(services.TopicToolUpdated), 2)

		// Full replace: explicit false, defaults, no filters or deps.
		bare := &models.Tool{Name: "Apply Tool " + string(e), ToolType: models.ToolTypeREST, OASSpec: applyToolSpec,
			RESTAccessDisabled: true, MCPAccessDisabled: true}
		res, err = applyTool(t, svc, extID, bare)
		require.NoError(t, err)
		assert.True(t, res.Changed)
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.False(t, got.Active, "explicit false survives the default:true column")
		assert.False(t, got.RESTAccessEnabled())
		assert.Empty(t, got.AuthKey)
		assert.Empty(t, got.GetOperations())
		assert.Empty(t, got.Filters)
		assert.Empty(t, got.Dependencies)
		assert.Len(t, events(services.TopicToolUpdated), 3)
		res, err = applyTool(t, svc, extID, &models.Tool{Name: "Apply Tool " + string(e), ToolType: models.ToolTypeREST,
			OASSpec: applyToolSpec, RESTAccessDisabled: true, MCPAccessDisabled: true})
		require.NoError(t, err)
		assert.False(t, res.Changed)

		// Created inactive: the false is kept on insert too.
		inactive := desiredTool("Apply Inactive " + string(e))
		inactive.Active = false
		res, err = applyTool(t, svc, uniqueExtID("tools/inactive"), inactive)
		require.NoError(t, err)
		created := models.NewTool()
		require.NoError(t, created.Get(db, res.Object.ID))
		assert.False(t, created.Active)
	})
}

// Dependencies that name the tool or close a cycle are refused before
// anything is written.
func TestToolApply_DependencyChecks_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		a, err := applyTool(t, svc, uniqueExtID("tools/a"), desiredTool("Cycle A "+string(e)))
		require.NoError(t, err)
		bExt := uniqueExtID("tools/b")
		_, err = applyTool(t, svc, bExt, desiredTool("Cycle B "+string(e), a.Object.ID))
		require.NoError(t, err)
		b, err := svc.GetToolByName("Cycle B " + string(e))
		require.NoError(t, err)

		aExt := a.Object.ExternalID
		changed := desiredTool("Cycle A "+string(e), b.ID)
		changed.Description = "would change"
		_, err = applyTool(t, svc, aExt, changed)
		require.ErrorIs(t, err, services.ErrToolDependency)
		_, err = applyTool(t, svc, aExt, desiredTool("Cycle A "+string(e), a.Object.ID))
		require.ErrorIs(t, err, services.ErrToolDependency)
		got := models.NewTool()
		require.NoError(t, got.Get(db, a.Object.ID))
		assert.Equal(t, "d", got.Description, "nothing written")
	})
}

// D2, the slug rule and concurrency.
func TestToolApply_DeleteReapplySlugConcurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		extID := uniqueExtID("tools/d2")
		name := "Apply D2 Tool " + string(e)
		first, err := applyTool(t, svc, extID, desiredTool(name))
		require.NoError(t, err)
		require.NoError(t, svc.DeleteTool(first.Object.ID))
		again, err := applyTool(t, svc, extID, desiredTool(name))
		require.NoError(t, err)
		assert.True(t, again.Created)
		assert.NotEqual(t, first.Object.ID, again.Object.ID)

		_, err = applyTool(t, svc, uniqueExtID("tools/other"), desiredTool(name))
		var conflict *models.SlugConflictError
		require.ErrorAs(t, err, &conflict)
		assert.Equal(t, again.Object.ID, conflict.ExistingID)

		cExt := uniqueExtID("tools/concurrent")
		var errs []error
		require.NoError(t, pgtest.Within(t, 60*time.Second, "10 concurrent tool applies", func() error {
			errs = pgtest.Concurrently(10, func(i int) error {
				_, err := applyTool(t, svc, cExt, desiredTool("Apply Concurrent Tool "+string(e)))
				return err
			})
			return nil
		}))
		for i, err := range errs {
			assert.NoError(t, err, "apply %d", i)
		}
		assert.Equal(t, int64(1), liveTools(t, db, cExt))
	})
}
