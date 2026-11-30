package services_test

import (
	"context"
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

// LLMs through Apply with their real adapter (LLMApplyAdapter), whose
// create and update are CreateLLMWithNamespace and UpdateLLM.

// llmEvents counts the system.llm.* events of svc.
func llmEvents(t *testing.T, svc *services.Service) func(topic string) []services.ObjectEventPayload {
	bus := eventbridge.NewBus()
	svc.SystemEvents = services.NewSystemEventEmitter(bus, "control")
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

// desiredLLM is a create input with every optional attribute set.
func desiredLLM(name string) *models.LLM {
	budget := 100.0
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return &models.LLM{
		Name: name, Vendor: models.OPENAI, APIKey: "sk-apply-test", APIEndpoint: "https://api.openai.com/v1",
		PrivacyScore: 50, ShortDescription: "short", LongDescription: "long", LogoURL: "https://logo",
		Active: true, DefaultModel: "gpt-4o", AllowedModels: []string{"gpt-4o", "gpt-4o-mini"},
		MonthlyBudget: &budget, BudgetStartDate: &start, DontLogBodies: true,
		Metadata: models.JSONMap{"region": "eu"}, VendorWorkspaceID: "",
		PriceMultipliers:         models.LLMPriceMultipliers{"batch": 0.5},
		TracingPropagationOptOut: true,
	}
}

func applyLLM(t *testing.T, svc *services.Service, extID string, d *models.LLM) (services.ApplyResult[models.LLM], error) {
	t.Helper()
	return services.Apply(context.Background(), svc.DB, svc.LLMApplyAdapter(), extID, d,
		services.ApplyOptions[models.LLM]{ManagedBy: "tyk-operator"})
}

func liveLLMs(t *testing.T, db *gorm.DB, extID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&models.LLM{}).Where("external_id = ?", extID).Count(&n).Error)
	return n
}

func TestLLMApply_Idempotent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		events := llmEvents(t, svc)
		extID := uniqueExtID("llms/idem")

		first, err := applyLLM(t, svc, extID, desiredLLM("Apply Idem "+string(e)))
		require.NoError(t, err)
		assert.True(t, first.Created)
		stored := models.NewLLM()
		require.NoError(t, stored.Get(db, first.Object.ID))
		for i := 0; i < 2; i++ {
			res, err := applyLLM(t, svc, extID, desiredLLM("Apply Idem "+string(e)))
			require.NoError(t, err)
			assert.False(t, res.Created, "apply %d", i+2)
			assert.False(t, res.Changed, "apply %d", i+2)
			assert.Equal(t, first.Object.ID, res.Object.ID)
		}
		again := models.NewLLM()
		require.NoError(t, again.Get(db, first.Object.ID))
		assert.Equal(t, stored.UpdatedAt, again.UpdatedAt, "a no-op writes nothing")
		assert.Equal(t, int64(1), liveLLMs(t, db, extID))
		created := events(services.TopicLLMCreated)
		require.Len(t, created, 1)
		assert.Equal(t, extID, created[0].ExternalID)
		assert.Empty(t, events(services.TopicLLMUpdated))

		// A change is one update; the stored LLM matches the spec.
		changed := desiredLLM("Apply Idem " + string(e))
		changed.DefaultModel = "gpt-4o-mini"
		res, err := applyLLM(t, svc, extID, changed)
		require.NoError(t, err)
		assert.True(t, res.Changed)
		assert.Len(t, events(services.TopicLLMUpdated), 1)
		require.NoError(t, again.Get(db, first.Object.ID))
		assert.Equal(t, "gpt-4o-mini", again.DefaultModel)
		assert.Equal(t, "tyk-operator", again.ManagedBy)
	})
}

// Apply is a full replace: what the spec leaves out resets to its default,
// and an explicit false is stored as false.
func TestLLMApply_FullReplace_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		extID := uniqueExtID("llms/replace")
		name := "Apply Replace " + string(e)
		first, err := applyLLM(t, svc, extID, desiredLLM(name))
		require.NoError(t, err)

		bare := &models.LLM{Name: name, Vendor: models.OPENAI, APIEndpoint: "https://api.openai.com/v1"}
		res, err := applyLLM(t, svc, extID, bare)
		require.NoError(t, err)
		assert.True(t, res.Changed)
		got := models.NewLLM()
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.False(t, got.Active, "explicit false")
		assert.False(t, got.DontLogBodies)
		assert.False(t, got.TracingPropagationOptOut)
		assert.Empty(t, got.APIKey)
		assert.Empty(t, got.AllowedModels)
		assert.Nil(t, got.MonthlyBudget)
		assert.Nil(t, got.BudgetStartDate)
		assert.Empty(t, got.Metadata)
		assert.Empty(t, got.PriceMultipliers)
		assert.Empty(t, got.ShortDescription)

		// The bare spec is now a no-op.
		res, err = applyLLM(t, svc, extID, &models.LLM{Name: name, Vendor: models.OPENAI, APIEndpoint: "https://api.openai.com/v1"})
		require.NoError(t, err)
		assert.False(t, res.Changed)
	})
}

// Filters are applied in the order given; a reorder is a change.
func TestLLMApply_FilterOrder_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		var ids []uint
		for _, n := range []string{"a", "b", "c"} {
			f := &models.Filter{Name: "order-" + n + "-" + string(e), Description: "d", Script: []byte("x"), Kind: models.FilterKindScript}
			require.NoError(t, db.Create(f).Error)
			ids = append(ids, f.ID)
		}
		extID := uniqueExtID("llms/filters")
		d := func(order ...uint) *models.LLM {
			l := desiredLLM("Apply Filters " + string(e))
			for _, id := range order {
				l.Filters = append(l.Filters, &models.Filter{ID: id})
			}
			return l
		}
		first, err := applyLLM(t, svc, extID, d(ids[2], ids[0], ids[1]))
		require.NoError(t, err)
		got := models.NewLLM()
		require.NoError(t, got.Get(db, first.Object.ID))
		require.Len(t, got.Filters, 3)
		assert.Equal(t, []uint{ids[2], ids[0], ids[1]}, []uint{got.Filters[0].ID, got.Filters[1].ID, got.Filters[2].ID})

		res, err := applyLLM(t, svc, extID, d(ids[2], ids[0], ids[1]))
		require.NoError(t, err)
		assert.False(t, res.Changed)
		res, err = applyLLM(t, svc, extID, d(ids[0], ids[1]))
		require.NoError(t, err)
		assert.True(t, res.Changed)
		require.NoError(t, got.Get(db, first.Object.ID))
		require.Len(t, got.Filters, 2)
		assert.Equal(t, ids[0], got.Filters[0].ID)
	})
}

// D2: deleting an applied LLM and applying the same spec again creates a new
// LLM; neither the external_id nor the name's slug of the soft-deleted row
// blocks it.
func TestLLMApply_DeleteThenReapply_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		extID := uniqueExtID("llms/d2")
		name := "Apply D2 " + string(e)
		first, err := applyLLM(t, svc, extID, desiredLLM(name))
		require.NoError(t, err)
		require.NoError(t, svc.DeleteLLM(first.Object.ID))
		assert.Zero(t, liveLLMs(t, db, extID))

		again, err := applyLLM(t, svc, extID, desiredLLM(name))
		require.NoError(t, err)
		assert.True(t, again.Created)
		assert.NotEqual(t, first.Object.ID, again.Object.ID)
		assert.Equal(t, int64(1), liveLLMs(t, db, extID))
	})
}

// Two external_ids cannot hold LLMs whose names give the same slug.
func TestLLMApply_SlugConflict_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		first, err := applyLLM(t, svc, uniqueExtID("llms/ns-a"), desiredLLM("Shared Name "+string(e)))
		require.NoError(t, err)
		_, err = applyLLM(t, svc, uniqueExtID("llms/ns-b"), desiredLLM("shared-name "+string(e)))
		var conflict *models.SlugConflictError
		require.ErrorAs(t, err, &conflict)
		assert.Equal(t, first.Object.ID, conflict.ExistingID)
	})
}

// concurrentApplies is the epic's concurrency check (design 8): ten applies
// of one external_id at once give one row.
const concurrentApplies = 10

// Ten concurrent applies of one new external_id give one LLM and no errors.
func TestLLMApply_Concurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		events := llmEvents(t, svc)
		extID := uniqueExtID("llms/concurrent")
		var errs []error
		require.NoError(t, pgtest.Within(t, 60*time.Second, "10 concurrent LLM applies", func() error {
			errs = pgtest.Concurrently(concurrentApplies, func(i int) error {
				_, err := applyLLM(t, svc, extID, desiredLLM("Apply Concurrent "+string(e)))
				return err
			})
			return nil
		}))
		for i, err := range errs {
			assert.NoError(t, err, "apply %d", i)
		}
		assert.Equal(t, int64(1), liveLLMs(t, db, extID))
		assert.Len(t, events(services.TopicLLMCreated), 1)
		assert.Empty(t, events(services.TopicLLMUpdated))
	})
}

// selectable_models (TAS-35, Bedrock only) is operator-owned: applied as
// given, a re-apply with the same list (even with spacing or repeats) is a
// no-op, and omitting it clears it, as its create default is none.
func TestLLMApply_SelectableModels_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		extID := uniqueExtID("llms/selectable")
		d := func(selectable ...string) *models.LLM {
			return &models.LLM{Name: "Apply Bedrock " + string(e), Vendor: models.BEDROCK, Active: true,
				AllowedModels: []string{"anthropic.claude-.*"}, SelectableModels: selectable}
		}
		first, err := applyLLM(t, svc, extID, d("anthropic.claude-sonnet", "anthropic.claude-haiku"))
		require.NoError(t, err)
		got := models.NewLLM()
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.Equal(t, []string{"anthropic.claude-sonnet", "anthropic.claude-haiku"}, got.SelectableModels)

		res, err := applyLLM(t, svc, extID, d(" anthropic.claude-sonnet", "anthropic.claude-haiku", "anthropic.claude-haiku"))
		require.NoError(t, err)
		assert.False(t, res.Changed, "the list as stored: a no-op")

		res, err = applyLLM(t, svc, extID, d())
		require.NoError(t, err)
		assert.True(t, res.Changed)
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.Empty(t, got.SelectableModels)

		_, err = applyLLM(t, svc, extID, d("openai.gpt-4o"))
		require.Error(t, err, "a model allowed_models refuses")
	})
}
