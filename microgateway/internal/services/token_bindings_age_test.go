package services

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-84 znqr.430: past EDGE_CREDENTIAL_SYNC_MAX_AGE since the control plane
// last confirmed the binding table, every token looked up in it is a
// retryable 503, with and without full credential sync and also by an edge
// restarted during the outage; served again once it is confirmed.
func TestTokenAuthenticator_BindingTableTooOld(t *testing.T) {
	for name, synced := range map[string]bool{"with full credential sync": true, "without": false} {
		t.Run(name, func(t *testing.T) {
			forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
				e := newSwitchedOffEdge(t, db, synced)
				tokens := []string{"cc:bound-cli", "user:alice:bound-cli", "cc:bot-client", "act:alice:chat-ui:support-bot", "svid"}
				now := time.Now().UTC().Truncate(time.Second)
				start := func(limit time.Duration) {
					e.restart(t)
					e.store.SetMaxAge(limit)
					e.a.now = func() time.Time { return now }
				}
				check := func(served bool, when string) {
					t.Helper()
					for _, token := range tokens {
						_, err := e.auth(token)
						if served {
							assert.NoError(t, err, "%s: %s", when, token)
						} else {
							assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "%s: %s", when, token)
						}
					}
				}

				start(24 * time.Hour)
				check(false, "never confirmed")
				confirmed := now
				e.store.confirmAt(confirmed)
				check(true, "confirmed")
				for _, restarted := range []bool{false, true} {
					now = confirmed.Add(24 * time.Hour)
					if restarted {
						start(24 * time.Hour)
					}
					check(true, "at the limit")
					now = now.Add(time.Second)
					check(false, "past the limit")
					_, err := e.auth("cc:stranger")
					assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable, "an unknown client may be a new one")
				}
				start(0)
				check(true, "no limit")
				start(24 * time.Hour)
				e.store.confirmAt(now)
				check(true, "confirmed again")
			})
		})
	}
}

// The stored time is of what is stored. While a change is in use but not
// stored, a confirmation is not stored either, so a restart does not take
// the older table for a fresh one. It is written at most once a minute.
func TestTokenBindingStore_ConfirmationIsOfWhatIsStored(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		e := newSwitchedOffEdge(t, db, true)
		e.restart(t)
		stored := func() time.Time {
			t.Helper()
			var row database.SyncState
			require.NoError(t, db.Where("topic = ?", tokenBindingsTopic).Limit(1).Find(&row).Error)
			return row.LastSyncAt.UTC()
		}
		first := time.Now().UTC().Truncate(time.Second)
		e.store.confirmAt(first)
		require.Equal(t, first, stored())
		e.store.confirmAt(first.Add(30 * time.Second))
		assert.Equal(t, first, stored(), "at most once a minute")

		at := first
		for part, unstored := range map[string]*bool{"table": &e.store.unstored, "links": &e.store.linksUnstored, "agent flags": &e.store.flagsUnstored} {
			*unstored = true
			before := stored()
			at = at.Add(2 * time.Minute)
			e.store.confirmAt(at)
			assert.Equal(t, before, stored(), part)
			assert.NoError(t, e.store.tooOld(at), "%s: in use, and confirmed", part)
			*unstored = false
			e.store.confirmAt(at)
			assert.Equal(t, at, stored(), "%s: stored again", part)
		}

		// The flags follow the writes.
		breakWrites := func(table string) (restore func()) {
			fail := func(tx *gorm.DB) {
				if tx.Statement.Table == table {
					_ = tx.AddError(context.DeadlineExceeded)
				}
			}
			require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:age", fail))
			return func() { require.NoError(t, db.Callback().Create().Remove("test:age")) }
		}
		restore := breakWrites("token_user_links")
		require.Error(t, e.store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
		restore()
		assert.True(t, e.store.linksUnstored)
		require.NoError(t, e.store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)}))
		assert.False(t, e.store.linksUnstored)
	})
}
