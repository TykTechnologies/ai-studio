package governanceoutbox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentgovernance"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/eventoutbox"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var t0 = time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC)

type clock struct{ t time.Time }

// seen are the events that a handler got.
type seen struct {
	mu    sync.Mutex
	ids   []string
	fails func(eventbridge.Event) bool
}

func (s *seen) handle(_ context.Context, ev eventbridge.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fails != nil && s.fails(ev) {
		return errors.New("not now")
	}
	s.ids = append(s.ids, ev.ID)
	return nil
}

func (s *seen) got() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ids)
}

func publisher(db *gorm.DB, node string, c *clock, handlers ...Handler) *Outbox {
	o := New(db, node, handlers...)
	o.now, o.isLeader = func() time.Time { return c.t }, func() bool { return true }
	return o
}

// add writes n events and returns their ids.
func add(t *testing.T, db *gorm.DB, n int) (ids []string) {
	t.Helper()
	for i := range n {
		require.NoError(t, Add(db, agentgovernance.TopicBypassFindingOpened, uint(i+1), t0.Add(time.Duration(i)*time.Second), func(id string) any {
			ids = append(ids, id)
			return agentgovernance.BypassFindingV1{SchemaVersion: agentgovernance.SchemaVersion, EventID: id, FindingID: uint(i + 1)}
		}))
	}
	return ids
}

func rows(t *testing.T, db *gorm.DB) (out []models.GovernanceOutbox) {
	t.Helper()
	require.NoError(t, db.Order("created_at, event_id").Find(&out).Error)
	return out
}

func eachEngine(t *testing.T, test func(t *testing.T, db *gorm.DB)) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.GovernanceOutbox{}))
		require.NoError(t, db.Where("1 = 1").Delete(&models.GovernanceOutbox{}).Error)
		test(t, db)
	})
}

// An event goes with the change that it is about, or not at all.
func TestAdd_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		undo := errors.New("undo")
		require.ErrorIs(t, db.Transaction(func(tx *gorm.DB) error {
			add(t, tx, 1)
			return undo
		}), undo)
		assert.Empty(t, rows(t, db))

		ids := add(t, db, 1)
		got := rows(t, db)
		require.Len(t, got, 1)
		assert.Equal(t, []any{ids[0], agentgovernance.TopicBypassFindingOpened, uint(1)}, []any{got[0].EventID, got[0].Topic, got[0].SubjectID})
		var payload agentgovernance.BypassFindingV1
		require.NoError(t, json.Unmarshal([]byte(got[0].Payload), &payload))
		assert.Equal(t, ids[0], payload.EventID)

		require.Error(t, Add(db, "cost.anomaly.opened", 1, t0, func(string) any { return nil }), "another package's topic")
	})
}

func TestPublish_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		c := &clock{t0.Add(time.Hour)}
		ids := add(t, db, eventoutbox.Batch+5)
		var first, second seen
		var origin eventbridge.Event
		o := publisher(db, "node-1", c, first.handle, second.handle, func(_ context.Context, ev eventbridge.Event) error { origin = ev; return nil })
		n, err := o.PublishPending(t.Context())
		require.NoError(t, err)
		assert.Equal(t, eventoutbox.Batch+5, n)
		assert.Equal(t, ids, first.got(), "oldest first")
		assert.Equal(t, ids, second.got())
		assert.Equal(t, []any{"node-1", eventbridge.DirLocal, agentgovernance.TopicBypassFindingOpened}, []any{origin.Origin, origin.Dir, origin.Topic})
		for _, r := range rows(t, db) {
			require.NotNil(t, r.PublishedAt)
			assert.Equal(t, []any{(*time.Time)(nil), "", 1}, []any{r.ClaimedUntil, r.LastError, r.Attempts})
		}
		n, err = o.PublishPending(t.Context())
		require.NoError(t, err)
		assert.Zero(t, n)
	})
}

// One event that fails holds up no other, and is tried again, less and less often.
func TestPublish_Failure_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		c := &clock{t0.Add(time.Hour)}
		ids := add(t, db, 3)
		broken := true
		var before seen
		after := seen{}
		failing := seen{fails: func(ev eventbridge.Event) bool { return broken && ev.ID == ids[0] }}
		o := publisher(db, "node-1", c, before.handle, failing.handle, after.handle)
		_, err := o.PublishPending(t.Context())
		require.ErrorContains(t, err, "not now")
		assert.Equal(t, ids[1:], after.got())
		r := rows(t, db)[0]
		assert.Nil(t, r.PublishedAt)
		assert.Equal(t, "not now", r.LastError)

		tries := func() int { return len(before.got()) }
		at := tries()
		n, err := o.PublishPending(t.Context())
		require.NoError(t, err, "not due yet")
		assert.Equal(t, []int{0, at}, []int{n, tries()})
		waited := time.Duration(0)
		for range 12 {
			r = rows(t, db)[0]
			wait := r.ClaimedUntil.Sub(c.t)
			assert.GreaterOrEqual(t, wait, waited)
			assert.LessOrEqual(t, wait, maxRetry)
			waited, c.t = wait, r.ClaimedUntil.Add(time.Second)
			_, err = o.PublishPending(t.Context())
			require.Error(t, err)
		}
		assert.Equal(t, maxRetry, waited)

		broken = false
		c.t = c.t.Add(maxRetry + time.Second)
		n, err = o.PublishPending(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, []string{ids[1], ids[2], ids[0]}, after.got())
		assert.Empty(t, rows(t, db)[0].LastError)
	})
}

// A replica that died while it published leaves the event to another one, under
// the same id.
func TestPublish_Crash_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		c := &clock{t0.Add(time.Hour)}
		ids := add(t, db, 1)
		require.NoError(t, db.Model(&models.GovernanceOutbox{}).Where("event_id = ?", ids[0]).
			Updates(map[string]any{"claimed_by": "node-0", "claimed_until": c.t.Add(eventoutbox.Claim)}).Error)
		var s seen
		o := publisher(db, "node-1", c, s.handle)
		n, err := o.PublishPending(t.Context())
		require.NoError(t, err)
		assert.Zero(t, n)
		c.t = c.t.Add(eventoutbox.Claim + time.Second)
		n, err = o.PublishPending(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, ids, s.got())
	})
}

// Two replicas that both think they lead publish each event once.
func TestPublish_Replicas_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		ids := add(t, db, 40)
		var s seen
		var wg sync.WaitGroup
		for _, node := range []string{"node-1", "node-2"} {
			o := publisher(db, node, &clock{t0.Add(time.Hour)}, s.handle)
			wg.Go(func() {
				_, err := o.PublishPending(t.Context())
				assert.NoError(t, err)
			})
		}
		wg.Wait()
		assert.ElementsMatch(t, ids, s.got())
	})
}

// A handler that is slower than the claim fails after another replica took the
// event: what that one wrote stays. A handler can tell how long it has.
func TestPublish_Slow_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		c := &clock{t0.Add(time.Hour)}
		add(t, db, 1)
		until := c.t.Add(eventoutbox.Claim + time.Hour)
		o := publisher(db, "node-1", c, func(ctx context.Context, ev eventbridge.Event) error {
			deadline, ok := ctx.Deadline()
			assert.True(t, ok)
			assert.Less(t, time.Until(deadline), eventoutbox.Claim)
			require.NoError(t, db.Model(&models.GovernanceOutbox{}).Where("event_id = ?", ev.ID).
				Updates(map[string]any{"claimed_by": "node-2", "claimed_until": until}).Error)
			return errors.New("too late")
		})
		_, err := o.PublishPending(t.Context())
		require.Error(t, err)
		r := rows(t, db)[0]
		assert.Equal(t, "node-2", r.ClaimedBy)
		assert.True(t, r.ClaimedUntil.Equal(until), r.ClaimedUntil)
		assert.Empty(t, r.LastError)
	})
}

// Two replicas have the event after a claim ran out. If one of them publishes it,
// it is published, whichever finishes last.
func TestPublish_TwoReplicas_Postgres(t *testing.T) {
	published := func(t *testing.T, db *gorm.DB, at time.Time) {
		r := rows(t, db)[0]
		require.NotNil(t, r.PublishedAt)
		assert.True(t, r.PublishedAt.Equal(at), r.PublishedAt)
		assert.Nil(t, r.ClaimedUntil)
		assert.Empty(t, r.LastError)
	}
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		c := &clock{t0.Add(time.Hour)}
		add(t, db, 1)
		other := publisher(db, "node-2", c, func(context.Context, eventbridge.Event) error { return errors.New("node-2 failed") })
		o := publisher(db, "node-1", c, func(ctx context.Context, _ eventbridge.Event) error {
			c.t = c.t.Add(2 * eventoutbox.Claim)
			_, err := other.PublishPending(ctx)
			assert.ErrorContains(t, err, "node-2 failed")
			assert.Equal(t, "node-2 failed", rows(t, db)[0].LastError)
			return nil
		})
		n, err := o.PublishPending(t.Context())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		published(t, db, c.t)
	})
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		c := &clock{t0.Add(time.Hour)}
		add(t, db, 1)
		var at time.Time
		// The claim of node-1 has run out, node-2 has the event, and node-1 finishes.
		o := publisher(db, "node-2", c, func(_ context.Context, ev eventbridge.Event) error {
			at = c.t
			require.NoError(t, db.Model(&models.GovernanceOutbox{}).Where("event_id = ?", ev.ID).
				Updates(map[string]any{"published_at": at.UTC(), "claimed_until": nil, "last_error": ""}).Error)
			return errors.New("node-2 failed")
		})
		_, err := o.PublishPending(t.Context())
		require.ErrorContains(t, err, "node-2 failed")
		published(t, db, at)
	})
}

func TestPrune_Postgres(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *gorm.DB) {
		c := &clock{t0.Add(100 * 24 * time.Hour)}
		ids := add(t, db, 3)
		for i, age := range []time.Duration{eventoutbox.Retention + time.Hour, eventoutbox.Retention - time.Hour} {
			require.NoError(t, db.Model(&models.GovernanceOutbox{}).Where("event_id = ?", ids[i]).Update("published_at", c.t.Add(-age)).Error)
		}
		n, err := publisher(db, "node-1", c).Prune(t.Context())
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
		left := rows(t, db)
		require.Len(t, left, 2, "one is not published, however old")
		assert.Equal(t, ids[1:], []string{left[0].EventID, left[1].EventID})
	})
}

func TestStart(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	require.NoError(t, db.AutoMigrate(&models.GovernanceOutbox{}))
	ids := add(t, db, 1)
	var idle, s seen
	follower := publisher(db, "node-2", &clock{t0.Add(time.Hour)}, idle.handle)
	follower.isLeader = func() bool { return false }
	follower.pass(t.Context())
	assert.Empty(t, idle.got(), "only the leader publishes")

	o := publisher(db, "node-1", &clock{t0.Add(time.Hour)}, s.handle)
	o.Start()
	require.Eventually(t, func() bool { return len(s.got()) == 1 }, 4*time.Second, 10*time.Millisecond)
	o.Stop()
	assert.Equal(t, ids, s.got())
	New(db, "node-3").Stop() // never started
}

func TestToBus(t *testing.T) {
	require.Error(t, ToBus(nil)(t.Context(), eventbridge.Event{}))
	bus := eventbridge.NewBus()
	got := make(chan eventbridge.Event, 1)
	sub := bus.Subscribe(agentgovernance.TopicBypassFindingOpened, func(ev eventbridge.Event) { got <- ev })
	defer bus.Unsubscribe(sub)
	require.NoError(t, ToBus(bus)(t.Context(), eventbridge.Event{ID: "e1", Topic: agentgovernance.TopicBypassFindingOpened}))
	select {
	case ev := <-got:
		assert.Equal(t, "e1", ev.ID)
	case <-time.After(time.Second):
		t.Fatal("not delivered")
	}
}
