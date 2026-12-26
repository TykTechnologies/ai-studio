package services

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// resetAgents forgets every agent this process holds, as a restart does,
// now and when the test ends.
func resetAgents(t *testing.T) {
	t.Helper()
	ForgetAgents()
	t.Cleanup(ForgetAgents)
}

func agentCfg(id uint32, status, minAssurance string, clients ...string) *pb.AgentAppConfig {
	c := &pb.AgentAppConfig{AppId: id, Name: "agent", Status: status, MinAssurance: minAssurance}
	for _, client := range clients {
		c.Bindings = append(c.Bindings, &pb.AgentBindingConfig{Kind: models.AppBindingTokenClient, IssuerId: 1, Value: client})
	}
	return c
}

// hubTime is the database's clock of a test's control plane: each message
// and snapshot below is read a second after the last.
var hubTime = time.Unix(1_800_000_000, 0)

func nextHubTime() time.Time {
	hubTime = hubTime.Add(time.Second)
	return hubTime
}

// The messages a control plane sends its agent lists with: one of the two
// (a delta), and a full table without either.
func suspendedList(ids ...uint32) *pb.TokenBindingTable {
	return &pb.TokenBindingTable{SuspendedAgentApps: ids, AgentStatusSet: true, ReadAt: timestamppb.New(nextHubTime())}
}

func agentsList(cfgs ...*pb.AgentAppConfig) *pb.TokenBindingTable {
	return &pb.TokenBindingTable{Agents: cfgs, AgentsSet: true, ReadAt: timestamppb.New(nextHubTime())}
}

func noLists() *pb.TokenBindingTable { return &pb.TokenBindingTable{Full: true} }

// tellNoAgents is the first message of a control plane that sends no agents:
// from then on, a verified actor that is not known as an agent is none.
func tellNoAgents(t *testing.T, store *TokenBindingStore) {
	t.Helper()
	require.NoError(t, store.ApplyAgentLists(noLists()))
	t.Cleanup(ForgetAgents)
}

// holdSnapshotAgents applies a new snapshot with cfgs.
func holdSnapshotAgents(cfgs []*pb.AgentAppConfig) {
	installAgentApps(cfgs, nextHubTime(), time.Time{})
}

func boundAgent(client string) *agentregistry.Agent {
	return InstalledAgents().Bound(agentregistry.Key{Kind: models.AppBindingTokenClient, IssuerID: 1, Value: client})
}

// .299: the agent Apps pushed with the token binding table are used before
// the snapshot's, App by App, so an agent is served with its minimum
// assurance, or refused as suspended, before anybody pushes the
// configuration; when the list is no longer sent (an older control plane) the
// next snapshot's are used before it, with the suspended list over them, and
// an agent only the last list has stays one.
func TestPushedAgentsBeforeTheSnapshots(t *testing.T) {
	resetAgents(t)
	holdSnapshotAgents([]*pb.AgentAppConfig{
		agentCfg(10, models.AgentStatusActive, "", "moved"),
		agentCfg(11, models.AgentStatusActive, "", "eleven"),
		agentCfg(12, models.AgentStatusActive, "", "twelve"),
	})
	installAgentLists(suspendedList(12))
	list := []*pb.AgentAppConfig{
		agentCfg(10, models.AgentStatusActive, "jwt"),
		agentCfg(11, models.AgentStatusSuspended, "", "eleven"),
		agentCfg(20, models.AgentStatusActive, "delegated", "moved"),
	}
	installAgentLists(agentsList(list...))
	r := InstalledAgents()
	assert.EqualValues(t, "jwt", r.Agent(10).MinAssurance, "live, whatever the snapshot says")
	assert.False(t, r.Agent(11).Usable(), "suspended by its own status, though not on the suspended list")
	assert.NotNil(t, suspendedAgentApp(11))
	require.NotNil(t, r.Agent(20), "not in the snapshot")
	assert.EqualValues(t, "delegated", r.Agent(20).MinAssurance)
	require.NotNil(t, boundAgent("moved"))
	assert.EqualValues(t, 20, boundAgent("moved").AppID, "a binding moved to another agent")
	assert.False(t, r.Agent(12).Usable(), "not pushed: the snapshot's entry, with the suspended list")
	assert.Equal(t, tokenbinding.AgentsHash(list), AgentsHash())

	// .318: the suspended list alone (a namespace no longer licensed)
	// suspends a pushed agent and reactivates none.
	installAgentLists(suspendedList(10, 12))
	r = InstalledAgents()
	assert.False(t, r.Agent(10).Usable(), "suspended by the list")
	assert.False(t, r.Agent(11).Usable(), "not reactivated by it")
	assert.True(t, r.Agent(20).Usable())
	assert.Equal(t, models.AgentStatusActive, list[0].Status, "the list passed in is not changed")
	installAgentLists(suspendedList(12))
	assert.True(t, InstalledAgents().Agent(10).Usable())

	// Not sent any more: held, and used first until a snapshot is applied.
	notSent := suspendedList(12)
	notSent.Full = true
	installAgentLists(notSent)
	assert.Empty(t, AgentsHash())
	assert.EqualValues(t, "jwt", InstalledAgents().Agent(10).MinAssurance, "newer than the snapshot")
	assert.EqualValues(t, 20, boundAgent("moved").AppID)
	holdSnapshotAgents([]*pb.AgentAppConfig{
		agentCfg(10, models.AgentStatusActive, "delegated", "moved"),
		agentCfg(11, models.AgentStatusActive, "", "eleven"),
		agentCfg(12, models.AgentStatusActive, "", "twelve"),
	})
	r = InstalledAgents()
	assert.EqualValues(t, "delegated", r.Agent(10).MinAssurance)
	assert.True(t, r.Agent(11).Usable())
	assert.False(t, r.Agent(12).Usable())
	assert.NotNil(t, r.Agent(20), "an agent only the last list has stays one")
	assert.EqualValues(t, 10, boundAgent("moved").AppID)
}

// An agent sent with its App (a client or key resolved before the table
// lists it) is enforced at once: a suspension it carries is newer than the
// suspended list, and the list the control plane pushes next replaces it.
func TestSentAgentUntilTheTableListsIt(t *testing.T) {
	resetAgents(t)
	installAgentLists(suspendedList())
	installAgentLists(agentsList())
	app := func(id uint32, a *pb.AgentAppConfig) *pb.AppConfig { return &pb.AppConfig{Id: id, Agent: a} }
	noteSentAgents(app(10, agentCfg(10, models.AgentStatusActive, "jwt")), app(11, agentCfg(11, models.AgentStatusSuspended, "")), app(12, nil), nil)
	r := InstalledAgents()
	assert.EqualValues(t, "jwt", r.Agent(10).MinAssurance)
	assert.False(t, r.Agent(11).Usable())
	assert.False(t, r.IsAgent(12))

	installAgentLists(agentsList(agentCfg(10, models.AgentStatusActive, "delegated"), agentCfg(11, models.AgentStatusActive, "")))
	noteSentAgents(app(10, agentCfg(10, models.AgentStatusActive, "")))
	r = InstalledAgents()
	assert.EqualValues(t, "delegated", r.Agent(10).MinAssurance, "the table's entry wins")
	assert.True(t, r.Agent(11).Usable(), "reactivated")

	installAgentLists(agentsList())
	assert.False(t, InstalledAgents().IsAgent(10), "the table no longer lists it")
}

// A list without an App that was sent with its entry: read before the App
// was an agent while the entry is new, and after the App was deleted or
// moved when it is not.
func TestSentAgentThePushedListsLeaveOut(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		store := restartEdge(t, db)
		pull := func() {
			t.Helper()
			app := pbApp(10, "agent", true)
			app.Agent = agentCfg(10, models.AgentStatusActive, "jwt")
			require.NoError(t, storePulledApp(db, app))
		}
		age := func(by time.Duration) {
			agentState.mu.Lock()
			defer agentState.mu.Unlock()
			a := agentState.sent[10]
			require.NotNil(t, a.cfg)
			a.at = a.at.Add(-by)
			agentState.sent[10] = a
		}
		pull()
		for range 2 { // two that were on their way
			require.NoError(t, store.ApplyAgentLists(agentsList()))
			require.NotNil(t, InstalledAgents().Agent(10))
			assert.EqualValues(t, "jwt", InstalledAgents().Agent(10).MinAssurance)
			waitStored(t, store.lists)
			assert.True(t, agentFlag(t, db, 10))
		}

		age(sentAgentMinAge)
		pull() // sent again: as new, though the entry is the same
		require.NoError(t, store.ApplyAgentLists(agentsList()))
		assert.NotNil(t, InstalledAgents().Agent(10))

		age(sentAgentMinAge)
		require.NoError(t, store.ApplyAgentLists(noLists()))
		assert.NotNil(t, InstalledAgents().Agent(10), "a control plane that sends no list says nothing about it")
		require.NoError(t, store.ApplyAgentLists(agentsList()))
		assert.False(t, InstalledAgents().IsAgent(10))
		waitStored(t, store.lists)
		assert.False(t, agentFlag(t, db, 10))
	})
}

// The same entry sent again (with every credential sync, say) does not
// rebuild the registry.
func TestSentAgentAgainUnchanged(t *testing.T) {
	resetAgents(t)
	app := func() *pb.AppConfig {
		return &pb.AppConfig{Id: 10, Agent: agentCfg(10, models.AgentStatusActive, "jwt")}
	}
	noteSentAgents(app())
	before := InstalledAgents()
	noteSentAgents(app())
	assert.Same(t, before, InstalledAgents())
	changed := app()
	changed.Agent.MinAssurance = "delegated"
	noteSentAgents(changed)
	assert.EqualValues(t, "delegated", InstalledAgents().Agent(10).MinAssurance)
}

// The control plane may push a list it read before the snapshot the edge
// has: the snapshot is the newer then, whichever came last. The suspended
// list still suspends, and a list read after the snapshot is used first.
func TestSnapshotTakenAfterThePushedListWasRead(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		active, suspended := models.AgentStatusActive, models.AgentStatusSuspended
		read := time.Now().Add(-time.Minute)
		list := []*pb.AgentAppConfig{
			agentCfg(10, active, "", "unbound", "moved", "kept"),
			agentCfg(11, active, ""),
			agentCfg(12, active, ""),
			agentCfg(20, active, "jwt", "only-listed", "taken"),
		}
		lists := func(at time.Time, suspended ...uint32) *pb.TokenBindingTable {
			return &pb.TokenBindingTable{SuspendedAgentApps: suspended, AgentStatusSet: true, Agents: list, AgentsSet: true, ReadAt: timestamppb.New(at)}
		}
		for _, order := range []string{"list first", "snapshot first"} {
			for _, newer := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, snapshot newer %t", order, newer), func(t *testing.T) {
					resetAgents(t)
					store := restartEdge(t, db)
					snap := exceptionSnapshot()
					snap.Version = t.Name() // applied, not skipped as the last one
					snap.ReadAt = timestamppb.New(read)
					if newer {
						snap.ReadAt = timestamppb.New(read.Add(time.Second))
					}
					for _, id := range []uint32{10, 11, 12, 13} {
						snap.Apps = append(snap.Apps, pbApp(id, "agent", true))
					}
					snap.AgentApps = []*pb.AgentAppConfig{
						agentCfg(10, active, "attested", "kept"),
						agentCfg(11, suspended, "", "moved", "taken"),
						agentCfg(12, active, ""),
						agentCfg(13, active, ""),
					}
					steps := []func(){
						func() {
							require.NoError(t, store.ApplyAgentLists(lists(read, 12)))
						},
						func() { require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snap)) },
					}
					if order == "snapshot first" {
						slices.Reverse(steps)
					}
					for _, step := range steps {
						step()
					}
					r := InstalledAgents()
					assert.False(t, r.Agent(12).Usable(), "the suspended list suspends either way")
					require.NotNil(t, r.Agent(20))
					assert.EqualValues(t, 20, boundAgent("only-listed").AppID)
					require.NotNil(t, r.Agent(13), "an agent only the snapshot has")
					if !newer {
						assert.Empty(t, r.Agent(10).MinAssurance)
						assert.True(t, r.Agent(11).Usable())
						assert.EqualValues(t, 10, boundAgent("unbound").AppID)
						assert.EqualValues(t, 10, boundAgent("moved").AppID)
						return
					}
					assert.EqualValues(t, "attested", r.Agent(10).MinAssurance)
					assert.False(t, r.Agent(11).Usable(), "suspended since the list was read")
					assert.Nil(t, boundAgent("unbound"))
					assert.EqualValues(t, 11, boundAgent("moved").AppID)
					assert.EqualValues(t, 11, boundAgent("taken").AppID)
					assert.EqualValues(t, 10, boundAgent("kept").AppID)
					waitStored(t, store.lists)
					assert.True(t, agentFlag(t, db, 13), "a list from before it was an agent")

					// The next list is the newer again.
					require.NoError(t, store.ApplyAgentLists(lists(read.Add(2*time.Second))))
					assert.Empty(t, InstalledAgents().Agent(10).MinAssurance)
					assert.True(t, InstalledAgents().Agent(12).Usable())
					assert.EqualValues(t, 10, boundAgent("moved").AppID)
				})
			}
		}
	})
}

// While a newer snapshot is used before a list, the edge reports the list's
// hash only when the two say the same (.346).
func TestAgentHashesWhileTheSnapshotIsNewer(t *testing.T) {
	resetAgents(t)
	active, suspended := models.AgentStatusActive, models.AgentStatusSuspended
	at := time.Now()
	list := []*pb.AgentAppConfig{agentCfg(10, active, "", "bot"), agentCfg(11, suspended, "")}
	push := func(at time.Time) {
		msg := &pb.TokenBindingTable{SuspendedAgentApps: []uint32{11}, AgentStatusSet: true, Agents: list, AgentsSet: true}
		if !at.IsZero() {
			msg.ReadAt = timestamppb.New(at)
		}
		installAgentLists(msg)
	}
	push(at)
	agentsHash, statusHash := AgentsHash(), AgentStatusHash()
	require.NotEmpty(t, agentsHash)
	check := func(when, wantAgents, wantStatus string) {
		t.Helper()
		assert.Equal(t, wantAgents, AgentsHash(), when)
		assert.Equal(t, wantStatus, AgentStatusHash(), when)
	}
	installAgentApps(list, at.Add(time.Second), time.Time{})
	check("the same agents", agentsHash, statusHash)
	installAgentApps([]*pb.AgentAppConfig{agentCfg(10, active, ""), agentCfg(11, suspended, "")}, at.Add(time.Second), time.Time{})
	check("another binding", "", statusHash)
	installAgentApps([]*pb.AgentAppConfig{agentCfg(10, suspended, "", "bot"), agentCfg(11, suspended, "")}, at.Add(time.Second), time.Time{})
	check("another suspended", "", "")
	push(at.Add(500 * time.Millisecond))
	check("a list read before the snapshot", "", "")
	push(at.Add(2 * time.Second))
	check("a list read after it", agentsHash, statusHash)
	assert.True(t, InstalledAgents().Agent(10).Usable())

	// A list that does not say when it was read (an older replica, during an
	// upgrade) is used first.
	push(time.Time{})
	installAgentApps([]*pb.AgentAppConfig{agentCfg(10, suspended, "")}, at.Add(time.Hour), time.Time{})
	check("no read time", agentsHash, statusHash)
	assert.True(t, InstalledAgents().Agent(10).Usable())
	assert.NotNil(t, boundAgent("bot"))
}

// The replica that took the snapshot has its clock 5 s ahead: the snapshot
// still has a binding that a list read after it has not. Only the
// database's times count, so the binding is gone, and stays gone, though the
// hub never sends the list again (its hash is the one the edge holds).
func TestSnapshotFromAReplicaWithItsClockAhead(t *testing.T) {
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	store := restartEdge(t, db)
	now := time.Now()
	snap := exceptionSnapshot()
	snap.SnapshotTime, snap.ReadAt = timestamppb.New(now.Add(5*time.Second)), timestamppb.New(now)
	snap.Apps = []*pb.AppConfig{pbApp(10, "agent", true)}
	snap.AgentApps = []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, "", "unbound")}
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snap))
	require.NotNil(t, boundAgent("unbound"))

	list := []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, "")}
	require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Agents: list, AgentsSet: true, ReadAt: timestamppb.New(now.Add(time.Second))}))
	assert.Nil(t, boundAgent("unbound"))
	assert.Equal(t, tokenbinding.AgentsHash(list), AgentsHash(), "the hub sees no difference")
	require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{AgentStatusSet: true, ReadAt: timestamppb.New(now.Add(2 * time.Second))})) // what every delta carries
	snap.Version += "-again"
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snap))
	assert.Nil(t, boundAgent("unbound"), "the same snapshot delivered again")

	// A time that is missing or the same: the list.
	for _, at := range []*timestamppb.Timestamp{nil, timestamppb.New(now.Add(time.Second))} {
		snap.Version += "-again"
		snap.ReadAt = at
		require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snap))
		assert.Nil(t, boundAgent("unbound"), "%v", at)
	}
}

func agentFlag(t *testing.T, db *gorm.DB, id uint) bool {
	t.Helper()
	var app database.App
	require.NoError(t, db.Unscoped().First(&app, id).Error)
	return app.Agent
}

// restartEdge is a process start with db: nothing in memory, then the token
// binding store, as the gateway opens it.
func restartEdge(t *testing.T, db *gorm.DB) *TokenBindingStore {
	t.Helper()
	ForgetAgents()
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	return store
}

// An edge restarted without its control plane knows which Apps are agents
// (apps.agent), and refuses one it has no entry for (Unresolved) instead of
// serving it as an ordinary App.
func TestAgentFlagOutlivesARestart(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		// Three ways an agent App reaches the edge's store.
		snap := exceptionSnapshot()
		snap.Apps = []*pb.AppConfig{pbApp(13, "snapshot", true)}
		snap.AgentApps = []*pb.AgentAppConfig{agentCfg(13, models.AgentStatusActive, "")}
		require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snap))
		a10, a11 := pbApp(10, "pulled", true), pbApp(11, "synced", true)
		a10.Agent, a11.Agent = agentCfg(10, models.AgentStatusActive, "jwt"), agentCfg(11, models.AgentStatusActive, "")
		require.NoError(t, storePulledApp(db, a10))
		require.NoError(t, storeApps(db, []*pb.AppConfig{a11, pbApp(12, "ordinary", true)}))

		restartEdge(t, db)
		r := InstalledAgents()
		for _, id := range []uint{10, 11, 13} {
			assert.True(t, r.Unresolved(id), "App %d", id)
		}
		assert.False(t, r.IsAgent(12))

		// The control plane is back: its table has the entries.
		store := restartEdge(t, db)
		require.NoError(t, store.ApplyAgentLists(agentsList(agentCfg(10, models.AgentStatusActive, "jwt"), agentCfg(13, models.AgentStatusActive, ""))))
		r = InstalledAgents()
		assert.NotNil(t, r.Agent(10))
		assert.False(t, r.IsAgent(11), "it says App 11 is no agent")
		waitStored(t, store.lists)
		assert.True(t, agentFlag(t, db, 10))
		assert.False(t, agentFlag(t, db, 11))
		assert.True(t, agentFlag(t, db, 13))
	})
}

// Only a control plane that lists the agents clears the flag: one that says
// nothing (older) leaves it, through a snapshot, a credential sync, an App
// sent again and a full table without a list.
func TestAgentFlagKeptWithAnOlderControlPlane(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		app := pbApp(10, "agent", true)
		app.Agent = agentCfg(10, models.AgentStatusActive, "")
		require.NoError(t, storePulledApp(db, app))
		require.True(t, agentFlag(t, db, 10))
		old := func(name string) *pb.AppConfig {
			a := proto.Clone(app).(*pb.AppConfig)
			a.Agent, a.Name, a.UpdatedAt = nil, name, timestamppb.New(time.Now().Add(time.Minute))
			return a
		}

		require.NoError(t, storePulledApp(db, old("pulled again")))
		assert.True(t, agentFlag(t, db, 10), "sent again")
		require.NoError(t, storeApps(db, []*pb.AppConfig{old("synced")}))
		assert.True(t, agentFlag(t, db, 10), "credential sync")
		snap := exceptionSnapshot()
		snap.Apps = []*pb.AppConfig{old("in the snapshot")}
		require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snap))
		assert.True(t, agentFlag(t, db, 10), "snapshot")
		store := restartEdge(t, db)
		require.NoError(t, store.ApplyAgentLists(noLists()))
		require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{})))
		assert.True(t, agentFlag(t, db, 10), "a full table without a list")
		assert.True(t, InstalledAgents().Unresolved(10))
	})
}

// Rows stored before the upgrade hold the default (no agent): the first
// snapshot that lists the agents, and the first table, set the flag, and
// neither moves updated_at, which the credential sync compares.
func TestAgentFlagSetOnRowsFromBeforeTheUpgrade(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		seed := func() time.Time {
			t.Helper()
			for _, id := range []uint32{10, 11} {
				require.NoError(t, storePulledApp(db, pbApp(id, "before", true)))
			}
			require.NoError(t, setAgentAppFlags(db, []uint32{10}, false))
			require.False(t, agentFlag(t, db, 10))
			return readApp(t, db, 10).UpdatedAt
		}

		before := seed()
		store := restartEdge(t, db)
		require.NoError(t, store.ApplyAgentLists(agentsList(agentCfg(10, models.AgentStatusActive, ""))))
		waitStored(t, store.lists)
		assert.True(t, agentFlag(t, db, 10), "the first table")
		assert.False(t, agentFlag(t, db, 11))
		assert.True(t, before.Equal(readApp(t, db, 10).UpdatedAt))

		seed()
		snap := exceptionSnapshot()
		snap.Apps = []*pb.AppConfig{pbApp(10, "before", true), pbApp(11, "before", true)}
		snap.AgentApps = []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, "")}
		require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snap))
		assert.True(t, agentFlag(t, db, 10), "the first snapshot")
		assert.False(t, agentFlag(t, db, 11))
	})
}

// The control plane upgraded before the edge: the older edge stored the App
// and a fingerprint of all that was sent, but had no column for the flag.
// The upgraded edge's next sync sets it, though the App has not changed.
func TestAgentFlagSetOnAnAppTheSyncHasNotSeenChange(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		app := pbApp(10, "agent", true)
		app.Agent = agentCfg(10, models.AgentStatusActive, "")
		require.NoError(t, storeApps(db, []*pb.AppConfig{app}))
		require.NoError(t, setAgentAppFlags(db, []uint32{10}, false)) // as the older edge left it
		before := readApp(t, db, 10)
		restartEdge(t, db)
		require.NoError(t, storeApps(db, []*pb.AppConfig{proto.Clone(app).(*pb.AppConfig)}))
		assert.True(t, agentFlag(t, db, 10))
		assert.Equal(t, before, readApp(t, db, 10), "nothing else is written")
		restartEdge(t, db)
		assert.True(t, InstalledAgents().Unresolved(10), "known after a restart without the control plane")
	})
}

// An agent App stored on demand or by the credential sync has its entry at
// once, without a table: it is held to its minimum assurance, not served
// as an ordinary App.
func TestStoredAgentAppHasItsEntryAtOnce(t *testing.T) {
	for name, store := range map[string]func(*gorm.DB, *pb.AppConfig) error{
		"pulled": storePulledApp,
		"synced": func(db *gorm.DB, app *pb.AppConfig) error { return storeApps(db, []*pb.AppConfig{app}) },
	} {
		t.Run(name, func(t *testing.T) {
			resetAgents(t)
			db := setupEdgeSyncTestDB(t)
			app := pbApp(10, "agent", true)
			app.Agent = agentCfg(10, models.AgentStatusActive, "jwt")
			require.NoError(t, store(db, app))
			got := InstalledAgents().Agent(10)
			require.NotNil(t, got)
			assert.EqualValues(t, "jwt", got.MinAssurance)
			assert.False(t, InstalledAgents().Unresolved(10))
		})
	}
}

// More agents than one statement carries.
func TestStoreAgentAppFlags_Batches(t *testing.T) {
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	n := agentFlagBatch + 3
	apps, cfgs := make([]database.App, n), make([]*pb.AgentAppConfig, n)
	for i := range apps {
		apps[i].ID, apps[i].Name = uint(i+1), "a"
		cfgs[i] = agentCfg(uint32(i+1), models.AgentStatusActive, "")
	}
	require.NoError(t, db.CreateInBatches(apps, 100).Error)
	store := restartEdge(t, db)
	require.NoError(t, store.ApplyAgentLists(agentsList(cfgs...)))
	waitStored(t, store.lists)
	flagged, err := loadAgentFlags(db)
	require.NoError(t, err)
	assert.Len(t, flagged, n)
	require.NoError(t, store.ApplyAgentLists(agentsList(cfgs[:2]...)))
	waitStored(t, store.lists)
	flagged, err = loadAgentFlags(db)
	require.NoError(t, err)
	slices.Sort(flagged)
	assert.Equal(t, []uint32{1, 2}, flagged)
}

// A list that cannot be stored is used all the same.
func TestApplyAgents_UsedWhenNotStored(t *testing.T) {
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	store := restartEdge(t, db)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	require.NoError(t, store.ApplyAgentLists(agentsList(agentCfg(10, models.AgentStatusSuspended, ""))))
	assert.NotNil(t, suspendedAgentApp(10))
}

// Which subjects an agent may assert comes with every way its entry reaches
// the edge. In particular an App sent while an old list is held takes the
// permission away again.
func TestAgentSubjectAssertionFollowsTheNewestEntry(t *testing.T) {
	resetAgents(t)
	entry := func(may bool, pattern string) *pb.AgentAppConfig {
		c := agentCfg(10, models.AgentStatusActive, "", "ten")
		c.MayAssertSubject, c.AssertSubjectPattern = may, pattern
		return c
	}
	check := func(when string, may bool, pattern string) {
		t.Helper()
		a := InstalledAgents().Agent(10)
		require.NotNil(t, a, when)
		assert.Equal(t, may, a.MayAssertSubject, when)
		assert.Equal(t, pattern, a.SubjectPattern, when)
	}
	installAgentApps([]*pb.AgentAppConfig{entry(true, "*@snapshot.example")}, nextHubTime(), time.Time{})
	check("snapshot", true, "*@snapshot.example")

	db := setupEdgeSyncTestDB(t)
	store := restartEdge(t, db)
	apply := func(msg *pb.TokenBindingTable) {
		t.Helper()
		msg.Full, msg.AgentStatusSet, msg.ReadAt = true, true, timestamppb.New(nextHubTime())
		require.NoError(t, store.ApplyAgentLists(msg))
	}
	apply(&pb.TokenBindingTable{Agents: []*pb.AgentAppConfig{entry(true, "*@list.example")}, AgentsSet: true})
	check("list", true, "*@list.example")
	apply(&pb.TokenBindingTable{}) // the list is not sent any more: it is held
	check("held list", true, "*@list.example")
	noteSentAgents(&pb.AppConfig{Id: 10, Agent: entry(false, "")})
	check("App sent since", false, "")
}
