package grpc

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// ackingControl is a configControl that acknowledges each heartbeat, as AI
// Studio does: each acknowledgement is a contact with a control plane.
type ackingControl struct {
	configControl
}

func (a *ackingControl) SubscribeToChanges(stream grpc.BidiStreamingServer[pb.EdgeMessage, pb.ControlMessage]) error {
	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		if msg.GetHeartbeat() != nil {
			if err := stream.Send(&pb.ControlMessage{Message: &pb.ControlMessage_HeartbeatResponse{
				HeartbeatResponse: &pb.HeartbeatResponse{Acknowledged: true, IsInSync: true},
			}}); err != nil {
				return err
			}
		}
	}
}

func (a *ackingControl) serveAcking(t *testing.T) (string, *grpc.Server) {
	t.Helper()
	srv := grpc.NewServer()
	pb.RegisterConfigurationSyncServiceServer(srv, a)
	addr, _ := serveOn(t, srv)
	return addr, srv
}

// Every part of the edge that asks to hear of contacts and registrations is
// told: adding a hook never replaces one added before.
func TestEdgeClientHooks_AddingNeverReplaces(t *testing.T) {
	client := NewSimpleEdgeClient(&config.Config{}, "test", "hash", "time")
	var contacts, registrations []string
	client.AddControlContactHook(func(time.Time) { contacts = append(contacts, "first") })
	client.AddControlContactHook(func(time.Time) { contacts = append(contacts, "second") })
	client.AddControlContactHook(nil) // ignored
	client.AddRegisteredHook(func() { registrations = append(registrations, "first") })
	client.AddRegisteredHook(func() { registrations = append(registrations, "second") })

	client.controlContact()
	client.onRegistered.each(func(fn func()) { fn() })
	assert.Equal(t, []string{"first", "second"}, contacts, "in the order they were added")
	assert.Equal(t, []string{"first", "second"}, registrations)
}

// fullSyncEdge is an edge wired as cmd/microgateway wires one with
// EDGE_CREDENTIAL_SYNC=full: contacts recorded first (mustStartEdgeClient),
// then the synced list following the client.
func fullSyncEdge(t *testing.T, db *gorm.DB, mutate func(*config.HubSpokeConfig), addr string) (*SimpleEdgeClient, *services.CredentialSync) {
	t.Helper()
	client := lkgClient(t, db, mutate, addr)
	list, err := services.NewCredentialSync(db, time.Hour)
	require.NoError(t, err)
	client.SyncCredentialsOnContact(list)
	return client, list
}

// With full credential sync on, acknowledged heartbeats still record the
// contact in the edge's database. The sync's hook used to replace the one
// that records it (bead midsommar-clean-4x5y.50), so a full-sync edge kept
// the time of its first registration only.
func TestFullCredentialSync_HeartbeatsStillRecordTheContact(t *testing.T) {
	t.Cleanup(services.SetControlContactWriteInterval(0))
	db := lkgEdgeDB(t, filepath.Join(t.TempDir(), "edge.db"))
	cp := &ackingControl{}
	cp.name = "a"
	cp.snapshot.Store(lkgSnapshot("live"))
	addr, _ := cp.serveAcking(t)

	client, list := fullSyncEdge(t, db, nil, addr)
	lkg, err := client.StartWithLastKnownGood(db)
	require.NoError(t, err)
	require.Nil(t, lkg)
	first, ok, err := services.LastControlContact(db)
	require.NoError(t, err)
	require.True(t, ok)

	// The recorded time has a resolution of a second.
	require.Eventually(t, func() bool {
		at, ok, err := services.LastControlContact(db)
		return err == nil && ok && at.After(first)
	}, 5*time.Second, 50*time.Millisecond, "acknowledged heartbeats record the contact")
	assert.False(t, list.Unavailable(), "the list follows the client too")
	calls := list.SyncCalls()
	assert.EqualValues(t, 1, calls[services.SyncTriggerRegistration], "the registration asked for one sync")
	assert.GreaterOrEqual(t, calls[services.SyncTriggerHeartbeat], uint64(1), "each acknowledged heartbeat asks for one")
	assert.Zero(t, calls[services.SyncTriggerEvent])
}

// A full-sync edge that has run for longer than EDGE_LAST_KNOWN_GOOD_MAX_AGE
// with an unchanged configuration, in contact with a control plane until
// the outage, starts from last-known-good: the age counts from its last
// contact, not from when the configuration was applied.
func TestFullCredentialSync_StartsFromLastKnownGoodAfterALongRun(t *testing.T) {
	if testing.Short() {
		t.Skip("runs for a few seconds")
	}
	t.Cleanup(services.SetControlContactWriteInterval(0))
	// Well above what the restart below takes on a busy machine: the last
	// contact, kept to the second, is that old when the second edge starts.
	const maxAge = 10 * time.Second
	withMaxAge := func(hs *config.HubSpokeConfig) { hs.LastKnownGoodMaxAge = maxAge }
	path := filepath.Join(t.TempDir(), "edge.db")
	cp := &ackingControl{}
	cp.name = "a"
	cp.snapshot.Store(lkgSnapshot("stable"))
	addr, srv := cp.serveAcking(t)

	db := lkgEdgeDB(t, path)
	first, _ := fullSyncEdge(t, db, withMaxAge, addr)
	lkg, err := first.StartWithLastKnownGood(db)
	require.NoError(t, err)
	require.Nil(t, lkg)
	first.onConfigChange(first.GetCurrentConfiguration()) // cmd/microgateway applies the initial configuration
	require.Equal(t, "stable", storedChecksum(t, db))
	// Longer than the max age, with heartbeats acknowledged throughout and
	// the configuration unchanged.
	time.Sleep(maxAge + 1500*time.Millisecond)
	require.NoError(t, first.Stop())
	require.NoError(t, database.Close(db))

	srv.Stop()
	db2 := lkgEdgeDB(t, path)
	second, _ := fullSyncEdge(t, db2, withMaxAge, addr)
	lkg, err = second.StartWithLastKnownGood(db2)
	require.NoError(t, err, "the last contact is recent: the edge must not refuse")
	require.NotNil(t, lkg)
	assert.Equal(t, "stable", lkg.Checksum)
}

// ValidateAccessToken answers nothing until the caller gives up.
func (a *ackingControl) ValidateAccessToken(ctx context.Context, _ *pb.AccessTokenValidationRequest) (*pb.AccessTokenValidationResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// The stream-ready hooks are called once per stream, at its first
// acknowledged heartbeat, not at the registration's contact.
func TestEdgeClientHooks_StreamReady(t *testing.T) {
	cp := &ackingControl{}
	cp.name = "a"
	cp.snapshot.Store(lkgSnapshot("live"))
	addr, _ := cp.serveAcking(t)
	client := lkgClient(t, lkgEdgeDB(t, filepath.Join(t.TempDir(), "edge.db")), nil, addr)
	var ready, contacts atomic.Int64
	client.AddStreamReadyHook(func() { ready.Add(1) })
	client.AddControlContactHook(func(time.Time) {
		if contacts.Add(1) == 1 {
			assert.Zero(t, ready.Load(), "the registration opens no stream")
		}
	})
	require.NoError(t, client.Start())
	require.Eventually(t, func() bool { return contacts.Load() > 5 }, 5*time.Second, 5*time.Millisecond)
	assert.EqualValues(t, 1, ready.Load())

	client.streamCancel()
	require.Eventually(t, func() bool { return ready.Load() == 2 }, 10*time.Second, 5*time.Millisecond, "again on the next stream")

	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client.ValidateAccessToken(ctx, &pb.AccessTokenValidationRequest{})
	assert.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second, "the caller's deadline holds")
}

// Hooks may be added while contacts and registrations fire on other
// goroutines (go test -race): a call sees a whole list, the one before an
// add or the one after it.
func TestEdgeClientHooks_AddWhileCalling(t *testing.T) {
	client := NewSimpleEdgeClient(&config.Config{}, "test", "hash", "time")
	var calls atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				client.controlContact()
				client.onRegistered.each(func(fn func()) { fn() })
			}
		}()
	}
	for i := 0; i < 200; i++ {
		client.AddControlContactHook(func(time.Time) { calls.Add(1) })
		client.AddRegisteredHook(func() { calls.Add(1) })
	}
	close(stop)
	wg.Wait()

	calls.Store(0)
	client.controlContact()
	client.onRegistered.each(func(fn func()) { fn() })
	assert.EqualValues(t, 400, calls.Load(), "every hook added is called")
}

// Stop waits for the client's goroutines, but one that never ends holds it up
// for stopWaitTimeout at most, not the whole shutdown.
func TestEdgeClientStop_HungWorkIsBounded(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the stop timeout")
	}
	client := NewSimpleEdgeClient(&config.Config{}, "test", "hash", "time")
	hung := make(chan struct{})
	defer close(hung)
	client.goWork(func() { <-hung })
	start := time.Now()
	require.NoError(t, client.Stop())
	took := time.Since(start)
	assert.GreaterOrEqual(t, took, stopWaitTimeout)
	assert.Less(t, took, stopWaitTimeout+time.Second)
}

// Nothing of the client runs, or logs, once Stop has returned: the heartbeat
// worker, here at work when Stop is called, has ended too.
func TestEdgeClientStop_WaitsForTheHeartbeatWorker(t *testing.T) {
	cp := &ackingControl{}
	cp.name = "a"
	cp.snapshot.Store(lkgSnapshot("live"))
	addr, _ := cp.serveAcking(t)
	client := lkgClient(t, lkgEdgeDB(t, filepath.Join(t.TempDir(), "edge.db")), nil, addr)
	require.NoError(t, client.Start())

	busy, release := holdOneHeartbeat(client)
	receiveWithin(t, busy, "no heartbeat")

	stopped := stopEdge(client)
	receiveWithin(t, client.stopCh, "Stop did not start")
	select {
	case <-stopped:
		t.Error("Stop returned while the heartbeat worker was still running")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	receiveWithin(t, stopped, "Stop did not return")
}

// gatedControl is an ackingControl whose registrations can be refused or left
// unanswered until the caller gives up.
type gatedControl struct {
	ackingControl
	refuse atomic.Bool
	hold   atomic.Bool
	held   chan struct{} // one value per registration left unanswered
}

func (g *gatedControl) RegisterEdge(ctx context.Context, req *pb.EdgeRegistrationRequest) (*pb.EdgeRegistrationResponse, error) {
	if g.refuse.Load() {
		return &pb.EdgeRegistrationResponse{Success: false, Message: "not now"}, nil
	}
	if g.hold.Load() {
		g.held <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return g.ackingControl.RegisterEdge(ctx, req)
}

func serveGated(t *testing.T, name string) (*gatedControl, string) {
	t.Helper()
	g := &gatedControl{held: make(chan struct{}, 8)}
	g.name = name
	g.snapshot.Store(lkgSnapshot("live"))
	srv := grpc.NewServer()
	pb.RegisterConfigurationSyncServiceServer(srv, g)
	addr, _ := serveOn(t, srv)
	return g, addr
}

// receiveWithin fails the test when nothing arrives on ch.
func receiveWithin(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(30 * time.Second):
		t.Fatal(what)
	}
}

// holdOneHeartbeat makes the client's next heartbeat wait until release is
// closed; busy receives when it has started.
func holdOneHeartbeat(client *SimpleEdgeClient) (busy, release chan struct{}) {
	busy, release = make(chan struct{}, 1), make(chan struct{})
	var taken atomic.Bool
	client.SetAppliedConfigSource(func() (string, string, bool) {
		if taken.CompareAndSwap(false, true) {
			busy <- struct{}{}
			<-release
		}
		return "", "", false
	})
	return busy, release
}

// stopEdge calls Stop on another goroutine; the channel closes when it has
// returned.
func stopEdge(client *SimpleEdgeClient) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		_ = client.Stop()
	}()
	return stopped
}

// Stop waits for a reconnect that is applying the configuration it was given.
// It used to return at once: the edge's database was then written after its
// owner had closed it.
func TestEdgeClientStop_WaitsForAReconnectUnderWay(t *testing.T) {
	_, addr := serveGated(t, "a")
	client := lkgClient(t, lkgEdgeDB(t, filepath.Join(t.TempDir(), "edge.db")), nil, addr)
	var armed, applied atomic.Bool
	applying, release := make(chan struct{}, 8), make(chan struct{})
	client.SetOnConfigChange(func(*pb.ConfigurationSnapshot) {
		if armed.Load() {
			applying <- struct{}{}
			<-release
			applied.Store(true)
		}
	})
	require.NoError(t, client.Start())
	armed.Store(true)
	client.streamCancel()
	receiveWithin(t, applying, "the edge did not reconnect")

	stopped := stopEdge(client)
	receiveWithin(t, client.stopCh, "Stop did not start")
	select {
	case <-stopped:
		t.Error("Stop returned while the reconnect was still applying a configuration")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	receiveWithin(t, stopped, "Stop did not return")
	assert.True(t, applied.Load())
	assert.False(t, client.connected.Load(), "the reconnect left no stream open")
	assert.False(t, client.goWork(func() { t.Error("work ran after Stop") }), "nothing starts after Stop")
}

// Stop ends a reconnect that waits for a control plane's answer, instead of
// waiting for the answer.
func TestEdgeClientStop_EndsARegistrationUnderWay(t *testing.T) {
	control, addr := serveGated(t, "a")
	client := lkgClient(t, lkgEdgeDB(t, filepath.Join(t.TempDir(), "edge.db")), nil, addr)
	require.NoError(t, client.Start())
	control.hold.Store(true)
	client.streamCancel()
	receiveWithin(t, control.held, "the edge did not reconnect")

	start := time.Now()
	receiveWithin(t, stopEdge(client), "Stop did not return")
	assert.Less(t, time.Since(start), stopWaitTimeout, "Stop waited for the answer")
	assert.False(t, client.reconnecting.Load())
}

// The same for a failback, whose connection to the first control endpoint is
// not the client's own yet.
func TestEdgeClientStop_EndsAFailbackUnderWay(t *testing.T) {
	first, firstAddr := serveGated(t, "a")
	first.refuse.Store(true)
	_, secondAddr := serveGated(t, "b")
	client := lkgClient(t, lkgEdgeDB(t, filepath.Join(t.TempDir(), "edge.db")), nil, firstAddr, secondAddr)
	require.NoError(t, client.Start())
	require.EqualValues(t, 1, client.endpointIdx.Load(), "on the second endpoint")

	first.hold.Store(true)
	first.refuse.Store(false)
	ended := make(chan struct{})
	client.goWork(func() {
		defer close(ended)
		client.tryFailback()
	})
	receiveWithin(t, first.held, "the failback did not register")

	start := time.Now()
	receiveWithin(t, stopEdge(client), "Stop did not return")
	assert.Less(t, time.Since(start), stopWaitTimeout, "Stop waited for the answer")
	assert.False(t, client.reconnecting.Load(), "the failback has ended")
	receiveWithin(t, ended, "the failback is still running")
	assert.False(t, client.connected.Load())
}

// Stop also waits for the workers of a stream the client has left: the
// heartbeat worker of the connection a failback replaced may still be busy.
func TestEdgeClientStop_WaitsForTheWorkerOfAReplacedStream(t *testing.T) {
	first, firstAddr := serveGated(t, "a")
	first.refuse.Store(true)
	_, secondAddr := serveGated(t, "b")
	client := lkgClient(t, lkgEdgeDB(t, filepath.Join(t.TempDir(), "edge.db")), nil, firstAddr, secondAddr)
	require.NoError(t, client.Start())
	require.EqualValues(t, 1, client.endpointIdx.Load(), "on the second endpoint")

	// The first heartbeat from here on, one of the second endpoint's worker,
	// does not finish until the test lets it.
	busy, release := holdOneHeartbeat(client)
	receiveWithin(t, busy, "no heartbeat")

	first.refuse.Store(false)
	moved := make(chan struct{})
	client.goWork(func() {
		defer close(moved)
		client.tryFailback()
	})
	receiveWithin(t, moved, "the failback did not end")
	require.Zero(t, client.endpointIdx.Load(), "back on the first endpoint")

	stopped := stopEdge(client)
	receiveWithin(t, client.stopCh, "Stop did not start")
	select {
	case <-stopped:
		t.Error("Stop returned while the replaced stream's heartbeat worker was busy")
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	receiveWithin(t, stopped, "Stop did not return")
}
