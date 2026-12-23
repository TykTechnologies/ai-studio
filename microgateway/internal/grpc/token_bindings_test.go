package grpc

import (
	"io"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	grpclib "google.golang.org/grpc"
)

// recordingStream records what the edge sends.
type recordingStream struct {
	grpclib.ClientStream
	mu   sync.Mutex
	sent []*pb.EdgeMessage
}

func (s *recordingStream) Send(m *pb.EdgeMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, m)
	return nil
}

func (s *recordingStream) Recv() (*pb.ControlMessage, error) { select {} }

// tableRequests returns the hashes of the full-table requests sent.
func (s *recordingStream) tableRequests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, m := range s.sent {
		if r := m.GetTokenBindingRequest(); r != nil {
			out = append(out, r.Hash)
		}
	}
	return out
}

func edgeWithTokenBindings(t *testing.T) (*SimpleEdgeClient, *services.TokenBindingStore, *recordingStream) {
	t.Helper()
	c, store, stream, _ := edgeWithTokenBindingsDB(t)
	return c, store, stream
}

func edgeWithTokenBindingsDB(t *testing.T) (*SimpleEdgeClient, *services.TokenBindingStore, *recordingStream, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1", EdgeNamespace: "ns"}}, "test", "h", "t")
	c.SetTokenBindings(store)
	stream := &recordingStream{}
	c.setStream(stream)
	return c, store, stream, db
}

func bindingsMessage(msg *pb.TokenBindingTable) *pb.ControlMessage {
	return &pb.ControlMessage{Message: &pb.ControlMessage_TokenBindings{TokenBindings: msg}}
}

// A full table, then a delta onto it, apply without a request.
func TestEdgeClient_TokenBindingDeltaApplies(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)
	first := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}, {IssuerID: 1, ClientID: "b"}: {AppID: 2}}
	second := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}, {IssuerID: 1, ClientID: "c"}: {AppID: 3}}

	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(first))))
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Delta(first, first.Hash(), second))))

	assert.Equal(t, second.Hash(), store.Hash())
	_, ok := store.Lookup(1, "", "b")
	assert.False(t, ok, "revoked by the delta")
	app, ok := store.Lookup(1, "", "c")
	assert.True(t, ok)
	assert.EqualValues(t, 3, app.AppID)
	assert.Empty(t, stream.tableRequests(), "no full table needed")
}

// A delta for a table the edge does not hold: the edge keeps its table and
// asks for the full one.
func TestEdgeClient_TokenBindingDeltaMismatchAsksForFull(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)
	held := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(held))))

	other := tokenbinding.Table{{IssuerID: 2, ClientID: "x"}: {AppID: 5}}
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Delta(other, other.Hash(), tokenbinding.Table{}))))

	assert.Equal(t, held.Hash(), store.Hash())
	assert.Equal(t, []string{held.Hash()}, stream.tableRequests())
}

// A heartbeat response announcing a hash the edge does not hold makes it
// ask for the full table; the same hash, or none (a control plane without
// token auth, or one that could not read the table), does not.
func TestEdgeClient_HeartbeatTokenBindingHash(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)

	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true}, time.Time{}))
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash()}, time.Time{}))
	assert.Empty(t, stream.tableRequests())

	missed := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: missed.Hash()}, time.Time{}))
	assert.Equal(t, []string{store.Hash()}, stream.tableRequests())

	// The full table the request brings ends the mismatch.
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(missed))))
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: missed.Hash()}, time.Time{}))
	assert.Len(t, stream.tableRequests(), 1)
}

// An edge without a store (none set) ignores the table.
func TestEdgeClient_TokenBindingsWithoutStore(t *testing.T) {
	c := NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{EdgeID: "edge-1"}}, "test", "h", "t")
	stream := &recordingStream{}
	c.setStream(stream)
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(tokenbinding.Table{}))))
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: "x"}, time.Time{}))
	assert.Empty(t, stream.tableRequests())
}

// The first start waits for the control plane's table when token auth is in
// use, so a table stored before a revocation never serves; without token
// issuers (or an older control plane) it does not wait.
func TestEdgeClient_AwaitTokenBindings(t *testing.T) {
	t.Run("no token issuers: no wait", func(t *testing.T) {
		c, _, _ := edgeWithTokenBindings(t)
		c.config.HubSpoke.SyncTimeout = time.Hour
		c.configCache = &pb.ConfigurationSnapshot{}
		done := make(chan struct{})
		go func() { c.awaitTokenBindings(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("waited with no token issuers")
		}
	})
	waits := func(t *testing.T, cfg *pb.ConfigurationSnapshot) {
		c, store, _ := edgeWithTokenBindings(t)
		c.config.HubSpoke.SyncTimeout = time.Hour
		c.configCache = cfg
		done := make(chan struct{})
		go func() { c.awaitTokenBindings(); close(done) }()
		select {
		case <-done:
			t.Fatal("did not wait for the table")
		case <-time.After(100 * time.Millisecond):
		}
		table := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
		require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(table))))
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("still waiting after the table was applied")
		}
		assert.Equal(t, table.Hash(), store.Hash())
	}
	t.Run("waits for the full table", func(t *testing.T) {
		waits(t, &pb.ConfigurationSnapshot{TokenIssuers: []*pb.TokenIssuerConfig{{Id: 1}}})
	})
	t.Run("waits with SPIFFE trust domains only", func(t *testing.T) {
		waits(t, &pb.ConfigurationSnapshot{SpiffeTrustDomains: []*pb.SPIFFETrustDomainConfig{{Id: 1}}})
	})
	t.Run("bounded by the sync timeout", func(t *testing.T) {
		c, _, _ := edgeWithTokenBindings(t)
		c.config.HubSpoke.SyncTimeout = 50 * time.Millisecond
		c.configCache = &pb.ConfigurationSnapshot{TokenIssuers: []*pb.TokenIssuerConfig{{Id: 1}}}
		start := time.Now()
		c.awaitTokenBindings()
		elapsed := time.Since(start)
		assert.GreaterOrEqual(t, elapsed, 50*time.Millisecond)
		assert.Less(t, elapsed, 5*time.Second)
	})
	t.Run("ended by Stop", func(t *testing.T) {
		c, _, _ := edgeWithTokenBindings(t)
		c.config.HubSpoke.SyncTimeout = time.Hour
		c.configCache = &pb.ConfigurationSnapshot{TokenIssuers: []*pb.TokenIssuerConfig{{Id: 1}}}
		done := make(chan struct{})
		go func() { c.awaitTokenBindings(); close(done) }()
		close(c.stopCh)
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("still waiting after Stop")
		}
	})
}

// The suspended agent Apps sent with the table (TAS-124): every message
// carries the whole list, which the edge holds whether or not the table
// applies; a heartbeat announcing another list hash asks for the full
// table, which brings it (a missed delta recovers within a heartbeat); a
// full table from an older control plane (no list) drops the list, and the
// snapshot's statuses hold again.
func TestEdgeClient_SuspendedAgentApps(t *testing.T) {
	t.Cleanup(services.ForgetAgents)
	c, store, stream := edgeWithTokenBindings(t)
	table := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
	full := tokenbinding.Full(table)
	full.SuspendedAgentApps, full.AgentStatusSet = []uint32{7}, true
	require.NoError(t, c.processControlMessage(bindingsMessage(full)))
	assert.Equal(t, tokenbinding.AgentStatusHash([]uint32{7}), store.AgentStatusHash())

	// A status-only change: an empty delta carrying the new list.
	delta := tokenbinding.Delta(table, table.Hash(), table)
	delta.SuspendedAgentApps, delta.AgentStatusSet = []uint32{7, 9}, true
	require.NoError(t, c.processControlMessage(bindingsMessage(delta)))
	assert.Equal(t, tokenbinding.AgentStatusHash([]uint32{9, 7}), store.AgentStatusHash())
	assert.Empty(t, stream.tableRequests())

	// A missed change: the heartbeat's hash differs, so the edge asks for
	// the full table (the table hash itself matches).
	held := tokenbinding.AgentStatusHash([]uint32{7, 9})
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash(), AgentStatusHash: held}, time.Time{}))
	assert.Empty(t, stream.tableRequests(), "the same list: no request")
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash(), AgentStatusHash: tokenbinding.AgentStatusHash(nil)}, time.Time{}))
	assert.Equal(t, []string{store.Hash()}, stream.tableRequests(), "another list: the full table is asked for")
	recovered := tokenbinding.Full(table)
	recovered.AgentStatusSet = true
	require.NoError(t, c.processControlMessage(bindingsMessage(recovered)))
	assert.Equal(t, tokenbinding.AgentStatusHash(nil), store.AgentStatusHash())
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash(), AgentStatusHash: tokenbinding.AgentStatusHash(nil)}, time.Time{}))
	assert.Len(t, stream.tableRequests(), 1, "recovered")

	// An older control plane: no list on the full table, no hash on the
	// heartbeat.
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(table))))
	assert.Empty(t, store.AgentStatusHash(), "the list is dropped")
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash()}, time.Time{}))
	assert.Len(t, stream.tableRequests(), 1, "no hash: nothing asked")
}

// .299: the agent Apps sent with the table: held from a full table and from
// a delta that carries them, kept by a delta that does not, and dropped by
// a full table from an older control plane; a heartbeat announcing another
// list asks for the full table.
func TestEdgeClient_Agents(t *testing.T) {
	t.Cleanup(services.ForgetAgents)
	c, store, stream := edgeWithTokenBindings(t)
	agent := func(minAssurance string) []*pb.AgentAppConfig {
		return []*pb.AgentAppConfig{{AppId: 1, Name: "bot", Status: "active", MinAssurance: minAssurance}}
	}
	table := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
	full := tokenbinding.Full(table)
	full.Agents, full.AgentsSet = agent(""), true
	require.NoError(t, c.processControlMessage(bindingsMessage(full)))
	require.NotNil(t, services.InstalledAgents().Agent(1))
	assert.Equal(t, tokenbinding.AgentsHash(agent("")), store.AgentsHash())

	delta := tokenbinding.Delta(table, table.Hash(), table)
	delta.Agents, delta.AgentsSet = agent("jwt"), true
	require.NoError(t, c.processControlMessage(bindingsMessage(delta)))
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Delta(table, table.Hash(), table))))
	assert.EqualValues(t, "jwt", services.InstalledAgents().Agent(1).MinAssurance)

	beat := func(hash string) {
		t.Helper()
		require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash(), AgentsHash: hash}, time.Time{}))
	}
	beat(tokenbinding.AgentsHash(agent("jwt")))
	assert.Empty(t, stream.tableRequests(), "the same list: no request")
	beat(tokenbinding.AgentsHash(agent("delegated")))
	assert.Len(t, stream.tableRequests(), 1, "another list: the full table is asked for")

	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(table))))
	assert.Empty(t, store.AgentsHash(), "an older control plane: dropped")
	beat("")
	assert.Len(t, stream.tableRequests(), 1, "no hash: nothing asked")
}

// The live SPIFFE bindings sent with the table (TAS-84 znqr.401): held from
// a full table and from a delta that carries them, kept by a delta that does
// not, none after a full table without them; a heartbeat announcing others
// asks for the full table.
func TestEdgeClient_SPIFFEBindings(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)
	bindings := func(apps ...uint32) *pb.SPIFFEBindings {
		out := &pb.SPIFFEBindings{}
		for _, app := range apps {
			out.Bindings = append(out.Bindings, &pb.SPIFFEBinding{SpiffeId: "spiffe://example.org/bot-" + strconv.Itoa(int(app)), AppId: app})
		}
		return out
	}
	hash := func(apps ...uint32) string { return tokenbinding.SPIFFEBindingsHash(bindings(apps...).Bindings) }
	table := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
	assert.Equal(t, hash(), store.SPIFFEBindingsHash(), "none sent yet: none held")

	full := tokenbinding.Full(table)
	full.SpiffeBindings = bindings(1, 2)
	require.NoError(t, c.processControlMessage(bindingsMessage(full)))
	assert.Equal(t, hash(1, 2), store.SPIFFEBindingsHash())
	delta := tokenbinding.Delta(table, table.Hash(), table)
	delta.SpiffeBindings = bindings(2)
	require.NoError(t, c.processControlMessage(bindingsMessage(delta)))
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Delta(table, table.Hash(), table))))
	assert.Equal(t, hash(2), store.SPIFFEBindingsHash())

	// A message whose table is rejected changes no binding either: a delta
	// for another table, for which the edge asks for the full one, and a full
	// table that does not match its hash, with a list or without.
	other := tokenbinding.Table{{IssuerID: 2, ClientID: "x"}: {AppID: 5}}
	rejected := tokenbinding.Delta(other, other.Hash(), table)
	rejected.SpiffeBindings = bindings(1, 2, 3)
	require.NoError(t, c.processControlMessage(bindingsMessage(rejected)))
	assert.Equal(t, hash(2), store.SPIFFEBindingsHash(), "a rejected delta")
	assert.Equal(t, []string{table.Hash()}, stream.tableRequests())
	for _, list := range []*pb.SPIFFEBindings{bindings(1, 2, 3), bindings(), nil} {
		rejected = tokenbinding.Full(other)
		rejected.Hash, rejected.SpiffeBindings = table.Hash(), list
		require.NoError(t, c.processControlMessage(bindingsMessage(rejected)))
		assert.Equal(t, hash(2), store.SPIFFEBindingsHash(), "a rejected full table")
	}
	assert.Equal(t, table.Hash(), store.Hash())
	asked := len(stream.tableRequests())

	beat := func(hash string) {
		t.Helper()
		require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash(), SpiffeBindingsHash: hash}, time.Time{}))
	}
	beat(hash(2))
	assert.Len(t, stream.tableRequests(), asked, "the same bindings: no request")
	beat(hash())
	assert.Len(t, stream.tableRequests(), asked+1, "none are live any more: the full table is asked for")
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(table))))
	assert.Equal(t, hash(), store.SPIFFEBindingsHash(), "a full table without them: none")
	beat(hash())
	assert.Len(t, stream.tableRequests(), asked+1, "recovered")
	beat("")
	assert.Len(t, stream.tableRequests(), asked+1, "no hash: nothing asked")
}

// linksConfirmed counts the ConfirmUserLinks calls.
type linksConfirmed struct {
	*services.TokenBindingStore
	n    int
	sent time.Time // of the last
}

func (s *linksConfirmed) ConfirmUserLinks(sent time.Time) { s.n, s.sent = s.n+1, sent }

// A response counts from when its heartbeat was sent, however late it is
// handled, and a stream knows only its own heartbeats.
func TestEdgeClient_ResponseCountsFromItsHeartbeat(t *testing.T) {
	c, store, _ := edgeWithTokenBindings(t)
	sink := &linksConfirmed{TokenBindingStore: store}
	c.SetTokenBindings(sink)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 1, Subject: "alice", UserId: 42}}))
	respond := func(stream pb.ConfigurationSyncService_SubscribeToChangesClient) time.Time {
		t.Helper()
		sink.sent = time.Now()
		require.NoError(t, c.processStreamMessage(stream, &pb.ControlMessage{Message: &pb.ControlMessage_HeartbeatResponse{
			HeartbeatResponse: &pb.HeartbeatResponse{Acknowledged: true, UserLinksHash: store.UserLinksHash()}}}))
		return sink.sent
	}
	before := time.Now()
	c.sendHeartbeatMessage()
	between := time.Now()
	c.sendHeartbeatMessage()
	after := time.Now()

	old := c.currentStream()
	first := respond(old)
	assert.False(t, first.Before(before) || first.After(between), "the first heartbeat's time")
	c.setStream(&recordingStream{})
	assert.Zero(t, respond(c.currentStream()), "the new stream has sent none")
	c.sendHeartbeatMessage()
	second := respond(old)
	assert.False(t, second.Before(between) || second.After(after), "a late response of the old stream")
	assert.False(t, respond(c.currentStream()).Before(after))
	assert.Zero(t, respond(old), "no heartbeat is left")
	assert.Equal(t, 5, sink.n)
}

// answeringStream answers each heartbeat, then ends. sending is when the last
// heartbeat reached it.
type answeringStream struct {
	recordingStream
	hash    string
	sending time.Time
	answers []*pb.ControlMessage
}

func (s *answeringStream) Send(m *pb.EdgeMessage) error {
	s.sending = time.Now()
	s.answers = append(s.answers, &pb.ControlMessage{Message: &pb.ControlMessage_HeartbeatResponse{
		HeartbeatResponse: &pb.HeartbeatResponse{Acknowledged: true, UserLinksHash: s.hash}}})
	return s.recordingStream.Send(m)
}

func (s *answeringStream) Recv() (*pb.ControlMessage, error) {
	if len(s.answers) == 0 {
		return nil, io.EOF
	}
	m := s.answers[0]
	s.answers = s.answers[1:]
	return m, nil
}

// The receive loop passes on when the heartbeat was sent, noted before the
// send, which can wait for the network.
func TestEdgeClient_ReceiveLoopKnowsTheHeartbeat(t *testing.T) {
	c, store, _ := edgeWithTokenBindings(t)
	sink := &linksConfirmed{TokenBindingStore: store}
	c.SetTokenBindings(sink)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 1, Subject: "alice", UserId: 42}}))
	stream := &answeringStream{hash: store.UserLinksHash()}
	c.setStream(stream)
	before := time.Now()
	c.sendHeartbeatMessage()
	require.NoError(t, c.Stop()) // the loop ends without a reconnect
	c.handleIncomingMessages()
	require.Equal(t, 1, sink.n)
	assert.False(t, sink.sent.Before(before) || sink.sent.After(stream.sending))
}

// Send times that no response takes are not kept without a limit. Once some
// are dropped, no response of the stream can be matched any more.
func TestSerialSendStream_UnansweredHeartbeats(t *testing.T) {
	s := &serialSendStream{ConfigurationSyncService_SubscribeToChangesClient: &recordingStream{}}
	for range unansweredHeartbeatsMax {
		require.NoError(t, s.Send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Heartbeat{Heartbeat: &pb.HeartbeatRequest{}}}))
	}
	require.NoError(t, s.Send(&pb.EdgeMessage{}))
	assert.Len(t, s.heartbeats, unansweredHeartbeatsMax, "other messages do not count")
	assert.NotZero(t, s.heartbeatAnswered())
	for range 3 {
		s.heartbeatSent(time.Now())
	}
	assert.Empty(t, s.heartbeats)
	assert.Zero(t, s.heartbeatAnswered())
}

// A heartbeat confirms the token user links when it has their hash and no
// other hash of them differs; a control plane that sends no groups hash
// confirms them too.
func TestEdgeClient_ConfirmsUserLinks(t *testing.T) {
	c, store, _ := edgeWithTokenBindings(t)
	sink := &linksConfirmed{TokenBindingStore: store}
	c.SetTokenBindings(sink)
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 1, Subject: "alice", UserId: 42, Groups: &pb.TokenUserGroups{IssuerId: 1, GroupIds: []uint32{3}, IssuedAt: 5}}}))
	links, groups := store.UserLinksHash(), store.UserGroupsHash()
	for _, tc := range []struct {
		name, links, groups string
		want                int
	}{
		{"both the same", links, groups, 1},
		{"no groups hash", links, "", 1},
		{"other links", "x", groups, 0},
		{"other groups", links, "x", 0},
		{"no links hash", "", groups, 0},
	} {
		sink.n = 0
		require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, UserLinksHash: tc.links, UserGroupsHash: tc.groups}, time.Time{}))
		assert.Equal(t, tc.want, sink.n, tc.name)
	}
}

// The token user links sent with the table (TAS-84 znqr.27): whole in a
// full table and in a delta that carries them, kept by a delta that does
// not, and dropped by a full table from an older control plane; a
// heartbeat announcing another links hash asks for the full table.
func TestEdgeClient_TokenUserLinks(t *testing.T) {
	c, store, stream := edgeWithTokenBindings(t)
	alice := &pb.TokenUserLink{IssuerId: 1, IssuerKey: "k", Subject: "alice", UserId: 42, DefaultProjectId: 1}
	bob := &pb.TokenUserLink{IssuerId: 1, IssuerKey: "k", Subject: "bob", UserId: 43}
	table := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
	full := tokenbinding.Full(table)
	full.UserLinks, full.UserLinksSet, full.EntitlementsSet = []*pb.TokenUserLink{alice}, true, true
	require.NoError(t, c.processControlMessage(bindingsMessage(full)))
	assert.Equal(t, tokenbinding.UserLinksHash([]*pb.TokenUserLink{alice}), store.UserLinksHash())

	// A delta without links keeps them; one with links replaces them.
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Delta(table, table.Hash(), table))))
	_, ok := store.LookupUser(1, "alice")
	assert.True(t, ok)
	delta := tokenbinding.Delta(table, table.Hash(), table)
	delta.UserLinks, delta.UserLinksSet, delta.EntitlementsSet = []*pb.TokenUserLink{alice, bob}, true, true
	require.NoError(t, c.processControlMessage(bindingsMessage(delta)))
	_, ok = store.LookupUser(1, "bob")
	assert.True(t, ok)
	assert.Empty(t, stream.tableRequests())

	// A missed change: another hash on the heartbeat asks for the table.
	held := store.UserLinksHash()
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash(), UserLinksHash: held}, time.Time{}))
	assert.Empty(t, stream.tableRequests(), "the same links: no request")
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash(), UserLinksHash: tokenbinding.UserLinksHash(nil)}, time.Time{}))
	assert.Equal(t, []string{store.Hash()}, stream.tableRequests(), "other links: the full table is asked for")
	// The groups the links carry are announced apart (znqr.312).
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, UserLinksHash: held, UserGroupsHash: store.UserGroupsHash()}, time.Time{}))
	assert.Len(t, stream.tableRequests(), 1, "the same groups: no request")
	require.NoError(t, c.handleHeartbeatResponse(&pb.HeartbeatResponse{Acknowledged: true, UserLinksHash: held,
		UserGroupsHash: tokenbinding.UserGroupsHash([]*pb.TokenUserLink{{IssuerId: 1, Subject: "alice", Groups: &pb.TokenUserGroups{IssuedAt: 5}}})}, time.Time{}))
	assert.Len(t, stream.tableRequests(), 2, "other groups")

	// A control plane from before delegation sends links without
	// entitlements: they are held as legacy links, under the old hash.
	legacy := tokenbinding.Full(table)
	legacy.UserLinks, legacy.UserLinksSet = []*pb.TokenUserLink{alice}, true
	require.NoError(t, c.processControlMessage(bindingsMessage(legacy)))
	assert.Equal(t, tokenbinding.LegacyUserLinksHash([]*pb.TokenUserLink{alice}), store.UserLinksHash())
	link, ok := store.LookupUser(1, "alice")
	require.True(t, ok)
	_, _, err := store.EntitlementsOf(link.UserID)
	assert.Error(t, err, "a legacy hub's links carry no entitlements")

	// An older control plane: a full table without links drops them.
	require.NoError(t, c.processControlMessage(bindingsMessage(tokenbinding.Full(table))))
	_, ok = store.LookupUser(1, "alice")
	assert.False(t, ok)
	assert.Empty(t, store.UserLinksHash())
}

// confirmingSink counts the confirmations of a store.
type confirmingSink struct {
	*services.TokenBindingStore
	confirmed int
}

func (s *confirmingSink) Confirm() { s.confirmed++ }

// A full table that is used, and a heartbeat with the hashes held, confirm
// what the edge holds. A delta, a refused table and a heartbeat that differs
// in any hash, or has none, do not.
func TestEdgeClient_ConfirmsTokenBindings(t *testing.T) {
	c, store, _, db := edgeWithTokenBindingsDB(t)
	sink := &confirmingSink{TokenBindingStore: store}
	c.SetTokenBindings(sink)
	first := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 1}}
	second := tokenbinding.Table{{IssuerID: 1, ClientID: "a"}: {AppID: 2}}
	wrong := tokenbinding.Full(first)
	wrong.Hash = "wrong"
	beat := func(change func(*pb.HeartbeatResponse)) func() error {
		return func() error {
			r := &pb.HeartbeatResponse{Acknowledged: true, TokenBindingHash: store.Hash()}
			change(r)
			return c.handleHeartbeatResponse(r)
		}
	}
	table := func(m *pb.TokenBindingTable) func() error {
		return func() error { return c.processControlMessage(bindingsMessage(m)) }
	}
	for _, tc := range []struct {
		name string
		do   func() error
		want int
	}{
		{"refused full table", table(wrong), 0},
		{"full table", table(tokenbinding.Full(first)), 1},
		{"delta", table(tokenbinding.Delta(first, first.Hash(), second)), 0},
		{"delta for another table", table(tokenbinding.Delta(first, first.Hash(), second)), 0},
		{"heartbeat", beat(func(*pb.HeartbeatResponse) {}), 1},
		{"heartbeat without a hash", beat(func(r *pb.HeartbeatResponse) { r.TokenBindingHash = "" }), 0},
		{"another table", beat(func(r *pb.HeartbeatResponse) { r.TokenBindingHash = "x" }), 0},
		{"other links", beat(func(r *pb.HeartbeatResponse) { r.UserLinksHash = "x" }), 0},
		{"other agents", beat(func(r *pb.HeartbeatResponse) { r.AgentsHash = "x" }), 0},
		{"other SPIFFE bindings", beat(func(r *pb.HeartbeatResponse) { r.SpiffeBindingsHash = "x" }), 0},
		{"other suspended agents", beat(func(r *pb.HeartbeatResponse) { r.AgentStatusHash = "x" }), 0},
	} {
		sink.confirmed = 0
		require.NoError(t, tc.do(), tc.name)
		assert.Equal(t, tc.want, sink.confirmed, tc.name)
	}

	// One that is in use but could not be stored confirms too.
	sink.confirmed = 0
	sqlDB, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, sqlDB.Close())
	require.NoError(t, table(tokenbinding.Full(first))())
	assert.Equal(t, first.Hash(), store.Hash())
	assert.Equal(t, 1, sink.confirmed, "full table that could not be stored")
}
