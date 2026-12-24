package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

func keepLists(t *testing.T, db *gorm.DB) *hubLists {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // a :memory: database is one connection's, and writes run in the background
	require.NoError(t, PersistAppliedSnapshots(db, snapshotTestKey))
	t.Cleanup(func() { snapshotSealers.Delete(dbKey(db)) })
	l := newHubLists(db, "")
	require.NotNil(t, l)
	t.Cleanup(l.close)
	return l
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

// waitStored waits until l's latest lists are stored and its writes ended.
func waitStored(t *testing.T, l *hubLists) {
	t.Helper()
	require.Eventually(t, func() bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		return !l.retrying && l.settledLocked()
	}, 10*time.Second, time.Millisecond)
}

// settledNow reports whether everything put or stored so far is written.
func settledNow(l *hubLists) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.settledLocked()
}

func TestHubLists_StoredAndLoaded(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		l := keepLists(t, db)
		found, err := l.load(hubListSuspendedAgents, &pb.TokenBindingTable{})
		require.NoError(t, err, "no row is no error")
		assert.False(t, found)
		writes, recover := failWrites(t, db)
		recover()
		list := suspendedList(7, 9)
		l.put(map[string]proto.Message{hubListSuspendedAgents: list})
		waitStored(t, l)
		l.put(map[string]proto.Message{hubListSuspendedAgents: list})
		l.put(map[string]proto.Message{hubListAgents: &pb.TokenBindingTable{AgentsSet: true}})
		waitStored(t, l)
		assert.Equal(t, 2, writes(), "an unchanged list is not written again; a row per kind")

		again := newHubLists(db, "")
		t.Cleanup(again.close)
		assert.Equal(t, []uint32{7, 9}, storedSuspended(t, again))
		again.put(map[string]proto.Message{hubListSuspendedAgents: list})
		waitStored(t, again)
		assert.Equal(t, 2, writes(), "nor after a restart")

		var row database.HubList
		require.NoError(t, db.First(&row, "kind = ?", hubListSuspendedAgents).Error)
		for name, change := range map[string]map[string]any{
			"data": {"data": append([]byte{row.Data[0] ^ 1}, row.Data[1:]...)}, "time": {"stored_at": row.StoredAt.Add(-time.Hour)}, "hash": {"hash": "x"},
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

		// Another namespace's list is none, and gives way to this one's. Its
		// row passed off as this one's does not decrypt.
		eu := newHubLists(db, "eu")
		t.Cleanup(eu.close)
		found, err = eu.load(hubListSuspendedAgents, &pb.TokenBindingTable{})
		require.NoError(t, err)
		assert.False(t, found, "another namespace's list")
		require.NoError(t, db.Model(&database.HubList{}).Where("kind = ?", row.Kind).Update("namespace", "eu").Error)
		_, err = eu.load(hubListSuspendedAgents, &pb.TokenBindingTable{})
		assert.Error(t, err, "the namespace changed in the database")
		require.NoError(t, db.Save(&row).Error)
		eu.put(map[string]proto.Message{hubListSuspendedAgents: list})
		waitStored(t, eu)
		assert.Equal(t, []uint32{7, 9}, storedSuspended(t, eu), "the same list, stored for this namespace")
		require.NoError(t, db.Save(&row).Error)

		require.NoError(t, PersistAppliedSnapshots(db, "another-key-another-key-another!"))
		other := newHubLists(db, "")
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
	holdSnapshotAgents([]*pb.AgentAppConfig{agentCfg(7, models.AgentStatusActive, ""), agentCfg(9, models.AgentStatusActive, "")})
	writes, recover := failWrites(t, db)

	require.NoError(t, store.ApplyAgentLists(suspendedList(7)))
	assert.NotNil(t, suspendedAgentApp(7), "used though not stored")
	require.NoError(t, store.ApplyAgentLists(suspendedList(9)))
	assert.NotNil(t, suspendedAgentApp(9))
	assert.Nil(t, suspendedAgentApp(7))
	before := writes()
	require.Eventually(t, func() bool { return writes() > before }, 5*time.Second, 5*time.Millisecond, "repeated without a new list")
	recover()
	read := newHubLists(db, "")
	t.Cleanup(read.close)
	require.Eventually(t, func() bool {
		s := storedSuspended(t, read)
		return len(s) == 1 && s[0] == 9
	}, 5*time.Second, 10*time.Millisecond, "the latest list, not the first that failed")
	waitStored(t, store.lists)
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
		require.NoError(t, store.ApplyAgentLists(suspendedList(10)))
		require.NoError(t, store.ApplyAgentLists(agentsList(spiffe, agentCfg(11, models.AgentStatusActive, "jwt"))))
		sent := pbApp(12, "sent", true)
		sent.Agent = agentCfg(12, models.AgentStatusActive, "delegated")
		require.NoError(t, storePulledApp(db, sent))
		// The next suspension is stored in the first list only.
		store.lists.put(map[string]proto.Message{hubListSuspendedAgents: suspendedList(10, 11)})
		read := newHubLists(db, "")
		t.Cleanup(read.close)
		require.Eventually(t, func() bool {
			found, err := read.load(hubListSentAgents, &pb.TokenBindingTable{})
			return err == nil && found
		}, 5*time.Second, 10*time.Millisecond)

		snapshot := agentCfg(10, models.AgentStatusActive, "")
		snapshot.Bindings = spiffe.Bindings
		older := func() {
			installAgentApps([]*pb.AgentAppConfig{snapshot, agentCfg(11, models.AgentStatusActive, "")}, time.Unix(1, 0), time.Time{})
		}
		for _, order := range []string{"store first", "snapshot first"} {
			ForgetAgents()
			if order == "snapshot first" {
				older()
			}
			again, err := NewTokenBindingStore(db)
			require.NoError(t, err)
			t.Cleanup(again.Close)
			older()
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

// A suspension holds while its write still waits for the database, here a
// SQLite file another connection has locked for writing.
func TestSuspensionDoesNotWaitForTheDatabase(t *testing.T) {
	resetAgents(t)
	dsn := "file:" + filepath.Join(t.TempDir(), "edge.db") + "?_journal_mode=WAL&_busy_timeout=5000"
	open := func() *gorm.DB {
		db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		require.NoError(t, err)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { _ = sqlDB.Close() })
		return db
	}
	db := open()
	require.NoError(t, database.Migrate(db))
	keepLists(t, db)
	store := restartEdge(t, db)
	holdSnapshotAgents([]*pb.AgentAppConfig{agentCfg(7, models.AgentStatusActive, ""), agentCfg(8, models.AgentStatusActive, "")})
	var mode string
	require.NoError(t, db.Raw("PRAGMA journal_mode").Scan(&mode).Error)
	require.Equal(t, "wal", mode)

	locker := open().Begin()
	require.NoError(t, locker.Error)
	require.NoError(t, locker.Create(&database.HubList{Kind: "lock", Hash: "x", StoredAt: time.Now(), Data: []byte("x")}).Error)
	// Neither the message nor the next one waits: each suspension is in
	// effect when its call returns.
	for id := uint32(7); id <= 8; id++ {
		start := time.Now()
		require.NoError(t, store.ApplyAgentLists(suspendedList(id)))
		assert.Less(t, time.Since(start), time.Second)
		assert.NotNil(t, suspendedAgentApp(uint(id)))
	}
	assert.Nil(t, suspendedAgentApp(7), "the second list has it no longer")
	require.Empty(t, storedSuspended(t, store.lists), "not stored yet")
	// Nor does the message's table, or its user links.
	start := time.Now()
	table := tokenbinding.Table{{IssuerID: 1, ClientID: "c1"}: {AppID: 10}}
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", 42, 1)}))
	require.NoError(t, store.Apply(tokenbinding.Delta(table, table.Hash(), tokenbinding.Table{})))
	assert.Less(t, time.Since(start), time.Second)
	_, bound := store.Lookup(1, "", "c1")
	assert.False(t, bound, "revoked at once")
	_, linked := store.LookupUser(7, "alice")
	assert.True(t, linked)

	// Both lists of a message at once, before the Apps' flags are stored.
	msg := suspendedList(7)
	msg.Agents, msg.AgentsSet = []*pb.AgentAppConfig{agentCfg(7, models.AgentStatusSuspended, ""), agentCfg(8, models.AgentStatusActive, "jwt")}, true
	done := make(chan error, 1)
	go func() { done <- store.ApplyAgentLists(msg) }()
	require.Eventually(t, func() bool { return suspendedAgentApp(7) != nil }, 2*time.Second, time.Millisecond)
	assert.EqualValues(t, "jwt", InstalledAgents().Agent(8).MinAssurance)
	require.NoError(t, locker.Rollback().Error)
	<-done
	require.Eventually(t, func() bool { return slices.Equal(storedSuspended(t, store.lists), []uint32{7}) }, 20*time.Second, 20*time.Millisecond)
}

// An edge stopped while its tables wait to be stored stores them first: a
// client revoked last stays revoked after the next start.
func TestStoppedEdgeStoresTheLatestTables(t *testing.T) {
	resetAgents(t)
	defer func(d time.Duration) { hubListRetryMin = d }(hubListRetryMin)
	hubListRetryMin = time.Hour  // only the stop writes again
	db := setupEdgeSyncTestDB(t) // without a snapshot store: the tables are stored all the same
	app := &database.App{Name: "Agent", IsActive: true}
	app.ID = 10
	require.NoError(t, db.Create(app).Error)
	store := restartEdge(t, db)
	table := tokenbinding.Table{{IssuerID: 1, ClientID: "c1"}: {AppID: 10}, {IssuerID: 1, ClientID: "c2"}: {AppID: 11}}
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
	waitStored(t, store.lists)

	var full atomic.Bool
	refused := make(chan struct{}, 100)
	full.Store(true)
	refuse := func(tx *gorm.DB) {
		if full.Load() {
			refused <- struct{}{}
			_ = tx.AddError(errors.New("no room"))
		}
	}
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:refuse", refuse))
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:refuse", refuse))
	next := tokenbinding.Table{{IssuerID: 1, ClientID: "c2"}: {AppID: 11}}
	require.NoError(t, store.Apply(tokenbinding.Delta(table, table.Hash(), next)))
	<-refused
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", 42, 1)}))
	require.NoError(t, store.ApplyAgentLists(agentsList(agentCfg(10, models.AgentStatusActive, ""))))
	full.Store(false)
	store.Close()

	again := restartEdge(t, db)
	assert.Equal(t, next.Hash(), again.Hash())
	_, ok := again.LookupUser(7, "alice")
	assert.True(t, ok)
	assert.True(t, agentFlag(t, db, 10))
}

// countRows counts the rows written and deleted from now on.
func countRows(t *testing.T, db *gorm.DB) func() int64 {
	t.Helper()
	var rows atomic.Int64
	count := func(tx *gorm.DB) { rows.Add(tx.RowsAffected) }
	require.NoError(t, db.Callback().Create().After("gorm:create").Register("test:rows", count))
	require.NoError(t, db.Callback().Delete().After("gorm:delete").Register("test:rows", count))
	return rows.Load
}

// Two processes share the edge database. One stores a table and stops; what it
// wrote is no longer so. The other never held that table, and corrects the rows
// with its next full table, also when that is the one it holds: an edge
// restarted without its control plane goes by them.
func TestFullTableCorrectsRowsOfAnotherProcess(t *testing.T) {
	left, off, plain := tokenbinding.Key{IssuerID: 1, ClientID: "left"}, tokenbinding.Key{IssuerID: 1, ClientID: "off"}, tokenbinding.Key{IssuerID: 1, ClientID: "plain"}
	same, more := tokenbinding.Key{IssuerID: 1, ClientID: "same"}, tokenbinding.Key{IssuerID: 1, ClientID: "more"}
	full := func(table tokenbinding.Table, agents ...uint32) *pb.TokenBindingTable {
		msg := tokenbinding.Full(table)
		msg.AgentApps, msg.AgentAppsSet = agents, true
		return msg
	}
	disabled := tokenUserLink("disabled", 2, 1)
	disabled.Disabled, disabled.Entitlements = true, nil
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("another table %t", changed), func(t *testing.T) {
			forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
				resetAgents(t)
				b := restartEdge(t, db)
				apply := func(s *TokenBindingStore, msg *pb.TokenBindingTable, links ...*pb.TokenUserLink) {
					t.Helper()
					require.NoError(t, s.ApplyUserLinks(true, links))
					require.NoError(t, s.Apply(msg))
					waitStored(t, s.lists)
				}
				now := tokenbinding.Table{same: {AppID: 9}, off: {AppID: 10, Off: true}, plain: {AppID: 11}}
				links := []*pb.TokenUserLink{disabled, tokenUserLink("same", 3, 1)}
				apply(b, full(now, 11), links...)
				a, err := NewTokenBindingStore(db) // not restartEdge, which stops b
				require.NoError(t, err)
				apply(a, full(tokenbinding.Table{same: {AppID: 9}, off: {AppID: 10}, plain: {AppID: 11}, left: {AppID: 12}}),
					tokenUserLink("gone", 1, 1), tokenUserLink("disabled", 2, 1), tokenUserLink("same", 3, 1))
				a.Close()

				rows, want := countRows(t, db), int64(5) // left, off, the agent flag; gone, disabled
				if changed {
					now[more] = tokenbinding.Binding{AppID: 13}
					links = append(links, tokenUserLink("more", 4, 1))
					want += 2
				}
				apply(b, full(now, 11), links...)
				assert.Equal(t, want, rows(), "only the rows that are not as they must be")
				b.Close()

				again := restartEdge(t, db)
				assert.Equal(t, now.Hash(), again.Hash())
				_, ok := again.Lookup(1, "", "left")
				assert.False(t, ok, "a removed binding")
				got, ok := again.Lookup(1, "", "off")
				assert.True(t, ok && got.Off, "switched off")
				assert.True(t, again.AgentApp(11), "an agent")
				_, ok = again.LookupUser(7, "gone")
				assert.False(t, ok, "a removed link")
				link, ok := again.LookupUser(7, "disabled")
				assert.True(t, ok && link.Disabled, "disabled")
				assert.Equal(t, b.UserLinksHash(), again.UserLinksHash())
			})
		})
	}
}

// An edge that is stopped while a table is being written has that write
// finish, or, when it is cancelled, writes the change again: never the whole
// table, which can take longer than a stop has.
func TestStoppedEdgeWritesOnlyTheChange(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled %t", cancelled), func(t *testing.T) {
			resetAgents(t)
			db := setupEdgeSyncTestDB(t)
			store := restartEdge(t, db)
			table := tokenbinding.Table{}
			links := make([]*pb.TokenUserLink, 1000)
			for i := range links {
				table[tokenbinding.Key{IssuerID: 1, ClientID: fmt.Sprint("c", i)}] = tokenbinding.Binding{AppID: 10}
				links[i] = tokenUserLink(fmt.Sprint("u", i), uint32(i+1), 1)
			}
			require.NoError(t, store.Apply(tokenbinding.Full(table)))
			require.NoError(t, store.ApplyUserLinks(true, links))
			waitStored(t, store.lists)

			rows := countRows(t, db)
			started, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:hold", func(*gorm.DB) {
				once.Do(func() { close(started); <-release })
			}))
			next := maps.Clone(table)
			revoked, off := tokenbinding.Key{IssuerID: 1, ClientID: "c1"}, tokenbinding.Key{IssuerID: 1, ClientID: "c2"}
			delete(next, revoked)
			next[off] = tokenbinding.Binding{AppID: 10, Off: true}
			require.NoError(t, store.Apply(tokenbinding.Delta(table, table.Hash(), next)))
			<-started
			disabled := slices.Clone(links)
			disabled[3] = proto.Clone(links[3]).(*pb.TokenUserLink)
			disabled[3].Disabled, disabled[3].Entitlements = true, nil // as the control plane sends it
			require.NoError(t, store.ApplyUserLinks(true, disabled))
			closed := make(chan struct{})
			go func() { store.Close(); close(closed) }()
			<-store.lists.stop.Done()
			if cancelled {
				store.lists.cancelWrites() // as after hubTableFinishTimeout
			}
			close(release)
			<-closed
			assert.LessOrEqual(t, rows(), int64(3), "two rows of the table and one link")

			again := restartEdge(t, db)
			_, ok := again.Lookup(1, "", "c1")
			assert.False(t, ok, "revoked")
			b, ok := again.Lookup(1, "", "c2")
			assert.True(t, ok && b.Off, "switched off")
			assert.Equal(t, next.Hash(), again.Hash())
			link, ok := again.LookupUser(7, "u3")
			assert.True(t, ok && link.Disabled, "disabled")
			assert.Equal(t, store.UserLinksHash(), again.UserLinksHash())
		})
	}
}

// A write of the agent flags while a snapshot is being stored is not undone
// by it.
func TestAgentFlagStoredDuringASnapshot(t *testing.T) {
	db := openPostgresSchema(t) // SQLite has one write transaction at a time
	resetAgents(t)
	store := restartEdge(t, db)
	read := time.Now()
	snapshot := func(version string) *pb.ConfigurationSnapshot {
		s := exceptionSnapshot()
		s.Version, s.ReadAt = version, timestamppb.New(read)
		s.Apps = append(s.Apps, pbApp(10, "agent", true))
		return s
	}
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot("a")))
	var once sync.Once
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:during", func(tx *gorm.DB) {
		if tx.Statement.Table != "apps" {
			return
		}
		once.Do(func() {
			list := agentsList(agentCfg(10, models.AgentStatusActive, ""))
			list.ReadAt = timestamppb.New(read.Add(time.Second))
			assert.NoError(t, store.ApplyAgentLists(list))
			waitStored(t, store.lists)
		})
	}))
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(snapshot("b")))
	assert.True(t, agentFlag(t, db, 10))
}

// The flags of a list from before a snapshot are written after the snapshot's
// Apps were stored and before its agents are in use. They are the snapshot's
// again once it is in use.
func TestAgentFlagsAfterANewerSnapshot(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		store := restartEdge(t, db)
		read := time.Now()
		list := agentsList()
		list.ReadAt = timestamppb.New(read)
		require.NoError(t, store.ApplyAgentLists(list))
		s := exceptionSnapshot()
		s.ReadAt = timestamppb.New(read.Add(time.Second))
		s.Apps = append(s.Apps, pbApp(10, "agent", true))
		s.AgentApps = []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, "")}
		require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(s))
		waitStored(t, store.lists)
		require.True(t, agentFlag(t, db, 10))

		require.NoError(t, setAgentAppFlags(db, []uint32{10}, false)) // the list's
		installAgentApps(s.AgentApps, readTime(s.ReadAt), time.Time{})
		waitStored(t, store.lists)
		assert.True(t, agentFlag(t, db, 10))
	})
}

// An edge that is stopped while a list waits to be stored stores it first:
// the next start has the suspension.
func TestStoppedEdgeStoresTheLatestLists(t *testing.T) {
	resetAgents(t)
	defer func(d time.Duration) { hubListRetryMin = d }(hubListRetryMin)
	hubListRetryMin = time.Hour // only the stop writes again
	db := setupEdgeSyncTestDB(t)
	keepLists(t, db)
	store := restartEdge(t, db)
	writes, recover := failWrites(t, db)
	require.NoError(t, store.ApplyAgentLists(suspendedList(7)))
	require.Eventually(t, func() bool { return writes() == 1 }, 5*time.Second, time.Millisecond)
	recover()
	store.Close()
	read := newHubLists(db, "")
	t.Cleanup(read.close)
	assert.Equal(t, []uint32{7}, storedSuspended(t, read))
}

// Also when the row still has the latest list while another one is being
// written over it.
func TestStoppedEdgeWaitsForAWriteInProgress(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	l := keepLists(t, db)
	latest := suspendedList(7)
	put := func(list *pb.TokenBindingTable) { l.put(map[string]proto.Message{hubListSuspendedAgents: list}) }
	put(latest)
	waitStored(t, l)
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:hold", func(tx *gorm.DB) {
		once.Do(func() { close(started); <-release })
	}))
	t.Cleanup(func() { _ = db.Callback().Create().Remove("test:hold") })
	put(suspendedList())
	<-started
	put(latest)
	closed := make(chan struct{})
	go func() { l.close(); close(closed) }()
	select {
	case <-closed:
		t.Error("closed while a list was being written")
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	<-closed
	read := newHubLists(db, "")
	t.Cleanup(read.close)
	assert.Equal(t, []uint32{7}, storedSuspended(t, read))
}

// What a control plane no longer sends is stored as such, so a restart
// without it answers the same: a snapshot applied after the list is the
// newer, and a suspension is cleared only by a control plane that says so.
// The messages are those of an older control plane, and of one that has the
// namespace unlicensed (grpc.TestAgentSuspendedAfterItsNamespaceLosesItsSlot).
func TestAgentListsNoLongerSent(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		keepLists(t, db)
		var store *TokenBindingStore
		var snapshot []*pb.AgentAppConfig
		var readAt time.Time
		restart := func() {
			store = restartEdge(t, db)
			installAgentApps(snapshot, readAt, time.Time{}) // the stored one, again
		}
		apply := func(cfgs ...*pb.AgentAppConfig) {
			snapshot, readAt = cfgs, nextHubTime()
			installAgentApps(snapshot, readAt, time.Time{})
		}
		send := func(suspended []uint32, cfgs ...*pb.AgentAppConfig) {
			t.Helper()
			require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Full: true, SuspendedAgentApps: suspended, AgentStatusSet: true, Agents: cfgs, AgentsSet: true, ReadAt: timestamppb.New(nextHubTime())}))
		}
		onlySuspended := func(ids ...uint32) {
			t.Helper()
			msg := suspendedList(ids...)
			msg.Full = true
			require.NoError(t, store.ApplyAgentLists(msg))
		}
		// check compares App 10 before and after a restart.
		check := func(when string, usable bool, minAssurance string) {
			t.Helper()
			for _, at := range []string{"", ", restarted", ", restarted again"} {
				a := InstalledAgents().Agent(10)
				require.NotNil(t, a, when+at)
				assert.Equal(t, usable, a.Usable(), when+at)
				assert.EqualValues(t, minAssurance, a.MinAssurance, when+at)
				require.NotNil(t, boundAgent("ten"), when+at)
				assert.EqualValues(t, 10, boundAgent("ten").AppID, when+at)
				restart()
			}
		}
		active, suspended := models.AgentStatusActive, models.AgentStatusSuspended
		begin := func(status, minAssurance string) {
			t.Helper()
			resetAgents(t)
			require.NoError(t, db.Where("1 = 1").Delete(&database.HubList{}).Error)
			snapshot, readAt = []*pb.AgentAppConfig{agentCfg(10, active, "", "ten")}, nextHubTime()
			restart()
			var off []uint32
			if status != active {
				off = []uint32{10}
			}
			send(off, agentCfg(10, status, minAssurance, "ten"))
		}

		// Neither list.
		begin(active, "jwt")
		require.NoError(t, store.ApplyAgentLists(noLists()))
		assert.Empty(t, AgentsHash())
		assert.Empty(t, AgentStatusHash())
		check("neither: the list is newer than the snapshot", true, "jwt")
		apply(agentCfg(10, suspended, "attested", "ten"))
		check("neither: a newer snapshot suspends", false, "attested")
		send(nil, agentCfg(10, active, "delegated", "ten"))
		check("sent again", true, "delegated")

		begin(suspended, "")
		require.NoError(t, store.ApplyAgentLists(noLists()))
		check("neither: a suspension", false, "")
		apply(agentCfg(10, active, "jwt", "ten"))
		check("neither: a newer snapshot clears no suspension", false, "jwt")
		send(nil, agentCfg(10, active, "", "ten"))
		check("resumed by a control plane that sends the lists", true, "")

		// Only the suspended list: the namespace lost its license.
		begin(active, "jwt")
		onlySuspended()
		check("suspended list only", true, "jwt")
		onlySuspended(10)
		check("suspended list only: suspended", false, "jwt")
		apply(agentCfg(10, suspended, "attested", "ten"))
		check("suspended list only: a newer snapshot", false, "attested")
		onlySuspended()
		check("suspended list only: resumed", true, "attested")
		apply(agentCfg(10, active, "", "ten"))
		check("suspended list only: its minimum lowered", true, "")
		// The edge was off when the license went: the restart comes first.
		begin(active, "")
		restart()
		apply(agentCfg(10, active, "attested", "ten"))
		onlySuspended()
		check("license lost while off", true, "attested")

		// An App sent since is newer than the held list, and older than the
		// next snapshot.
		require.NoError(t, storePulledApp(db, &pb.AppConfig{Id: 10, Name: "sent", IsActive: true, Agent: agentCfg(10, active, "jwt")}))
		assert.EqualValues(t, "jwt", InstalledAgents().Agent(10).MinAssurance)
		require.Eventually(t, func() bool {
			msg := &pb.TokenBindingTable{}
			found, err := store.lists.load(hubListSentAgents, msg)
			return err == nil && found && len(msg.Agents) == 1
		}, 5*time.Second, 10*time.Millisecond)
		check("sent since", true, "jwt")
		apply(agentCfg(10, active, "delegated", "ten"))
		check("a snapshot after it", true, "delegated")
	})
}

// Studio downgraded to a version that knows agents, but sends no agents list
// and no read time: its snapshots still replace what the edge got before them,
// also after a restart. A suspension stands.
func TestSnapshotOfAnOlderControlPlane(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		keepLists(t, db)
		active, suspended := models.AgentStatusActive, models.AgentStatusSuspended
		var store *TokenBindingStore
		install := func() {}
		apply := func(timed bool, cfgs ...*pb.AgentAppConfig) {
			taken := nextHubTime()
			var readAt time.Time
			if timed {
				readAt = taken
			}
			install = func() { installAgentApps(cfgs, readAt, taken) }
			install()
		}
		restart := func() {
			store = restartEdge(t, db)
			install() // the stored one, again
		}
		check := func(when string, id uint, usable bool, minAssurance string) {
			t.Helper()
			for _, at := range []string{"", ", restarted"} {
				a := InstalledAgents().Agent(id)
				require.NotNil(t, a, when+at)
				assert.Equal(t, usable, a.Usable(), when+at)
				assert.EqualValues(t, minAssurance, a.MinAssurance, when+at)
				restart()
			}
		}

		// App 10 is on the list, App 11 was only sent.
		apply(true)
		restart()
		list := agentsList(agentCfg(10, active, ""))
		list.Full, list.AgentStatusSet, list.ReadAt = true, true, timestamppb.New(nextHubTime())
		require.NoError(t, store.ApplyAgentLists(list))
		require.NoError(t, storePulledApp(db, &pb.AppConfig{Id: 11, Name: "sent", IsActive: true, Agent: agentCfg(11, active, "")}))
		require.Eventually(t, func() bool {
			msg := &pb.TokenBindingTable{}
			found, err := store.lists.load(hubListSentAgents, msg)
			return err == nil && found && len(msg.Agents) == 1
		}, 5*time.Second, 10*time.Millisecond)

		// The list still comes: a missing read time decides nothing.
		apply(false, agentCfg(10, active, "jwt"), agentCfg(11, active, "jwt"))
		assert.Empty(t, InstalledAgents().Agent(10).MinAssurance)
		assert.Empty(t, InstalledAgents().Agent(11).MinAssurance)

		require.NoError(t, store.ApplyAgentLists(noLists()))
		check("on the list", 10, true, "jwt")
		check("sent", 11, true, "jwt")
		apply(false, agentCfg(10, suspended, "delegated"), agentCfg(11, suspended, "delegated"))
		check("the next snapshot: on the list", 10, false, "delegated")
		check("the next snapshot: sent", 11, false, "delegated")

		// A list after the snapshot is the newer, and is held.
		list = agentsList(agentCfg(10, suspended, "attested"))
		list.Full, list.AgentStatusSet, list.SuspendedAgentApps, list.ReadAt = true, true, []uint32{10}, timestamppb.New(nextHubTime())
		require.NoError(t, store.ApplyAgentLists(list))
		require.NoError(t, store.ApplyAgentLists(noLists()))
		check("a list after the snapshot", 10, false, "attested")
		apply(false, agentCfg(10, active, ""))
		check("a suspension stands", 10, false, "")
	})
}

// An agent entry that came with its App before this edge had any snapshot is
// older than the first one, from a control plane that sends no agents list;
// also after a restart, and with another entry since.
func TestAgentSentBeforeTheFirstSnapshot(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		keepLists(t, db)
		store := restartEdge(t, db)
		send := func(id uint32) {
			t.Helper()
			require.NoError(t, storePulledApp(db, &pb.AppConfig{Id: id, Name: "sent", IsActive: true, Agent: agentCfg(id, models.AgentStatusActive, "")}))
		}
		check := func(when string) {
			t.Helper()
			a := InstalledAgents().Agent(11)
			require.NotNil(t, a, when)
			assert.False(t, a.Usable(), when)
			assert.EqualValues(t, "jwt", a.MinAssurance, when)
		}
		send(11)
		require.True(t, InstalledAgents().Agent(11).Usable())
		require.Eventually(t, func() bool {
			found, err := store.lists.load(hubListSentAgents, &pb.TokenBindingTable{})
			return err == nil && found
		}, 5*time.Second, 10*time.Millisecond)

		taken := nextHubTime()
		install := func() {
			installAgentApps([]*pb.AgentAppConfig{agentCfg(11, models.AgentStatusSuspended, "jwt")}, taken, taken)
		}
		install()
		check("the first snapshot")
		restartEdge(t, db)
		install()
		check("restarted")
		send(12)
		check("another App sent")
		assert.True(t, InstalledAgents().Agent(12).Usable())
	})
}

// A held list is written once, not with every message; one that never came
// is not written.
func TestHeldAgentListsWrittenOnce(t *testing.T) {
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	keepLists(t, db)
	store := restartEdge(t, db)
	writes, recover := failWrites(t, db)
	recover()
	require.NoError(t, store.ApplyAgentLists(noLists()))
	assert.Zero(t, writes(), "nothing was held")
	msg := suspendedList(10)
	msg.Agents, msg.AgentsSet = []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusSuspended, "")}, true
	require.NoError(t, store.ApplyAgentLists(msg))
	waitStored(t, store.lists)
	require.Equal(t, 2, writes())
	again := proto.Clone(msg).(*pb.TokenBindingTable)
	again.ReadAt = timestamppb.New(nextHubTime())
	require.NoError(t, store.ApplyAgentLists(again))
	waitStored(t, store.lists)
	assert.Equal(t, 2, writes(), "the same lists, read again")
	for range 3 {
		require.NoError(t, store.ApplyAgentLists(noLists()))
		waitStored(t, store.lists)
	}
	assert.Equal(t, 4, writes())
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

		for _, kind := range []string{hubListAgents, hubListSuspendedAgents, hubListSentAgents} {
			require.NoError(t, db.Create(&database.HubList{Kind: kind, Hash: "x", StoredAt: time.Now(), Data: []byte("damaged")}).Error)
			store := restartEdge(t, db)
			hold := func() {
				holdSnapshotAgents([]*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, ""), agentCfg(11, models.AgentStatusSuspended, "")})
			}
			hold()
			r := InstalledAgents()
			assert.True(t, r.Unresolved(10), kind)
			_, err = r.Resolve(workload("spiffe://x/any"))
			assert.ErrorIs(t, err, agentregistry.ErrUnresolved, kind)
			_, err = r.Resolve(agentregistry.Request{Identity: &authidentity.IdentityContext{AppID: 99}})
			assert.NoError(t, err, "%s: an ordinary App without an actor", kind)
			assert.NotNil(t, suspendedAgentApp(11), "%s: one the snapshot has suspended is refused as such", kind)
			require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{})))
			assert.True(t, InstalledAgents().Unresolved(10), "%s: a table without a list clears nothing", kind)

			// The suspended list alone clears it only when it is all the
			// control plane sends: the agents are missing until then.
			require.NoError(t, store.ApplyAgentLists(suspendedList()))
			assert.True(t, InstalledAgents().Unresolved(10), "%s: a delta says nothing about the agents", kind)
			onlySuspended := suspendedList()
			onlySuspended.Full = true
			require.NoError(t, store.ApplyAgentLists(onlySuspended))
			assert.False(t, InstalledAgents().Unresolved(10), "%s: a control plane that sends only the suspended list", kind)
			restartEdge(t, db)
			hold()
			assert.False(t, InstalledAgents().Unresolved(10), "%s: and the damaged row is replaced", kind)

			require.NoError(t, db.Model(&database.HubList{}).Where("kind = ?", kind).Update("data", []byte("damaged")).Error)
			store = restartEdge(t, db)
			hold()
			require.True(t, InstalledAgents().Unresolved(10), kind)
			lists := suspendedList()
			lists.Agents, lists.AgentsSet = []*pb.AgentAppConfig{agentCfg(10, models.AgentStatusActive, "")}, true
			require.NoError(t, store.ApplyAgentLists(lists))
			assert.False(t, InstalledAgents().Unresolved(10), kind)
			restartEdge(t, db)
			hold()
			assert.False(t, InstalledAgents().Unresolved(10), "%s: replaced by the control plane's", kind)
			require.NoError(t, db.Where("1 = 1").Delete(&database.HubList{}).Error)
		}
	})
}

// An edge whose EDGE_NAMESPACE changed starts without the lists of the
// namespace it was in.
func TestAgentListsOfAnotherNamespace(t *testing.T) {
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	keepLists(t, db)
	store := restartEdge(t, db)
	require.NoError(t, store.ApplyAgentLists(suspendedList(7)))
	store.Close()

	for ns, suspended := range map[string]bool{"eu": false, "": true} {
		resetAgents(t)
		again, err := NewNamespaceTokenBindingStore(db, ns)
		require.NoError(t, err)
		t.Cleanup(again.Close)
		holdSnapshotAgents([]*pb.AgentAppConfig{agentCfg(7, models.AgentStatusActive, "")})
		assert.Equal(t, suspended, suspendedAgentApp(7) != nil, "namespace %q", ns)
		assert.False(t, agentState.unchecked, "nothing is unreadable")
	}
}

// An entry sent with an App keeps its age over a restart: the first list
// without it is taken for one from before the App was an agent only while
// the entry is new.
func TestSentAgentKeepsItsAgeOverARestart(t *testing.T) {
	for age, held := range map[time.Duration]bool{0: true, 2 * sentAgentMinAge: false, -time.Hour: true} {
		resetAgents(t)
		db := setupEdgeSyncTestDB(t)
		l := keepLists(t, db)
		data, err := proto.Marshal(&pb.TokenBindingTable{Agents: []*pb.AgentAppConfig{agentCfg(12, models.AgentStatusActive, "")}, AgentsSet: true})
		require.NoError(t, err)
		row := &database.HubList{Kind: hubListSentAgents, Hash: "x", StoredAt: time.Now().Add(-age).UTC().Truncate(time.Second)}
		row.Data = l.sealer.aead.Seal(nil, nil, data, hubListAAD(row))
		require.NoError(t, db.Create(row).Error)
		store := restartEdge(t, db)
		require.NotNil(t, InstalledAgents().Agent(12))
		require.NoError(t, store.ApplyAgentLists(agentsList()))
		assert.Equal(t, held, InstalledAgents().Agent(12) != nil, "stored %s ago", age)
	}
}

// A revoked agent whose App is then deleted leaves the suspended list. The
// agents list held from before does not bring it back.
func TestHeldRevokedAgentStaysRevoked(t *testing.T) {
	resetAgents(t)
	db := setupEdgeSyncTestDB(t)
	keepLists(t, db)
	store := restartEdge(t, db)
	require.NoError(t, store.ApplyAgentLists(agentsList(agentCfg(10, models.AgentStatusRevoked, ""), agentCfg(11, models.AgentStatusSuspended, ""))))
	require.NoError(t, store.ApplyAgentLists(noLists()))
	require.NoError(t, store.ApplyAgentLists(suspendedList()))
	for _, when := range []string{"held", "restarted"} {
		assert.False(t, InstalledAgents().Agent(10).Usable(), when)
		assert.True(t, InstalledAgents().Agent(11).Usable(), "%s: a suspended one is resumed", when)
		restartEdge(t, db)
	}
}

// Nothing is written once Close has returned: the database is closed next. A
// write in progress has ended by then, also one that fails and would be tried
// again, and what comes later is used but not stored, which the log says.
func TestClosedStoreWritesNothing(t *testing.T) {
	resetAgents(t)
	defer func(d time.Duration) { hubListRetryMin = d }(hubListRetryMin)
	hubListRetryMin = time.Millisecond
	db := setupEdgeSyncTestDB(t)
	keepLists(t, db)
	store := restartEdge(t, db)
	var writes atomic.Int64
	started := make(chan struct{}, 1000)
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:slow", func(tx *gorm.DB) {
		writes.Add(1)
		started <- struct{}{}
		time.Sleep(20 * time.Millisecond)
		_ = tx.AddError(errors.New("no room"))
	}))
	require.NoError(t, store.ApplyAgentLists(suspendedList(7)))
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("alice", 42, 1)}))
	<-started
	store.Close()
	store.lists.mu.Lock()
	assert.False(t, store.lists.retrying, "the background writer has ended")
	store.lists.mu.Unlock()
	atClose := writes.Load()

	logs := &bytes.Buffer{} // nothing else logs now, or -race fails
	prev := log.Logger
	log.Logger = zerolog.New(logs)
	t.Cleanup(func() { log.Logger = prev })
	require.NoError(t, store.ApplyAgentLists(suspendedList(7, 8)))
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{tokenUserLink("bob", 43, 1)}))
	_, bob := store.LookupUser(7, "bob")
	assert.True(t, bob, "used all the same")
	store.lists.whenStored(func(context.Context) { t.Error("ran after the last write") })
	store.Close()
	time.Sleep(50 * time.Millisecond)
	assert.Equal(t, atClose, writes.Load())
	assert.GreaterOrEqual(t, strings.Count(logs.String(), "they came while the edge was stopping"), 3)
}

// Close waits for the background writer to end, not only for its write: what
// it does after that, such as logging, is over too.
func TestCloseWaitsForTheWriter(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	l := newHubLists(db, "")
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	prev := log.Logger
	log.Logger = zerolog.New(writerFunc(func(p []byte) (int, error) {
		if strings.Contains(string(p), "are used but not stored") {
			once.Do(func() { close(held) })
			<-release
		}
		return len(p), nil
	}))
	t.Cleanup(func() { log.Logger = prev })
	var writes atomic.Int64
	l.store("a table", func(context.Context) error {
		if writes.Add(1) == 1 {
			return errors.New("no room")
		}
		return nil
	})
	<-held
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		l.close()
	}()
	select {
	case <-closed:
		t.Error("closed while the writer still runs")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	<-closed
	assert.True(t, settledNow(l), "the last write is done")
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
