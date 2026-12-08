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
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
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
		var created, creates atomic.Int32
		create := a.Create
		a.Create = func(db *gorm.DB, desired *models.ModelPrice) (*models.ModelPrice, error) {
			creates.Add(1)
			return create(db, desired)
		}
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
		assert.Equal(t, int32(1), creates.Load(), "the lock serializes the applies: one creates, the rest find it")
		assert.Equal(t, 1, log.count(services.TopicModelPriceCreated))
		assert.Equal(t, 0, log.count(services.TopicModelPriceUpdated))
	})
}

// A POST (which does not take the apply lock) racing a PUT apply of the
// same external_id: exactly one row; the loser's error is the unique
// violation the API answers with 409 naming the existing object (never a
// 5xx); applying again then succeeds as an update (design 4.2: no retry).
func TestApplyRacingPost_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		// The create a POST with an external_id ends in, without the
		// apply lock.
		post := func(extID, model string) error {
			p := price(model, 0.001)
			p.ExternalID = extID
			return p.Create(db)
		}
		// conflictsOn is what the API's 409 needs: a unique violation and
		// a live row with the external_id to name.
		conflictsOn := func(t *testing.T, err error, extID string) {
			t.Helper()
			require.Error(t, err)
			assert.True(t, models.IsUniqueViolation(err), "%v", err)
			_, rerr := services.ResolveExternalID(db, services.ExternalKindModelPrice, extID)
			assert.NoError(t, rerr, "the winner's row is there to name")
		}

		t.Run("POST wins inside the apply", func(t *testing.T) {
			a, log := newPriceAdapter(t)
			extID := uniqueExtID("prices/post-race")
			create := a.Create
			a.Create = func(db *gorm.DB, desired *models.ModelPrice) (*models.ModelPrice, error) {
				require.NoError(t, post(extID, "gpt-post-race-post"))
				return create(db, desired)
			}
			_, err := services.Apply(ctx, db, a, extID, price("gpt-post-race-put", 0.002), services.ApplyOptions[models.ModelPrice]{})
			conflictsOn(t, err, extID)
			assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true))
			assert.Zero(t, log.count(services.TopicModelPriceCreated))

			a2, _ := newPriceAdapter(t)
			res, err := services.Apply(ctx, db, a2, extID, price("gpt-post-race-put", 0.002), services.ApplyOptions[models.ModelPrice]{})
			require.NoError(t, err, "re-apply")
			assert.False(t, res.Created)
			assert.True(t, res.Changed)
			assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true))
		})

		t.Run("concurrent", func(t *testing.T) {
			a, _ := newPriceAdapter(t)
			for round := 0; round < 20; round++ {
				extID := uniqueExtID("prices/post-race-conc")
				errs := pgtest.Concurrently(2, func(i int) error {
					if i == 0 {
						_, err := services.Apply(ctx, db, a, extID, price(fmt.Sprintf("gpt-conc-put-%d", round), 0.002), services.ApplyOptions[models.ModelPrice]{})
						return err
					}
					return post(extID, fmt.Sprintf("gpt-conc-post-%d", round))
				})
				assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true), "round %d", round)
				failed := 0
				for _, err := range errs {
					if err != nil {
						failed++
						conflictsOn(t, err, extID)
					}
				}
				assert.LessOrEqual(t, failed, 1, "round %d: %v", round, errs)
				res, err := services.Apply(ctx, db, a, extID, price(fmt.Sprintf("gpt-conc-put-%d", round), 0.002), services.ApplyOptions[models.ModelPrice]{})
				require.NoError(t, err, "round %d re-apply", round)
				assert.False(t, res.Created)
			}
		})
	})
}

// A failing Create does not leave the external_id locked.
func TestApplyLockReleasedOnError_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		a, _ := newPriceAdapter(t)
		extID := uniqueExtID("prices/failing")
		failing := a
		failing.Create = func(*gorm.DB, *models.ModelPrice) (*models.ModelPrice, error) {
			return nil, errors.New("create failed")
		}
		_, err := services.Apply(ctx, db, failing, extID, price("gpt-failing", 0.001), services.ApplyOptions[models.ModelPrice]{})
		require.EqualError(t, err, "create failed")

		require.NoError(t, pgtest.Within(t, 10*time.Second, "apply after a failed one", func() error {
			res, err := services.Apply(ctx, db, a, extID, price("gpt-failing", 0.001),
				services.ApplyOptions[models.ModelPrice]{LockTimeout: 5 * time.Second})
			if err == nil {
				assert.True(t, res.Created)
			}
			return err
		}))
	})
}

// A second apply of an external_id waits for the first, at most the lock
// timeout, then fails with ErrApplyLockTimeout; other external IDs are not
// held up.
func TestApplyLockTimeout_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		a, _ := newPriceAdapter(t)
		extID := uniqueExtID("prices/held")
		entered, release := make(chan struct{}), make(chan struct{})
		holding := a
		holding.Create = func(db *gorm.DB, desired *models.ModelPrice) (*models.ModelPrice, error) {
			close(entered)
			<-release
			return a.Create(db, desired)
		}
		done := make(chan error, 1)
		go func() {
			_, err := services.Apply(ctx, db, holding, extID, price("gpt-held", 0.001), services.ApplyOptions[models.ModelPrice]{})
			done <- err
		}()
		<-entered

		start := time.Now()
		_, err := services.Apply(ctx, db, a, extID, price("gpt-held", 0.001),
			services.ApplyOptions[models.ModelPrice]{LockTimeout: 300 * time.Millisecond})
		assert.ErrorIs(t, err, services.ErrApplyLockTimeout)
		assert.Less(t, time.Since(start), 5*time.Second)

		other, err := services.Apply(ctx, db, a, uniqueExtID("prices/free"), price("gpt-free", 0.001),
			services.ApplyOptions[models.ModelPrice]{LockTimeout: 5 * time.Second})
		require.NoError(t, err)
		assert.True(t, other.Created)

		close(release)
		require.NoError(t, <-done)
		res, err := services.Apply(ctx, db, a, extID, price("gpt-held", 0.001), services.ApplyOptions[models.ModelPrice]{})
		require.NoError(t, err)
		assert.False(t, res.Changed)
	})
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
		services.ExternalKindModelPrice, services.ExternalKindSecret, services.ExternalKindProject,
	}
	var got []string
	for _, k := range kinds {
		got = append(got, k.Table())
	}
	assert.ElementsMatch(t, tables, got)
}

// With a capped pool (DatabaseMaxOpenConns), holding or waiting for apply
// locks must not take the connections the applies write with: on a pool
// of 4, eight concurrent applies of one external_id and eight of eight
// different ones all complete, none timing out (midsommar-clean-p8a.62).
func TestApplySmallPool_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	ctx := context.Background()
	opts := services.ApplyOptions[models.ModelPrice]{LockTimeout: 10 * time.Second}

	t.Run("one external_id", func(t *testing.T) {
		a, _ := newPriceAdapter(t)
		extID := uniqueExtID("prices/small-pool-one")
		var errs []error
		require.NoError(t, pgtest.Within(t, 30*time.Second, "8 applies of one external_id", func() error {
			errs = pgtest.Concurrently(8, func(int) error {
				_, err := services.Apply(ctx, db, a, extID, price("gpt-small-one", 0.001), opts)
				return err
			})
			return nil
		}))
		for i, err := range errs {
			assert.NoError(t, err, "apply %d", i)
		}
		assert.Equal(t, int64(1), pgtest.LiveRows(t, db, "model_prices", extID, true))
	})

	t.Run("distinct external IDs", func(t *testing.T) {
		a, _ := newPriceAdapter(t)
		// Every apply holds its lock before any writes, so all eight locks
		// are held at once while they need connections to write.
		const n = 8
		var arrived atomic.Int32
		allIn := make(chan struct{})
		create := a.Create
		a.Create = func(db *gorm.DB, desired *models.ModelPrice) (*models.ModelPrice, error) {
			if arrived.Add(1) == n {
				close(allIn)
			}
			select {
			case <-allIn:
			case <-time.After(3 * time.Second):
			}
			return create(db, desired)
		}
		var errs []error
		require.NoError(t, pgtest.Within(t, 30*time.Second, "8 applies of distinct external IDs", func() error {
			errs = pgtest.Concurrently(n, func(i int) error {
				_, err := services.Apply(ctx, db, a, uniqueExtID("prices/small-pool-many"), price(fmt.Sprintf("gpt-small-%d", i), 0.001), opts)
				return err
			})
			return nil
		}))
		for i, err := range errs {
			assert.NoError(t, err, "apply %d", i)
		}
		assert.Equal(t, int32(n), arrived.Load(), "all eight held their locks at once")
	})
}

// An adapter that panics (gin recovers it) does not leave the external_id
// locked: the next apply of it goes through.
func TestApplyPanicReleasesLock_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		a, _ := newPriceAdapter(t)
		extID := uniqueExtID("prices/panic")
		panicking := a
		panicking.Create = func(*gorm.DB, *models.ModelPrice) (*models.ModelPrice, error) {
			panic("adapter bug")
		}
		func() {
			defer func() { assert.NotNil(t, recover()) }()
			_, _ = services.Apply(ctx, db, panicking, extID, price("gpt-panic", 0.001), services.ApplyOptions[models.ModelPrice]{})
		}()
		res, err := services.Apply(ctx, db, a, extID, price("gpt-panic", 0.001),
			services.ApplyOptions[models.ModelPrice]{LockTimeout: 2 * time.Second})
		require.NoError(t, err)
		assert.True(t, res.Created)
	})
}

// A Postgres database opened on an existing pool, without its DSN, has no
// separate lock pool: Apply refuses it rather than lock on the pool its
// writes use.
func TestApplyNeedsTheDSN_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	noDSN, err := gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{})
	require.NoError(t, err)
	a, _ := newPriceAdapter(t)
	_, err = services.Apply(context.Background(), noDSN, a, uniqueExtID("prices/no-dsn"), price("gpt-no-dsn", 0.001), services.ApplyOptions[models.ModelPrice]{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "DSN")
}

// Numeric relationship ids are checked like external_id references: the
// same typed error, listing the unknown ones (as strings, in input order,
// without repeats); soft-deleted rows do not count.
func TestRequireLiveIDs_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a := price("gpt-live-a-"+string(e), 0.001)
		b := price("gpt-live-b-"+string(e), 0.001)
		require.NoError(t, a.Create(db))
		require.NoError(t, b.Create(db))
		require.NoError(t, db.Delete(&models.ModelPrice{}, b.ID).Error)

		assert.NoError(t, services.RequireLiveIDs(db, services.ExternalKindModelPrice, nil))
		assert.NoError(t, services.RequireLiveIDs(db, services.ExternalKindModelPrice, []uint{a.ID, a.ID}))
		err := services.RequireLiveIDs(db, services.ExternalKindModelPrice, []uint{999, a.ID, b.ID, 999})
		var unknown *services.ErrUnknownReferences
		require.True(t, errors.As(err, &unknown), "%v", err)
		assert.Equal(t, services.ExternalKindModelPrice, unknown.Kind)
		assert.Equal(t, []string{"999", fmt.Sprint(b.ID)}, unknown.Missing)

		// Relationship kinds without an external_id (phase 2) are known too.
		assert.NoError(t, services.RequireLiveIDs(db, "model_router", nil))
		err = services.RequireLiveIDs(db, "model_router", []uint{12345})
		require.True(t, errors.As(err, &unknown), "%v", err)
		assert.Error(t, services.RequireLiveIDs(db, "no_such_kind", []uint{1}))
	})
}
