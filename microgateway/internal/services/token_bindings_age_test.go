package services

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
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
					for _, token := range append(tokens, "certificate", "certificate and token") {
						var err error
						jwts, chain := e.a.validator, certFor(t, switchedOffSPIFFE)
						switch token {
						case "certificate":
							e.a.validator = &certStub{}
							_, err = e.a.AuthenticateCertificate(context.Background(), chain, EndpointTokenAuthSetting{})
						case "certificate and token":
							e.a.validator = certUserValidator{}
							_, err = e.a.AuthenticateCertificateAndToken(context.Background(), chain, "Bearer cc:bot-client", EndpointTokenAuthSetting{})
						default:
							_, err = e.auth(token)
						}
						e.a.validator = jwts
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

		// The marks follow the writes: a write that fails sets its own.
		var failing atomic.Value // the table whose writes fail
		failing.Store("")
		fail := func(tx *gorm.DB) {
			if tx.Statement.Table == failing.Load() {
				_ = tx.AddError(context.DeadlineExceeded)
			}
		}
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:age", fail))
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:age", fail))
		lists := agentsList(switchedOffBot(e.bot, models.AgentStatusSuspended))
		lists.AgentStatusSet, lists.SuspendedAgentApps = true, []uint32{e.bot}
		// So that there is a flag to write.
		require.NoError(t, db.Model(&database.App{}).Where("id = ?", e.bot).UpdateColumn("agent", false).Error)
		for _, w := range []struct {
			table string
			mark  *bool // the agent lists' background write holds the time back too
			apply func() error
		}{
			{"token_user_links", &e.store.linksUnstored, func() error {
				return e.store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1)})
			}},
			{"apps", &e.store.flagsUnstored, func() error { return e.store.ApplyAgentLists(lists) }},
		} {
			failing.Store(w.table)
			require.Error(t, w.apply(), w.table)
			assert.True(t, *w.mark, w.table)
			before := stored()
			at = at.Add(2 * time.Minute)
			e.store.confirmAt(at)
			assert.Equal(t, before, stored(), w.table)
			failing.Store("")
			require.NoError(t, w.apply(), w.table)
			assert.False(t, *w.mark, w.table)
			require.Eventually(t, func() bool { e.store.confirmAt(at); return stored().Equal(at) }, 10*time.Second, 10*time.Millisecond, "%s: stored again", w.table)
		}

		// The agent lists are stored in the background. While that fails, an
		// agent is suspended here and not yet in the rows.
		require.NoError(t, e.store.ApplyAgentLists(agentsList(switchedOffBot(e.bot, models.AgentStatusActive))))
		require.Eventually(t, func() bool { return e.store.lists.allStored() }, 10*time.Second, 10*time.Millisecond)
		failing.Store("hub_lists")
		require.NoError(t, e.store.ApplyAgentLists(lists))
		before := stored()
		at = at.Add(2 * time.Minute)
		e.store.confirmAt(at)
		assert.Equal(t, before, stored(), "agent lists")
		failing.Store("")
		require.NoError(t, e.store.ApplyAgentLists(lists))
		require.Eventually(t, func() bool { e.store.confirmAt(at); return stored().Equal(at) }, 10*time.Second, 10*time.Millisecond, "agent lists: stored again")
	})
}

// The clock is set back. A confirmation that is further ahead than clocks may
// differ says nothing about the table's age, in a running edge and in one
// that starts. The next confirmation counts, and is stored at once, so that a
// restart does not find the time from the future.
func TestTokenBindingStore_ConfirmationInTheFuture(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		e := newSwitchedOffEdge(t, db, true)
		now := time.Now().UTC().Truncate(time.Second)
		restart := func() {
			e.restart(t)
			e.store.SetMaxAge(24 * time.Hour)
		}
		restart()
		e.store.confirmAt(now)
		for _, when := range []string{"running", "restarted"} {
			assert.NoError(t, e.store.tooOld(now.Add(-controlContactSkew)), when)
			assert.ErrorIs(t, e.store.tooOld(now.Add(-controlContactSkew-time.Second)), coresvc.ErrCredentialCheckUnavailable, when)
			restart()
		}
		e.store.confirmAt(now) // stored; then the clock is set back while the edge runs
		back := now.Add(-time.Hour)
		for range 2 { // the second is within a minute of the first
			e.store.confirmAt(back)
			assert.NoError(t, e.store.tooOld(back))
		}
		restart()
		assert.NoError(t, e.store.tooOld(back))
		assert.ErrorIs(t, e.store.tooOld(back.Add(24*time.Hour+time.Second)), coresvc.ErrCredentialCheckUnavailable)
	})
}

// A stored time that was changed in the database counts as none, and so does
// one of another row or of before ENCRYPTION_KEY was changed. The next
// confirmation replaces it.
func TestTokenBindingStore_ConfirmationNotAuthentic(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		e := newSwitchedOffEdge(t, db, true)
		now := time.Now().UTC().Truncate(time.Second)
		key := e.store.lists.sealer.contactKey
		for name, tc := range map[string]struct {
			tag    uint64
			served bool
		}{
			"its own":       {controlContactTag(key, tokenBindingsTopic, now), true},
			"another time":  {controlContactTag(key, tokenBindingsTopic, now.Add(-time.Hour)), false},
			"another row's": {controlContactTag(key, controlContactTopic, now), false},
			"without a tag": {0, false},
			"another key":   {controlContactTag([]byte("another key"), tokenBindingsTopic, now), false},
		} {
			require.NoError(t, db.Where("topic = ?", tokenBindingsTopic).Delete(&database.SyncState{}).Error)
			require.NoError(t, db.Create(&database.SyncState{Topic: tokenBindingsTopic, LastSyncAt: now, SequenceNumber: tc.tag}).Error)
			e.restart(t)
			e.store.SetMaxAge(24 * time.Hour)
			assert.Equal(t, tc.served, e.store.tooOld(now) == nil, name)
			e.store.confirmAt(now.Add(time.Second))
			assert.NoError(t, e.store.tooOld(now), name)
			e.restart(t)
			e.store.SetMaxAge(24 * time.Hour)
			assert.NoError(t, e.store.tooOld(now), "%s: stored again", name)
		}
	})
}

// Without a key nothing is stored, and a confirmation counts until the
// restart.
func TestTokenBindingStore_ConfirmationWithoutAKey(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	now := time.Now()
	// Of a time when there was a key.
	require.NoError(t, db.Create(&database.SyncState{Topic: tokenBindingsTopic, LastSyncAt: now, SequenceNumber: 1}).Error)
	for range 2 {
		s, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		require.Nil(t, s.lists)
		s.SetMaxAge(time.Hour)
		assert.ErrorIs(t, s.tooOld(now), coresvc.ErrCredentialCheckUnavailable)
		s.confirmAt(now)
		assert.NoError(t, s.tooOld(now))
	}
}

// The time is stored often enough for the limit to mean something after a
// restart.
func TestTokenBindingStore_ConfirmationSaveInterval(t *testing.T) {
	for limit, want := range map[time.Duration]time.Duration{0: time.Minute, 24 * time.Hour: time.Minute, 5 * time.Minute: 30 * time.Second, 3 * time.Second: 300 * time.Millisecond} {
		s := &TokenBindingStore{maxAge: limit}
		assert.Equal(t, want, s.saveInterval(), "%s", limit)
	}
}
