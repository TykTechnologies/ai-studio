package services_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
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

// The framework's first adopter is a test-only ModelPrice adapter: small,
// no relationships, with the type's real system events. The per-type beads
// wire their own adapters the same way.

// priceSpec is ModelPrice's operator-owned view.
type priceSpec struct {
	ModelName, Vendor, Currency          string
	CPT, CPIT, CacheWritePT, CacheReadPT float64
}

// eventLog counts the system events published on a bus.
type eventLog struct {
	mu       sync.Mutex
	topics   map[string]int
	payloads []services.ObjectEventPayload
}

func (l *eventLog) count(topic string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.topics[topic]
}

func newPriceAdapter(t *testing.T) (services.ApplyAdapter[models.ModelPrice], *eventLog) {
	bus := eventbridge.NewBus()
	log := &eventLog{topics: map[string]int{}}
	for _, topic := range []string{services.TopicModelPriceCreated, services.TopicModelPriceUpdated} {
		bus.Subscribe(topic, func(ev eventbridge.Event) {
			var p services.ObjectEventPayload
			require.NoError(t, json.Unmarshal(ev.Payload, &p))
			log.mu.Lock()
			log.topics[ev.Topic]++
			log.payloads = append(log.payloads, p)
			log.mu.Unlock()
		})
	}
	emitter := services.NewSystemEventEmitter(bus, "control")
	return services.ApplyAdapter[models.ModelPrice]{
		Kind: services.ExternalKindModelPrice,
		Owned: func(p *models.ModelPrice) any {
			return priceSpec{p.ModelName, p.Vendor, p.Currency, p.CPT, p.CPIT, p.CacheWritePT, p.CacheReadPT}
		},
		Create: func(tx *gorm.DB, desired *models.ModelPrice) (*models.ModelPrice, error) {
			return desired, desired.Create(tx)
		},
		Update: func(tx *gorm.DB, stored, desired *models.ModelPrice) (*models.ModelPrice, error) {
			stored.ModelName, stored.Vendor, stored.Currency = desired.ModelName, desired.Vendor, desired.Currency
			stored.CPT, stored.CPIT = desired.CPT, desired.CPIT
			stored.CacheWritePT, stored.CacheReadPT = desired.CacheWritePT, desired.CacheReadPT
			stored.ManagedBy = desired.ManagedBy
			return stored, stored.Update(tx)
		},
		AfterCommit: func(p *models.ModelPrice, created bool) {
			if created {
				emitter.EmitModelPriceCreated(p, p.ID, 0)
			} else {
				emitter.EmitModelPriceUpdated(p, p.ID, 0)
			}
		},
	}, log
}

var applySeq atomic.Int64

func price(model string, cpt float64) *models.ModelPrice {
	return &models.ModelPrice{ModelName: model, Vendor: "openai", CPT: cpt, CPIT: cpt / 2, Currency: "USD"}
}

func uniqueExtID(prefix string) string {
	return fmt.Sprintf("%s/%d", prefix, applySeq.Add(1))
}

func TestApplyIdempotent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		a, log := newPriceAdapter(t)
		extID := uniqueExtID("prices/gpt-x")
		opts := services.ApplyOptions[models.ModelPrice]{ManagedBy: "tyk-operator"}

		var results []services.ApplyResult[models.ModelPrice]
		for i := 0; i < 3; i++ {
			res, err := services.Apply(ctx, db, a, extID, price("gpt-x", 0.002), opts)
			require.NoError(t, err)
			results = append(results, res)
		}
		assert.True(t, results[0].Created)
		assert.True(t, results[0].Changed)
		for _, r := range results[1:] {
			assert.False(t, r.Created)
			assert.False(t, r.Changed)
			assert.Equal(t, results[0].Object.ID, r.Object.ID)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true))
		assert.Equal(t, 1, log.count(services.TopicModelPriceCreated))
		assert.Equal(t, 0, log.count(services.TopicModelPriceUpdated))
		require.Len(t, log.payloads, 1)
		assert.Equal(t, extID, log.payloads[0].ExternalID, "events carry the external_id")

		stored := &models.ModelPrice{}
		require.NoError(t, stored.Get(db, results[0].Object.ID))
		assert.Equal(t, extID, stored.ExternalID)
		assert.Equal(t, "tyk-operator", stored.ManagedBy)
	})
}

func TestApplyChangedSpec_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		a, log := newPriceAdapter(t)
		extID := uniqueExtID("prices/gpt-y")
		opts := services.ApplyOptions[models.ModelPrice]{ManagedBy: "tyk-operator"}

		first, err := services.Apply(ctx, db, a, extID, price("gpt-y", 0.002), opts)
		require.NoError(t, err)

		// A changed spec, including a field going to its zero value.
		changed := price("gpt-y", 0)
		changed.Currency = "EUR"
		res, err := services.Apply(ctx, db, a, extID, changed, opts)
		require.NoError(t, err)
		assert.False(t, res.Created)
		assert.True(t, res.Changed)
		assert.Equal(t, first.Object.ID, res.Object.ID)
		assert.Equal(t, 1, log.count(services.TopicModelPriceUpdated))

		stored := &models.ModelPrice{}
		require.NoError(t, stored.Get(db, first.Object.ID))
		assert.Equal(t, 0.0, stored.CPT)
		assert.Equal(t, 0.0, stored.CPIT)
		assert.Equal(t, "EUR", stored.Currency)

		// Back to USD is a change; the same spec again is a no-op.
		res, err = services.Apply(ctx, db, a, extID, price("gpt-y", 0), opts)
		require.NoError(t, err)
		assert.True(t, res.Changed, "currency differs from EUR")
		res, err = services.Apply(ctx, db, a, extID, price("gpt-y", 0), opts)
		require.NoError(t, err)
		assert.False(t, res.Changed)

		// A new managed_by is a change; an empty one keeps it, a no-op.
		res, err = services.Apply(ctx, db, a, extID, price("gpt-y", 0), services.ApplyOptions[models.ModelPrice]{ManagedBy: "terraform"})
		require.NoError(t, err)
		assert.True(t, res.Changed)
		res, err = services.Apply(ctx, db, a, extID, price("gpt-y", 0), services.ApplyOptions[models.ModelPrice]{})
		require.NoError(t, err)
		assert.False(t, res.Changed)
		require.NoError(t, stored.Get(db, first.Object.ID))
		assert.Equal(t, "terraform", stored.ManagedBy)

		assert.Equal(t, 1, log.count(services.TopicModelPriceCreated))
		assert.Equal(t, 3, log.count(services.TopicModelPriceUpdated))
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true))
	})
}

// Ten applies of a new external_id at once give one row, and none fails.
func TestApplyConcurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		a, log := newPriceAdapter(t)
		extID := uniqueExtID("prices/concurrent")
		var created atomic.Int32
		var errs []error
		require.NoError(t, pgtest.Within(t, 30*time.Second, "10 concurrent applies", func() error {
			errs = pgtest.Concurrently(10, func(i int) error {
				res, err := services.Apply(ctx, db, a, extID, price("gpt-concurrent", 0.001),
					services.ApplyOptions[models.ModelPrice]{ManagedBy: "tyk-operator"})
				if err == nil && res.Created {
					created.Add(1)
				}
				return err
			})
			return nil
		}))
		for i, err := range errs {
			assert.NoError(t, err, "apply %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true))
		assert.Equal(t, int32(1), created.Load())
		assert.Equal(t, 1, log.count(services.TopicModelPriceCreated))
		assert.Equal(t, 0, log.count(services.TopicModelPriceUpdated))
	})
}

// The same on Postgres with the race forced: every apply reaches Create
// (none found the row) before any inserts, so all but one fail on the
// external_id index and must be retried into no-ops. (SQLite cannot race
// here: the first write serializes the applies.)
func TestApplyConcurrentForcedRace_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 40)
	ctx := context.Background()
	a, log := newPriceAdapter(t)
	const n = 10
	var arrived atomic.Int32
	allIn := make(chan struct{})
	var creates atomic.Int32
	create := a.Create
	// The retry finds the winner's row and compares it with desired
	// (Owned): desired must be as passed in, not as the failed Create left
	// it (CreatedAt set by gorm before the insert failed).
	var dirtyRetries, desiredCompared atomic.Int32
	owned := a.Owned
	a.Owned = func(p *models.ModelPrice) any {
		if p.ID == 0 {
			desiredCompared.Add(1)
			if !p.CreatedAt.IsZero() {
				dirtyRetries.Add(1)
			}
		}
		return owned(p)
	}
	a.Create = func(tx *gorm.DB, desired *models.ModelPrice) (*models.ModelPrice, error) {
		creates.Add(1)
		if arrived.Add(1) == n {
			close(allIn)
		}
		select {
		case <-allIn:
		case <-time.After(10 * time.Second):
		}
		return create(tx, desired)
	}
	extID := uniqueExtID("prices/forced-race")
	var errs []error
	require.NoError(t, pgtest.Within(t, 60*time.Second, "10 racing applies", func() error {
		errs = pgtest.Concurrently(n, func(i int) error {
			_, err := services.Apply(ctx, db, a, extID, price("gpt-race", 0.001),
				services.ApplyOptions[models.ModelPrice]{ManagedBy: "tyk-operator"})
			return err
		})
		return nil
	}))
	for i, err := range errs {
		assert.NoError(t, err, "apply %d", i)
	}
	assert.Equal(t, int32(n), creates.Load(), "every apply tried to create")
	assert.Equal(t, int32(n-1), desiredCompared.Load(), "every loser retried and compared")
	assert.Zero(t, dirtyRetries.Load(), "the retry compares desired as passed in")
	assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true))
	assert.Equal(t, 1, log.count(services.TopicModelPriceCreated))
	assert.Equal(t, 0, log.count(services.TopicModelPriceUpdated))
}

// D2: after a delete, re-applying the same body creates a new row.
func TestApplyAfterDelete_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		a, _ := newPriceAdapter(t)
		extID := uniqueExtID("prices/recreate")
		first, err := services.Apply(ctx, db, a, extID, price("gpt-recreate", 0.003), services.ApplyOptions[models.ModelPrice]{})
		require.NoError(t, err)
		// A soft delete, as the other phase-1 types do (ModelPrice itself
		// deletes for good: models.ModelPrice.Delete).
		require.NoError(t, db.Delete(&models.ModelPrice{}, first.Object.ID).Error)
		require.NoError(t, db.Unscoped().Model(&models.ModelPrice{}).Where("id = ?", first.Object.ID).
			UpdateColumn("model_name", "gpt-recreate-old").Error) // free idx_model_vendor (midsommar-clean-yscy)

		_, err = services.ResolveExternalID(db, services.ExternalKindModelPrice, extID)
		assert.ErrorIs(t, err, services.ErrExternalIDNotFound)

		again, err := services.Apply(ctx, db, a, extID, price("gpt-recreate", 0.003), services.ApplyOptions[models.ModelPrice]{})
		require.NoError(t, err)
		assert.True(t, again.Created)
		assert.NotEqual(t, first.Object.ID, again.Object.ID)

		id, err := services.ResolveExternalID(db, services.ExternalKindModelPrice, extID)
		require.NoError(t, err)
		assert.Equal(t, again.Object.ID, id)
	})
}

func TestApplyPreconditionAndErrors(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	ctx := context.Background()
	a, log := newPriceAdapter(t)
	extID := uniqueExtID("prices/pre")
	_, err := services.Apply(ctx, db, a, extID, price("gpt-pre", 0.001), services.ApplyOptions[models.ModelPrice]{})
	require.NoError(t, err)

	stale := services.ApplyOptions[models.ModelPrice]{Precondition: func(*models.ModelPrice) error { return services.ErrPreconditionFailed }}
	_, err = services.Apply(ctx, db, a, extID, price("gpt-pre", 0.5), stale)
	assert.ErrorIs(t, err, services.ErrPreconditionFailed)
	assert.Equal(t, 0, log.count(services.TopicModelPriceUpdated))

	withID := price("gpt-pre", 0.5)
	withID.ID = 99
	_, err = services.Apply(ctx, db, a, extID, withID, services.ApplyOptions[models.ModelPrice]{})
	assert.ErrorContains(t, err, "must not have an id")

	_, err = services.Apply(ctx, db, a, "", price("gpt-pre", 0.5), services.ApplyOptions[models.ModelPrice]{})
	assert.ErrorIs(t, err, models.ErrInvalidExternalID)
	_, err = services.Apply(ctx, db, a, "Bad ID", price("gpt-pre", 0.5), services.ApplyOptions[models.ModelPrice]{})
	assert.ErrorIs(t, err, models.ErrInvalidExternalID)

	// A create path error (a natural-key clash with an unmanaged row) is
	// returned as is, not retried into an update of the other row.
	require.NoError(t, price("gpt-taken", 1).Create(db))
	_, err = services.Apply(ctx, db, a, uniqueExtID("prices/taken"), price("gpt-taken", 1), services.ApplyOptions[models.ModelPrice]{})
	require.Error(t, err)
	assert.True(t, models.IsUniqueViolation(err))
}

func TestResolveExternalIDs(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	ctx := context.Background()
	a, _ := newPriceAdapter(t)
	x, y := uniqueExtID("prices/x"), uniqueExtID("prices/y")
	rx, err := services.Apply(ctx, db, a, x, price("gpt-rx", 1), services.ApplyOptions[models.ModelPrice]{})
	require.NoError(t, err)
	ry, err := services.Apply(ctx, db, a, y, price("gpt-ry", 1), services.ApplyOptions[models.ModelPrice]{})
	require.NoError(t, err)

	ids, err := services.ResolveExternalIDs(db, services.ExternalKindModelPrice, []string{y, x, y})
	require.NoError(t, err)
	assert.Equal(t, []uint{ry.Object.ID, rx.Object.ID, ry.Object.ID}, ids)

	ids, err = services.ResolveExternalIDs(db, services.ExternalKindModelPrice, nil)
	require.NoError(t, err)
	assert.Empty(t, ids)

	_, err = services.ResolveExternalIDs(db, services.ExternalKindModelPrice, []string{x, "missing-1", "missing-2", "missing-1"})
	var unknown *services.ErrUnknownReferences
	require.True(t, errors.As(err, &unknown), "%v", err)
	assert.Equal(t, services.ExternalKindModelPrice, unknown.Kind)
	assert.Equal(t, []string{"missing-1", "missing-2"}, unknown.Missing)

	// Per type: the same external_id on another kind is not found.
	_, err = services.ResolveExternalID(db, services.ExternalKindLLM, x)
	assert.ErrorIs(t, err, services.ErrExternalIDNotFound)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)

	_, err = services.ResolveExternalIDs(db, services.ExternalKindModelPrice, []string{"Bad"})
	assert.ErrorIs(t, err, models.ErrInvalidExternalID)
}

// Every kind names a table that embeds ExternalRef.
func TestExternalKindTables(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	var tables []string
	for _, m := range models.ExternalRefModels() {
		stmt := &gorm.Statement{DB: db}
		require.NoError(t, stmt.Parse(m))
		tables = append(tables, stmt.Schema.Table)
	}
	kinds := []services.ExternalKind{
		services.ExternalKindLLM, services.ExternalKindApp, services.ExternalKindTool,
		services.ExternalKindDatasource, services.ExternalKindFilter, services.ExternalKindGroup,
		services.ExternalKindCatalogue, services.ExternalKindDataCatalogue, services.ExternalKindToolCatalogue,
		services.ExternalKindModelPrice, services.ExternalKindSecret,
	}
	var got []string
	for _, k := range kinds {
		got = append(got, k.Table())
	}
	assert.ElementsMatch(t, tables, got)
}
