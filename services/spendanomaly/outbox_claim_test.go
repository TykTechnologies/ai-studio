package spendanomaly

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type publisherFunc func(eventbridge.Event) error

func (f publisherFunc) Publish(_ context.Context, ev eventbridge.Event) error { return f(ev) }

// A slow replica that fails after its claim ran out leaves the event to the one
// that has it by then. When that one dies, the event is published once its
// claim runs out.
func TestOutboxSlowReplicaKeepsTheNextClaim_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, clk := newTestStore(db)
		id := writeEvents(t, s, db, 1)[0].EventID
		var until time.Time
		slow := newTestOutbox(db, publisherFunc(func(eventbridge.Event) error {
			// Meanwhile the claim runs out and node-2 claims the event.
			clk.t = clk.t.Add(outboxClaim + time.Second)
			until = clk.t.UTC().Add(outboxClaim)
			res := db.Model(&models.SpendAnomalyOutbox{}).Where("event_id = ? AND claimed_until < ?", id, clk.t.UTC()).
				Updates(map[string]any{"claimed_by": "node-2", "claimed_until": until})
			require.NoError(t, res.Error)
			require.EqualValues(t, 1, res.RowsAffected)
			return errors.New("too slow")
		}), clk)
		_, err := slow.PublishPending(context.Background())
		require.ErrorContains(t, err, "too slow")
		row := outbox(t, db)[0]
		assert.Equal(t, "node-2", row.ClaimedBy)
		require.NotNil(t, row.ClaimedUntil, "not released")
		assert.True(t, row.ClaimedUntil.Equal(until), row.ClaimedUntil)
		assert.Empty(t, row.LastError)
		assert.Nil(t, row.PublishedAt)

		pub := &fakePublisher{}
		next := newTestOutbox(db, pub, clk)
		n, err := next.PublishPending(context.Background())
		require.NoError(t, err)
		assert.Zero(t, n, "node-2 has it")
		clk.t = clk.t.Add(outboxClaim + time.Second)
		n, err = next.PublishPending(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Equal(t, []string{id}, pub.ids())
	})
}
