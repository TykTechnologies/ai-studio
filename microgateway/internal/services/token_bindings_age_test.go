package services

import (
	"context"
	"fmt"
	"maps"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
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
	defer func(d time.Duration) { hubListRetryMin = d }(hubListRetryMin)
	hubListRetryMin = 10 * time.Millisecond
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		e := newSwitchedOffEdge(t, db, true)
		e.restart(t)
		waitStored(t, e.store.lists)
		stored := func() time.Time {
			t.Helper()
			var row database.SyncState
			require.NoError(t, db.Where("topic = ?", tokenBindingsTopic).Limit(1).Find(&row).Error)
			return row.LastSyncAt.UTC()
		}
		confirm := func(at time.Time) {
			t.Helper()
			e.store.confirmAt(at)
			assert.NoError(t, e.store.tooOld(at), "confirmed at once")
			waitTaken(t, e.store.lists)
		}
		first := time.Now().UTC().Truncate(time.Second)
		confirm(first)
		require.Equal(t, first, stored())
		confirm(first.Add(30 * time.Second))
		assert.Equal(t, first, stored(), "at most once a minute")

		var failing atomic.Value // the table whose writes fail
		failing.Store("")
		var hold atomic.Pointer[chan struct{}]
		var held atomic.Bool // a write has waited for hold
		fail := func(tx *gorm.DB) {
			if tx.Statement.Table != failing.Load() {
				return
			}
			if c := hold.Load(); c != nil {
				held.Store(true)
				<-*c
				return
			}
			_ = tx.AddError(context.DeadlineExceeded)
		}
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:age", fail))
		require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:age", fail))
		lists := func(status string) *pb.TokenBindingTable {
			l := agentsList(switchedOffBot(e.bot, status))
			l.AgentStatusSet = true
			if status == models.AgentStatusSuspended {
				l.SuspendedAgentApps = []uint32{e.bot}
			}
			return l
		}
		at, client := first, 0
		for _, w := range []struct {
			table string
			apply func() error
		}{
			{"token_bindings", func() error {
				client++
				next := maps.Clone(e.store.table)
				next[tokenbinding.Key{IssuerID: 7, ClientID: fmt.Sprint("new-", client)}] = tokenbinding.Binding{AppID: e.bot}
				return e.store.Apply(tokenbinding.Full(next))
			}},
			{"token_user_links", func() error {
				client++
				return e.store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", edgeUser, 1), tokenUserLink(fmt.Sprint("new-", client), edgeUser, 1)})
			}},
			{"apps", func() error {
				// So that there is a flag to write.
				require.NoError(t, db.Exec("UPDATE apps SET agent = ? WHERE id = ?", false, e.bot).Error)
				return e.store.ApplyAgentLists(lists(models.AgentStatusActive))
			}},
			{"hub_lists", func() error {
				if client++; client%2 == 0 {
					return e.store.ApplyAgentLists(lists(models.AgentStatusActive))
				}
				return e.store.ApplyAgentLists(lists(models.AgentStatusSuspended))
			}},
		} {
			before := stored()
			failing.Store("none")
			require.NoError(t, w.apply(), w.table)
			waitStored(t, e.store.lists)
			hash := e.store.Hash()
			failing.Store(w.table)
			require.NoError(t, w.apply(), w.table)
			at = at.Add(2 * time.Minute)
			confirm(at)
			assert.Equal(t, before, stored(), "%s: not stored", w.table)
			assert.False(t, settledNow(e.store.lists), w.table)
			if w.table == "token_bindings" {
				restarted, err := NewTokenBindingStore(db)
				require.NoError(t, err)
				t.Cleanup(restarted.Close)
				assert.Equal(t, hash, restarted.Hash(), "an edge that starts now has the older table")
				assert.Equal(t, before.UnixNano(), restarted.confirmed.Load(), "with the older time")
				// The agent lists are stored by the store made last.
				agentState.mu.Lock()
				agentState.lists = e.store.lists
				agentState.mu.Unlock()
			}
			failing.Store("none")
			waitStored(t, e.store.lists)
			assert.Equal(t, before, stored(), "%s: dropped, until the next confirmation", w.table)
			confirm(at)
			assert.Equal(t, at, stored(), "%s: stored again", w.table)

			// A confirmation while the write is running waits for it.
			release := make(chan struct{})
			hold.Store(&release)
			failing.Store(w.table)
			require.NoError(t, w.apply(), w.table)
			at = at.Add(2 * time.Minute)
			e.store.confirmAt(at)
			assert.NoError(t, e.store.tooOld(at), "%s: confirmed at once", w.table)
			assert.False(t, settledNow(e.store.lists), w.table)
			close(release)
			waitStored(t, e.store.lists)
			assert.Equal(t, at, stored(), "%s: after the write", w.table)
			hold.Store(nil)
		}

		// A full table: its links are being written when the lists, which that
		// write is past, and the confirmation come. It waits for the lists too.
		release := make(chan struct{})
		held.Store(false)
		hold.Store(&release)
		failing.Store("token_user_links")
		require.NoError(t, e.store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("the-last", edgeUser, 1)}))
		require.Eventually(t, held.Load, 10*time.Second, time.Millisecond)
		for _, status := range []string{models.AgentStatusActive, models.AgentStatusSuspended} { // one of them is a change
			require.NoError(t, e.store.ApplyAgentLists(lists(status)))
		}
		at = at.Add(2 * time.Minute)
		e.store.confirmAt(at)
		close(release)
		waitStored(t, e.store.lists)
		assert.Equal(t, at, stored(), "of a full table")
		hold.Store(nil)

		// An edge that stops right after stores it too.
		at = at.Add(2 * time.Minute)
		e.store.confirmAt(at)
		e.store.Close()
		assert.Equal(t, at, stored())

		// So does one whose write in progress is cancelled at the stop, as
		// after hubTableFinishTimeout: the last write stores the change.
		e.restart(t)
		waitStored(t, e.store.lists)
		stopped, end := make(chan struct{}), make(chan struct{})
		held.Store(false)
		hold.Store(&stopped)
		failing.Store("token_user_links")
		require.NoError(t, e.store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("at-the-stop", edgeUser, 1)}))
		require.Eventually(t, held.Load, 10*time.Second, time.Millisecond)
		at = at.Add(2 * time.Minute)
		e.store.confirmAt(at)
		go func() { e.store.Close(); close(end) }()
		<-e.store.lists.stop.Done()
		e.store.lists.cancelWrites()
		close(stopped)
		<-end
		assert.Equal(t, at, stored(), "cancelled at the stop")
		hold.Store(nil)
	})
}

// waitTaken waits until a confirmation was written or dropped.
func waitTaken(t *testing.T, l *hubLists) {
	t.Helper()
	require.Eventually(t, func() bool {
		l.writeMu.Lock() // no write is running
		defer l.writeMu.Unlock()
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.last == nil
	}, 10*time.Second, time.Millisecond)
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
		t.Cleanup(s.Close)
		require.Nil(t, s.lists.sealer)
		s.SetMaxAge(time.Hour)
		assert.ErrorIs(t, s.tooOld(now), coresvc.ErrCredentialCheckUnavailable)
		s.confirmAt(now)
		assert.NoError(t, s.tooOld(now))
		s.Close()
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

// TAS-154: ServedApp, which the tokens issued for Workload Authorization
// Grants are checked with, names a bound client's App unless it is switched
// off, and past the limit (S5) cannot say, also for a client it does not hold.
func TestTokenBindingStore_ServedApp(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		s, err := NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(s.Close)
		on, off := tokenbinding.Key{IssuerID: 4, TenantID: "acme", ClientID: "agent-1"}, tokenbinding.Key{IssuerID: 4, TenantID: "acme", ClientID: "agent-2"}
		require.NoError(t, s.Apply(tokenbinding.Full(tokenbinding.Table{on: {AppID: 7}, off: {AppID: 8, Off: true}})))
		ask := func(k tokenbinding.Key) (uint32, bool, error) { return s.ServedApp(k.IssuerID, k.TenantID, k.ClientID) }
		check := func(k tokenbinding.Key, wantApp uint32, wantOK bool) {
			t.Helper()
			app, ok, err := ask(k)
			require.NoError(t, err)
			assert.Equal(t, wantApp, app)
			assert.Equal(t, wantOK, ok)
		}
		check(on, 7, true)
		check(off, 0, false)
		check(tokenbinding.Key{IssuerID: 5, TenantID: "acme", ClientID: "agent-1"}, 0, false)

		s.SetMaxAge(time.Hour)
		s.confirmAt(time.Now().Add(-2 * time.Hour))
		for _, k := range []tokenbinding.Key{on, off, {IssuerID: 9}} {
			_, ok, err := ask(k)
			assert.False(t, ok)
			assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
		}
		s.Confirm()
		check(on, 7, true)
	})
}
