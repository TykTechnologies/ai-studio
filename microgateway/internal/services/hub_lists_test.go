package services

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func keepLists(t *testing.T, db *gorm.DB) *hubLists {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // a :memory: database is one connection's, and writes run in the background
	require.NoError(t, PersistAppliedSnapshots(db, snapshotTestKey))
	t.Cleanup(func() { snapshotSealers.Delete(dbKey(db)) })
	l := newHubLists(db)
	require.NotNil(t, l)
	t.Cleanup(l.close)
	return l
}

func suspendedList(ids ...uint32) *pb.TokenBindingTable {
	return &pb.TokenBindingTable{SuspendedAgentApps: ids, AgentStatusSet: true}
}

func storedSuspended(t *testing.T, l *hubLists) []uint32 {
	t.Helper()
	msg := &pb.TokenBindingTable{}
	_, err := l.load(hubListSuspendedAgents, msg)
	require.NoError(t, err)
	return msg.SuspendedAgentApps
}

// failWrites makes writes of hub_lists fail until the returned func is
// called, and counts those that reach the database.
func failWrites(t *testing.T, db *gorm.DB) (writes func() int, recover func()) {
	t.Helper()
	fail, n := make(chan struct{}), make(chan struct{}, 1000)
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:hub_lists", func(tx *gorm.DB) {
		if tx.Statement.Table != "hub_lists" {
			return
		}
		n <- struct{}{}
		select {
		case <-fail:
		default:
			_ = tx.AddError(errors.New("no room"))
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:hub_lists") })
	return func() int { return len(n) }, func() { close(fail) }
}

func TestHubLists_StoredAndLoaded(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		l := keepLists(t, db)
		found, err := l.load(hubListSuspendedAgents, &pb.TokenBindingTable{})
		require.NoError(t, err, "no row is no error")
		assert.False(t, found)
		writes, recover := failWrites(t, db)
		recover()
		require.NoError(t, l.put(hubListSuspendedAgents, suspendedList(7, 9)))
		require.NoError(t, l.put(hubListSuspendedAgents, suspendedList(7, 9)))
		require.NoError(t, l.put(hubListAgents, &pb.TokenBindingTable{AgentsSet: true}))
		assert.Equal(t, 2, writes(), "an unchanged list is not written again; a row per kind")

		again := newHubLists(db)
		t.Cleanup(again.close)
		assert.Equal(t, []uint32{7, 9}, storedSuspended(t, again))
		require.NoError(t, again.put(hubListSuspendedAgents, suspendedList(7, 9)))
		assert.Equal(t, 2, writes(), "nor after a restart")

		var row database.HubList
		require.NoError(t, db.First(&row, "kind = ?", hubListSuspendedAgents).Error)
		for name, change := range map[string]map[string]any{
			"data": {"data": append([]byte{1}, row.Data[1:]...)}, "time": {"stored_at": row.StoredAt.Add(-time.Hour)}, "hash": {"hash": "x"},
		} {
			require.NoError(t, db.Model(&database.HubList{}).Where("kind = ?", row.Kind).Updates(change).Error)
			_, err := again.load(hubListSuspendedAgents, &pb.TokenBindingTable{})
			assert.Error(t, err, "%s changed in the database", name)
			require.NoError(t, db.Save(&row).Error)
		}
		// Another kind's row in its place.
		var agents database.HubList
		require.NoError(t, db.First(&agents, "kind = ?", hubListAgents).Error)
		require.NoError(t, db.Model(&database.HubList{}).Where("kind = ?", hubListSuspendedAgents).
			Updates(map[string]any{"data": agents.Data, "hash": agents.Hash, "stored_at": agents.StoredAt}).Error)
		_, err = again.load(hubListSuspendedAgents, &pb.TokenBindingTable{})
		assert.Error(t, err)
		require.NoError(t, db.Save(&row).Error)

		require.NoError(t, PersistAppliedSnapshots(db, "another-key-another-key-another!"))
		other := newHubLists(db)
		t.Cleanup(other.close)
		_, err = other.load(hubListSuspendedAgents, &pb.TokenBindingTable{})
		assert.ErrorContains(t, err, "ENCRYPTION_KEY")
	})
}

// A failed write is repeated until it succeeds, with the latest list, and
// the suspension holds meanwhile.
func TestHubLists_FailedWriteIsRepeated(t *testing.T) {
	resetAgents(t)
	defer func(d time.Duration) { hubListRetryMin = d }(hubListRetryMin)
	hubListRetryMin = 10 * time.Millisecond
	db := setupEdgeSyncTestDB(t)
	keepLists(t, db)
	store := restartEdge(t, db)
	installAgentApps([]*pb.AgentAppConfig{agentCfg(7, models.AgentStatusActive, ""), agentCfg(9, models.AgentStatusActive, "")})
	writes, recover := failWrites(t, db)

	require.Error(t, store.ApplyAgentStatus(true, []uint32{7}))
	assert.NotNil(t, suspendedAgentApp(7), "used though not stored")
	require.Error(t, store.ApplyAgentStatus(true, []uint32{9}))
	assert.NotNil(t, suspendedAgentApp(9))
	assert.Nil(t, suspendedAgentApp(7))
	before := writes()
	require.Eventually(t, func() bool { return writes() > before }, 5*time.Second, 5*time.Millisecond, "repeated without a new list")
	recover()
	read := newHubLists(db)
	t.Cleanup(read.close)
	require.Eventually(t, func() bool {
		s := storedSuspended(t, read)
		return len(s) == 1 && s[0] == 9
	}, 5*time.Second, 10*time.Millisecond, "the latest list, not the first that failed")
	require.Eventually(t, func() bool {
		store.lists.mu.Lock()
		defer store.lists.mu.Unlock()
		return !store.lists.retrying
	}, 5*time.Second, 10*time.Millisecond, "the background writes end")
	settled := writes()
	time.Sleep(100 * time.Millisecond)
	assert.Equal(t, settled, writes())
}

func workload(id string) agentregistry.Request {
	return agentregistry.Request{Identity: &authidentity.IdentityContext{AppID: 99, CredentialType: authidentity.CredentialSVIDJWT,
		Actor: &authidentity.Principal{ID: id, Verification: authidentity.VerificationVerified}}}
}

// What the control plane last sent holds after a restart without it, over
// an older snapshot: entries with their bindings (a SPIFFE ID here; the
// other ways in are covered through the gateway, tests/integration), the
// ones sent with an App, and a suspension stored in only one of the lists
// (a crash between the two).
func TestAgentsRestoredAfterARestart(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		keepLists(t, db)
		store := restartEdge(t, db)
		spiffe := agentCfg(10, models.AgentStatusSuspended, "")
		spiffe.Bindings = []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: "spiffe://x/bot"}}
		require.NoError(t, store.ApplyAgentStatus(true, []uint32{10}))
		require.NoError(t, store.ApplyAgents(true, []*pb.AgentAppConfig{spiffe, agentCfg(11, models.AgentStatusActive, "jwt")}))
		sent := pbApp(12, "sent", true)
		sent.Agent = agentCfg(12, models.AgentStatusActive, "delegated")
		require.NoError(t, storePulledApp(db, sent))
		// The next suspension is stored in the first list only.
		require.NoError(t, store.lists.put(hubListSuspendedAgents, suspendedList(10, 11)))
		read := newHubLists(db)
		t.Cleanup(read.close)
		require.Eventually(t, func() bool {
			found, err := read.load(hubListSentAgents, &pb.TokenBindingTable{})
			return err == nil && found
		}, 5*time.Second, 10*time.Millisecond)

		snapshot := agentCfg(10, models.AgentStatusActive, "")
		snapshot.Bindings = spiffe.Bindings
		for _, order := range []string{"store first", "snapshot first"} {
			ForgetAgents()
			if order == "snapshot first" {
				installAgentApps([]*pb.AgentAppConfig{snapshot, agentCfg(11, models.AgentStatusActive, "")})
			}
			again, err := NewTokenBindingStore(db)
			require.NoError(t, err)
			t.Cleanup(again.Close)
			installAgentApps([]*pb.AgentAppConfig{snapshot, agentCfg(11, models.AgentStatusActive, "")})
			r := InstalledAgents()
			_, err = r.Resolve(workload("spiffe://x/bot"))
			var ie *authidentity.Error
			require.ErrorAs(t, err, &ie, order)
			assert.Equal(t, authidentity.ErrAgentSuspended, ie.Code, order)
			assert.False(t, r.Agent(11).Usable(), "%s: suspended in the suspended list only", order)
			assert.EqualValues(t, "jwt", r.Agent(11).MinAssurance, order)
			require.NotNil(t, r.Agent(12), order)
			assert.EqualValues(t, "delegated", r.Agent(12).MinAssurance, order)
		}
	})
}

// An older control plane, which sends neither or only the suspended list:
// its silence clears nothing, and a suspended list it sends decides, in
// memory and after a restart.
func TestAgentListsNoLongerSent(t *testing.T) {
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	keepLists(t, db)
	store := restartEdge(t, db)
	require.NoError(t, store.ApplyAgentStatus(true, []uint32{10}))
	require.NoError(t, store.ApplyAgents(true, []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusSuspended, "", "ten"), agentCfg(11, models.AgentStatusActive, "", "eleven")}))
	check := func(when string, ten, eleven bool) {
		t.Helper()
		assert.Equal(t, ten, boundAgent("ten").Usable(), when)
		assert.Equal(t, eleven, boundAgent("eleven").Usable(), when)
	}
	silent := func() {
		t.Helper()
		require.NoError(t, store.ApplyAgentStatus(false, nil))
		require.NoError(t, store.ApplyAgents(false, nil))
	}
	silent()
	check("neither list", false, true)
	assert.Empty(t, AgentsHash())
	installAgentApps([]*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, "jwt")})
	check("its snapshot does not reactivate", false, true)
	assert.EqualValues(t, "jwt", InstalledAgents().Agent(10).MinAssurance, "its snapshot's entry is used otherwise")

	require.NoError(t, store.ApplyAgentStatus(true, []uint32{11}))
	require.NoError(t, store.ApplyAgents(false, nil))
	check("the suspended list alone", true, false)
	store = restartEdge(t, db)
	check("the suspended list alone, then a restart", true, false)
}

// Lists that cannot be read: agents, and any token with an actor, cannot be
// checked until the control plane sends a list. No list stored (an upgrade)
// is not that.
func TestUnreadableAgentLists(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		keepLists(t, db)
		restartEdge(t, db)
		_, err := InstalledAgents().Resolve(workload("spiffe://x/any"))
		require.NoError(t, err, "nothing stored: as before")

		for _, kind := range []string{hubListAgents, hubListSuspendedAgents} {
			require.NoError(t, db.Create(&database.HubList{Kind: kind, Hash: "x", StoredAt: time.Now(), Data: []byte("damaged")}).Error)
			store := restartEdge(t, db)
			installAgentApps([]*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, ""), agentCfg(11, models.AgentStatusSuspended, "")})
			r := InstalledAgents()
			assert.True(t, r.Unresolved(10), kind)
			_, err = r.Resolve(workload("spiffe://x/any"))
			assert.ErrorIs(t, err, agentregistry.ErrUnresolved, kind)
			_, err = r.Resolve(agentregistry.Request{Identity: &authidentity.IdentityContext{AppID: 99}})
			assert.NoError(t, err, "%s: an ordinary App without an actor", kind)
			assert.NotNil(t, suspendedAgentApp(11), "%s: one the snapshot has suspended is refused as such", kind)
			require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{})))
			assert.True(t, InstalledAgents().Unresolved(10), "%s: a table without a list clears nothing", kind)

			require.NoError(t, store.ApplyAgentStatus(true, nil))
			require.NoError(t, store.ApplyAgents(true, []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, "")}))
			assert.False(t, InstalledAgents().Unresolved(10), kind)
			restartEdge(t, db)
			assert.False(t, InstalledAgents().Unresolved(10), "%s: replaced by the control plane's", kind)
			require.NoError(t, db.Where("1 = 1").Delete(&database.HubList{}).Error)
		}
	})
}
