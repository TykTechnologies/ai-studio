package spendanomaly

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePublisher records events and fails while down returns true.
type fakePublisher struct {
	mu   sync.Mutex
	down func() bool
	got  []eventbridge.Event
}

func (p *fakePublisher) Publish(_ context.Context, ev eventbridge.Event) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.down != nil && p.down() {
		return errors.New("bus unavailable")
	}
	p.got = append(p.got, ev)
	return nil
}

func (p *fakePublisher) ids() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.got))
	for i, ev := range p.got {
		out[i] = ev.ID
	}
	return out
}

// writeEvents opens n anomalies (one per App) and returns the outbox rows.
func writeEvents(t *testing.T, s *Store, db *gorm.DB, n int) []models.SpendAnomalyOutbox {
	t.Helper()
	for i := 0; i < n; i++ {
		h := t0.Add(time.Duration(i) * time.Hour)
		scope := Scope{Type: ScopeApp, ID: uint(100 + i)}
		require.NoError(t, s.Apply(context.Background(), hourly(h, []Candidate{breach(scope, TypeHourly, hourWindow(h), 10000)})))
	}
	rows := outbox(t, db)
	require.Len(t, rows, n)
	return rows
}

func newTestOutbox(db *gorm.DB, pub Publisher, clk *testClock) *Outbox {
	o := NewOutbox(db, pub, "node-1", nil)
	o.now = clk.now
	return o
}

// The publisher fails for 10 fake minutes, then recovers: every event is
// delivered exactly once, in order, with its event_id and DirLocal (EC-27).
func TestOutboxRecoversAfterPublisherOutage_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		rows := writeEvents(t, s, db, 5)
		outageEnds := clk.t.Add(10 * time.Minute)
		pub := &fakePublisher{down: func() bool { return clk.t.Before(outageEnds) }}
		o := newTestOutbox(db, pub, clk)

		for i := 0; i < 40; i++ { // 20 fake minutes of 30 s passes
			_, err := o.PublishPending(context.Background())
			if clk.t.Before(outageEnds) {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			clk.t = clk.t.Add(30 * time.Second)
		}
		want := make([]string, len(rows))
		for i, r := range rows {
			want[i] = r.EventID
		}
		assert.Equal(t, want, pub.ids(), "each event once, in write order")
		for _, ev := range pub.got {
			assert.Equal(t, eventbridge.DirLocal, ev.Dir)
			assert.Equal(t, "node-1", ev.Origin)
			assert.Equal(t, TopicOpened, ev.Topic)
		}
		for _, r := range outbox(t, db) {
			require.NotNil(t, r.PublishedAt)
			assert.Nil(t, r.ClaimedUntil)
			assert.Empty(t, r.LastError)
			assert.GreaterOrEqual(t, r.Attempts, 1)
		}
		backlog, err := o.Backlog(context.Background())
		require.NoError(t, err)
		assert.Zero(t, backlog)
	})
}

// A crash between publishing and marking the event published publishes the
// same event_id again once the claim runs out; a consumer deduplicating on
// the ID applies it once (EC-27).
func TestOutboxRepublishesSameEventIDAfterCrash_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		rows := writeEvents(t, s, db, 1)
		pub := &fakePublisher{}
		o := newTestOutbox(db, pub, clk)

		// The crash: published, then the replica died before marking it.
		require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("event_id = ?", rows[0].EventID).
			Updates(map[string]any{"claimed_by": "node-0", "claimed_until": clk.t.Add(outboxClaim)}).Error)
		require.NoError(t, pub.Publish(context.Background(), eventbridge.Event{ID: rows[0].EventID, Topic: rows[0].Topic}))

		n, err := o.PublishPending(context.Background())
		require.NoError(t, err)
		assert.Zero(t, n, "the claim still holds")

		clk.t = clk.t.Add(outboxClaim + time.Second)
		n, err = o.PublishPending(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, []string{rows[0].EventID, rows[0].EventID}, pub.ids())

		applied := map[string]int{}
		for _, id := range pub.ids() {
			if applied[id] == 0 {
				applied[id]++
			}
		}
		assert.Equal(t, map[string]int{rows[0].EventID: 1}, applied)

		n, err = o.PublishPending(context.Background())
		require.NoError(t, err)
		assert.Zero(t, n, "published events are not published again")
	})
}

// Published events are pruned after 14 days; pending ones are kept.
func TestOutboxPrune_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		rows := writeEvents(t, s, db, 3)
		old, recent := clk.t.Add(-15*24*time.Hour), clk.t.Add(-13*24*time.Hour)
		require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("event_id = ?", rows[0].EventID).Update("published_at", old).Error)
		require.NoError(t, db.Model(&models.SpendAnomalyOutbox{}).Where("event_id = ?", rows[1].EventID).Update("published_at", recent).Error)
		o := newTestOutbox(db, &fakePublisher{}, clk)
		n, err := o.Prune(context.Background())
		require.NoError(t, err)
		assert.Equal(t, int64(1), n)
		left := outbox(t, db)
		require.Len(t, left, 2)
		backlog, err := o.Backlog(context.Background())
		require.NoError(t, err)
		assert.Equal(t, int64(1), backlog)
	})
}

// A pass publishes and prunes on the leader only; Start publishes when the
// lifecycle nudges it, and Stop ends it.
func TestOutboxPassAndStart_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		writeEvents(t, s, db, 1)
		<-s.Written()
		down := true
		pub := &fakePublisher{down: func() bool { return down }}
		o := newTestOutbox(db, pub, clk)
		var backlog []int64
		o.setBacklog = func(_ context.Context, n int64) { backlog = append(backlog, n) }
		leader := false
		o.isLeader = func() bool { return leader }
		o.pass(context.Background())
		assert.Empty(t, pub.ids(), "not the leader")
		assert.Equal(t, []int64{0}, backlog, "a replica that is not the leader reports no backlog")

		leader = true
		o.pass(context.Background())
		assert.Equal(t, []int64{0, 1}, backlog, "the event is still pending while the bus is down")

		// Demoted while the event is pending: the old count is not kept.
		leader = false
		o.pass(context.Background())
		assert.Equal(t, []int64{0, 1, 0}, backlog)

		leader, down = true, false
		o.pass(context.Background())
		assert.Len(t, pub.ids(), 1)
		assert.Equal(t, []int64{0, 1, 0, 0}, backlog)
		assert.Equal(t, clk.t, o.lastPrune)

		// Started with real time: a nudge publishes without waiting for the poll.
		live := NewOutbox(db, pub, "node-1", s.Written())
		live.isLeader = func() bool { return true }
		live.Start()
		defer live.Stop()
		h := t0.Add(5 * time.Hour)
		require.NoError(t, s.Apply(context.Background(), hourly(h, []Candidate{breach(app7, TypeHourly, hourWindow(h), 10000)})))
		require.Eventually(t, func() bool { return len(pub.ids()) == 2 }, 4*time.Second, 10*time.Millisecond)
	})
}

func TestBusPublisher(t *testing.T) {
	require.Error(t, BusPublisher{}.Publish(context.Background(), eventbridge.Event{}))

	bus := eventbridge.NewBus()
	got := make(chan eventbridge.Event, 1)
	sub := bus.Subscribe(TopicOpened, func(ev eventbridge.Event) { got <- ev })
	defer bus.Unsubscribe(sub)
	require.NoError(t, BusPublisher{Bus: bus}.Publish(context.Background(), eventbridge.Event{ID: "e1", Topic: TopicOpened}))
	select {
	case ev := <-got:
		assert.Equal(t, "e1", ev.ID)
	case <-time.After(time.Second):
		t.Fatal("not delivered")
	}
}
