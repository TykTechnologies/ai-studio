//go:build enterprise

package cluster

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	edgegrpc "github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// Agent and project-member suspension reach the edges within 30 seconds
// (TAS-124, znqr.41): an agent App suspended in Studio is refused with 403
// agent_suspended on two real edges, one validating keys on demand and one
// from the synced credential list, for both its unexpired token and its
// own key; reactivated, it is served again as fast. A suspended project
// member's App key is refused, and served again on reactivation, within the
// same bound; an agent project member's App key (znqr.68) is refused with
// agent_suspended. An edge cut off from the control plane meanwhile is bounded
// by EDGE_CREDENTIAL_SYNC_MAX_AGE.
//
// The edges run with the production heartbeat (30 s): the suspension has
// to travel on a push, not wait for the backstop.
//
// The edge's agent registry (services.InstalledAgents) is process-wide, so
// the two edges of one test process share it: both are in the same
// namespace, so they would hold the same registry anyway, but which edge's
// push installed it is not told apart. The cut-off case cuts both edges.

// suspensionBound is how long an edge may take (TAS-124).
const suspensionBound = 30 * time.Second

// agentEdge is an edge as cmd/microgateway wires it for keys and tokens:
// on-demand key validation with a token cache, or (full) validation from
// the synced credential list; the token binding table; the snapshot's
// issuers and agent registry installed by the edge sync.
type agentEdge struct {
	id     string
	client *edgegrpc.SimpleEdgeClient
	h      *services.HybridGatewayService
	auth   *services.TokenAuthenticator
	list   *services.CredentialSync
	store  *services.TokenBindingStore
}

func startAgentEdge(t *testing.T, id string, fwd *forwarder, full bool, maxAge, heartbeat time.Duration) *agentEdge {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), id+".db")+edgeDBOptions), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db)) // as Connect does
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	if heartbeat < maxAge { // else the table is too old between two heartbeats
		store.SetMaxAge(maxAge)
	}
	hs := config.HubSpokeConfig{
		Mode: "edge", EdgeID: id, ControlEndpoints: []string{fwd.addr()},
		ReconnectInterval: 100 * time.Millisecond, HeartbeatInterval: heartbeat,
		SyncTimeout: 5 * time.Second, ClientToken: authToken, AllowInsecure: true,
		TokenCacheEnabled: true, TokenCacheTTL: 10 * time.Minute, TokenCacheMaxSize: 100, TokenCacheCleanupInt: time.Hour,
	}
	if full {
		hs.CredentialSync, hs.CredentialSyncMaxAge = config.CredentialSyncFull, maxAge
	}
	client := edgegrpc.NewSimpleEdgeClient(&config.Config{Security: config.SecurityConfig{EncryptionKey: encryptionKey}, HubSpoke: hs}, "e2e", "hash", "now")
	syncService := services.NewEdgeSyncService(db, "")
	client.SetOnConfigChange(func(snap *pb.ConfigurationSnapshot) {
		if err := syncService.SyncConfiguration(snap); err != nil {
			t.Logf("edge %s: sync failed: %v", id, err)
		}
	})
	client.SetTokenBindings(store)
	hasher, err := credhash.New(encryptionKey)
	require.NoError(t, err)
	h := services.NewHybridGatewayService(db, database.NewRepository(db), "", hs, hasher)
	e := &agentEdge{id: id, client: client, h: h, store: store,
		auth: services.NewTokenAuthenticator(db, services.NewCryptoService(encryptionKey).Decrypt, store)}
	ctx, cancel := context.WithCancel(context.Background())
	if full {
		e.list, err = services.NewCredentialSync(db, maxAge)
		require.NoError(t, err)
		h.SetCredentialSync(e.list)
		e.auth.SetCredentialSync(e.list)
		client.SyncCredentialsOnContact(e.list)
	}
	require.NoError(t, client.Start())
	h.SetEdgeClient(client)
	client.GetEventBus().Subscribe(eventbridge.CredentialChangedTopic, h.HandleCredentialChanged)
	if full {
		go e.list.Run(ctx, client, time.Minute)
		e.list.Kick()
	}
	t.Cleanup(func() {
		cancel()
		_ = client.Stop()
		h.Stop()
		_ = database.Close(db)
	})
	return e
}

// refusal is what the edge answers for a credential: nil when it serves it,
// else the refusal's code (authidentity), or its message.
func refusal(err error) *string {
	if err == nil {
		return nil
	}
	var ie *authidentity.Error
	if errors.As(err, &ie) {
		return &ie.Code
	}
	s := err.Error()
	return &s
}

func (e *agentEdge) key(key string) *string {
	_, err := e.h.ValidateAPIToken(key)
	return refusal(err)
}

func (e *agentEdge) token(token string) *string {
	_, err := e.auth.Authenticate(context.Background(), token, services.EndpointTokenAuthSetting{})
	return refusal(err)
}

func show(r *string) string {
	if r == nil {
		return "served"
	}
	return *r
}

// within waits until check answers want on every edge, d from start.
func within(t *testing.T, start time.Time, what string, want *string, check func(*agentEdge) *string, edges ...*agentEdge) {
	t.Helper()
	for _, e := range edges {
		var last *string
		ok := assertEventually(func() bool {
			last = check(e)
			return show(last) == show(want)
		}, time.Until(start.Add(suspensionBound)))
		require.True(t, ok, "%s: edge %s answers %q, want %q within %s", what, e.id, show(last), show(want), suspensionBound)
	}
	t.Logf("%s: %q on %d edge(s) %s after the change", what, show(want), len(edges), time.Since(start).Round(time.Millisecond))
}

func assertEventually(cond func() bool, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if cond() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestE2E_AgentSuspensionReachesEdgesWithin30s(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	requireSyncHandler(t)
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		writer := a
		if sdb.postgres {
			// The changes go through replica B; the edges are held by A.
			writer = startReplica(t, sdb, "node-b")
			relayed(t, a)
			relayed(t, writer)
		}
		studio := newRevocationStudio(t, a.db, idp)
		agentTokensOnly(t, a.db, studio)
		svc := studioWriter(writer)

		// An agent App with its own key and a bound token client.
		agent, _ := studio.bind(t, "agent")
		require.NoError(t, a.db.Model(agent).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
		agentKey := "agent-secret-0123456789abcdef0123456789abcdef"
		// An agent App suspended while one edge is cut off.
		offline, _ := studio.bind(t, "offline")
		require.NoError(t, a.db.Model(offline).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
		offlineKey := "offline-secret-0123456789abcdef0123456789abcdef"
		// A project member's App and key.
		member := hubKey(t, a.db, "member", key(7), true)
		owner := &models.User{Email: "member@example.test", Name: "Mia"}
		require.NoError(t, a.db.Create(owner).Error)
		require.NoError(t, a.db.Model(member).UpdateColumns(map[string]any{"kind": models.AppKindProjectMember, "managed_by_project": true, "user_id": owner.ID}).Error)
		// An agent project member's App and key (znqr.68): the membership
		// sets its status.
		agentMember := hubKey(t, a.db, "agent-member", key(8), true)
		require.NoError(t, a.db.Model(agentMember).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive, "managed_by_project": true}).Error)

		t.Cleanup(services.ForgetAgents)
		fwd1 := newForwarder(t, a.addr)
		onDemand := startAgentEdge(t, "edge-1", fwd1, false, 0, 30*time.Second)
		cut := newForwarder(t, a.addr)
		const maxAge = 5 * time.Second
		synced := startAgentEdge(t, "edge-2", cut, true, maxAge, 30*time.Second)
		waitOwner(t, a.db, "edge-1", "node-a")
		waitOwner(t, a.db, "edge-2", "node-a")
		edges := []*agentEdge{onDemand, synced}
		agentToken := idp.token(t, "agent")
		start := time.Now()
		within(t, start, sdb.name+": agent token before any change", nil, func(e *agentEdge) *string { return e.token(agentToken) }, edges...)
		within(t, start, sdb.name+": agent key before any change", nil, func(e *agentEdge) *string { return e.key(agentKey) }, edges...)
		within(t, start, sdb.name+": member key before any change", nil, func(e *agentEdge) *string { return e.key(key(7)) }, edges...)
		within(t, start, sdb.name+": agent member key before any change", nil, func(e *agentEdge) *string { return e.key(key(8)) }, edges...)

		suspended := authidentity.ErrAgentSuspended
		// Suspended: the unexpired token and the agent's own key are
		// refused with agent_suspended on both edges.
		start = time.Now()
		_, err := svc.SetAgentStatus(agent.ID, models.AgentStatusSuspended, studio.admin.ID)
		require.NoError(t, err)
		within(t, start, sdb.name+": suspended agent's token", &suspended, func(e *agentEdge) *string { return e.token(agentToken) }, edges...)
		within(t, start, sdb.name+": suspended agent's own key", &suspended, func(e *agentEdge) *string { return e.key(agentKey) }, edges...)
		require.Nil(t, onDemand.key(key(7)), "other Apps are unaffected")

		// Reactivated: served again as fast.
		start = time.Now()
		_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusActive, studio.admin.ID)
		require.NoError(t, err)
		within(t, start, sdb.name+": reactivated agent's token", nil, func(e *agentEdge) *string { return e.token(agentToken) }, edges...)
		within(t, start, sdb.name+": reactivated agent's own key", nil, func(e *agentEdge) *string { return e.key(agentKey) }, edges...)

		// A suspended project member: their App's key is refused, then
		// served again on reactivation.
		start = time.Now()
		require.NoError(t, svc.SetMemberAppActive(context.Background(), member.ID, false, models.CredentialSuspendedMembership))
		for _, e := range edges {
			e := e
			require.True(t, assertEventually(func() bool { return e.key(key(7)) != nil }, time.Until(start.Add(suspensionBound))),
				"%s: edge %s still serves the suspended member's key", sdb.name, e.id)
		}
		t.Logf("%s: suspended member's key refused on both edges %s after the change", sdb.name, time.Since(start).Round(time.Millisecond))
		start = time.Now()
		require.NoError(t, svc.SetMemberAppActive(context.Background(), member.ID, true, ""))
		within(t, start, sdb.name+": reactivated member's key", nil, func(e *agentEdge) *string { return e.key(key(7)) }, edges...)

		// A suspended agent project member (znqr.68): its App's key is
		// refused with agent_suspended, then served again on reactivation.
		start = time.Now()
		require.NoError(t, svc.SetMemberAppActive(context.Background(), agentMember.ID, false, models.CredentialSuspendedMembership))
		within(t, start, sdb.name+": suspended agent member's key", &suspended, func(e *agentEdge) *string { return e.key(key(8)) }, edges...)
		start = time.Now()
		require.NoError(t, svc.SetMemberAppActive(context.Background(), agentMember.ID, true, ""))
		within(t, start, sdb.name+": reactivated agent member's key", nil, func(e *agentEdge) *string { return e.key(key(8)) }, edges...)

		// Edges cut off during the suspension (both: the registry is
		// process-wide): the synced list stops being trusted at
		// EDGE_CREDENTIAL_SYNC_MAX_AGE, so the key is not served past it.
		within(t, time.Now(), sdb.name+": offline agent's key before the cut", nil, func(e *agentEdge) *string { return e.key(offlineKey) }, synced)
		fwd1.fail()
		cut.fail()
		require.Eventually(t, func() bool {
			return !synced.client.ControlLink().Connected && !onDemand.client.ControlLink().Connected
		}, 5*time.Second, 20*time.Millisecond)
		start = time.Now()
		_, err = svc.SetAgentStatus(offline.ID, models.AgentStatusSuspended, studio.admin.ID)
		require.NoError(t, err)
		require.True(t, assertEventually(func() bool { return synced.key(offlineKey) != nil }, maxAge+2*time.Second),
			"%s: cut off, the edge serves the key past EDGE_CREDENTIAL_SYNC_MAX_AGE", sdb.name)
		t.Logf("%s: cut off, the key is refused %s after the change (max age %s)", sdb.name, time.Since(start).Round(time.Millisecond), maxAge)
		fwd1.setUp()
		cut.setUp()
		require.Eventually(t, func() bool { return synced.client.ControlLink().Connected }, 10*time.Second, 20*time.Millisecond)
		within(t, time.Now(), sdb.name+": after reconnecting", &suspended, func(e *agentEdge) *string { return e.key(offlineKey) }, synced)
	})
}

// A missed push (the edge holds a stale suspended list) is repaired by the
// heartbeat: its agent_status_hash differs from the edge's, the edge asks
// for the full table, and within a heartbeat the reactivated agent is
// served again, and a suspended one refused again (TAS-124). The heartbeat
// here is 300 ms.
func TestE2E_AgentStatusMissedPushRecoversByHeartbeat(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true")
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		t.Cleanup(services.ForgetAgents)
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		studio := newRevocationStudio(t, a.db, idp)
		agentTokensOnly(t, a.db, studio)
		agent, _ := studio.bind(t, "agent")
		require.NoError(t, a.db.Model(agent).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
		edge := startAgentEdge(t, "edge-1", newForwarder(t, a.addr), false, 0, 300*time.Millisecond)
		waitOwner(t, a.db, "edge-1", "node-a")
		token := idp.token(t, "agent")
		within(t, time.Now(), sdb.name+": before", nil, func(e *agentEdge) *string { return e.token(token) }, edge)

		// The edge missed the reactivation: it still lists the agent.
		require.NoError(t, edge.store.ApplyAgentLists(&pb.TokenBindingTable{SuspendedAgentApps: []uint32{uint32(agent.ID)}, AgentStatusSet: true}))
		suspended := authidentity.ErrAgentSuspended
		require.Equal(t, show(&suspended), show(edge.token(token)), "the stale list refuses the agent")
		start := time.Now()
		require.True(t, assertEventually(func() bool { return edge.token(token) == nil }, 3*time.Second),
			"%s: the heartbeat repairs the list", sdb.name)
		t.Logf("%s: repaired %s after the missed push", sdb.name, time.Since(start).Round(time.Millisecond))

		// The fail-open direction: the agent is suspended, and the edge
		// then holds the lists from before, as if it missed that push. The registry is
		// checked, not a credential: the token's binding is marked off
		// with the suspension, and the hub evicts and refuses the key, so
		// those stay refused without the list.
		usable := func() bool {
			ag := services.InstalledAgents().Agent(agent.ID)
			return ag != nil && ag.Usable()
		}
		_, err := studioWriter(a).SetAgentStatus(agent.ID, models.AgentStatusSuspended, studio.admin.ID)
		require.NoError(t, err)
		require.True(t, assertEventually(func() bool { return !usable() }, 3*time.Second), "%s: suspended on the edge", sdb.name)
		require.NoError(t, edge.store.ApplyAgentLists(&pb.TokenBindingTable{AgentStatusSet: true,
			Agents: []*pb.AgentAppConfig{{AppId: uint32(agent.ID), Status: models.AgentStatusActive}}, AgentsSet: true}))
		require.True(t, usable(), "the stale list holds the agent usable")
		start = time.Now()
		require.True(t, assertEventually(func() bool { return !usable() }, 3*time.Second),
			"%s: the heartbeat repairs the missed suspension", sdb.name)
		t.Logf("%s: missed suspension repaired %s after the loss", sdb.name, time.Since(start).Round(time.Millisecond))
	})
}

// agentTokensOnly has the IdP's tokens name no human (subject mode never):
// they are the agent's own. In auto mode their sub, which differs from the
// client, is a user the agent acts for, refused until linked (TAS-84
// znqr.25).
func agentTokensOnly(t *testing.T, db *gorm.DB, studio *revocationStudio) {
	t.Helper()
	require.NoError(t, db.Model(studio.issuer).Update("subject_mode", tokenauth.SubjectModeNever).Error)
}

// An agent App switched off with its is_active flag, its status still
// active, is refused like a suspended one: by its own key and token, and as
// the actor or the subject of a token of another App's client, which only
// the edge's registry knows it by. Within a push, and after the next
// snapshot, which leaves the App out. The edge then asks for the lists
// until they are newer than that snapshot, not forever.
func TestE2E_DeactivatedAgentApp(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true")
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		t.Cleanup(services.ForgetAgents)
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		studio := newRevocationStudio(t, a.db, idp)
		agentTokensOnly(t, a.db, studio)
		svc := studioWriter(a)
		carrier, _ := studio.bind(t, "carrier")
		agent, _ := studio.bind(t, "agent")
		require.NoError(t, a.db.Model(agent).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive}).Error)
		require.NoError(t, a.db.Create(&models.AppTokenBinding{AppID: agent.ID, Kind: models.AppBindingTokenSubject, IssuerID: studio.issuer.ID, TenantID: "t",
			ClientID: "agent-subject", ApprovalStatus: models.TokenBindingApproved}).Error)

		edge := startAgentEdge(t, "edge-1", newForwarder(t, a.addr), false, 0, 300*time.Millisecond)
		waitOwner(t, a.db, "edge-1", "node-a")
		own := idp.token(t, "agent")
		// resolve is what the gateway does with a token of carrier's client
		// once it is validated (api.newResolveAgentHook).
		resolve := func(subject, actor string) *string {
			id := &authidentity.IdentityContext{AppID: carrier.ID, CredentialType: authidentity.CredentialJWT,
				Client:  &authidentity.Client{ID: "carrier"},
				Subject: &authidentity.Principal{ID: subject, Verification: authidentity.VerificationVerified}}
			if actor != "" {
				id.Actor = &authidentity.Principal{Issuer: studio.issuer.IssuerURL, ID: actor, Verification: authidentity.VerificationVerified}
			}
			got, err := services.InstalledAgents().Resolve(agentregistry.Request{Identity: id, IssuerID: studio.issuer.ID, IssuerURL: studio.issuer.IssuerURL, TenantID: "t"})
			if r := refusal(err); r != nil {
				return r
			}
			if got == nil {
				none := "served, as no agent"
				return &none
			}
			return nil
		}
		checks := map[string]func(*agentEdge) *string{
			"own token":  func(e *agentEdge) *string { return e.token(own) },
			"own key":    func(e *agentEdge) *string { return e.key("agent-secret-0123456789abcdef0123456789abcdef") },
			"as actor":   func(*agentEdge) *string { return resolve("alice", "agent-subject") },
			"as subject": func(*agentEdge) *string { return resolve("agent-subject", "") },
		}
		for name, check := range checks {
			if name != "as subject" {
				within(t, time.Now(), sdb.name+": active, "+name, nil, check, edge)
			}
		}
		ownKey := "invalid token: app is inactive" // the hub's answer for the key
		refused := func(when string) {
			t.Helper()
			for name, check := range checks {
				w := authidentity.ErrAgentSuspended
				switch name {
				case "as subject":
					w = authidentity.ErrInvalidToken // as while it was active
				case "own key":
					w = ownKey
				}
				within(t, time.Now(), sdb.name+": "+when+", "+name, &w, check, edge)
			}
		}
		_, err := svc.SetAppActive(agent.ID, false, studio.admin.ID)
		require.NoError(t, err)
		refused("deactivated")

		// The next snapshot: it does not have the App.
		require.NotEmpty(t, services.AgentsHash())
		require.NoError(t, edge.client.RequestFullSync())
		require.True(t, assertEventually(func() bool { return services.AgentsHash() == "" }, 5*time.Second), "the snapshot is newer than the lists and leaves the agent out")
		refused("after the snapshot")

		// The lists read after the snapshot: the hub reuses one for 25 s.
		require.True(t, assertEventually(func() bool { return services.AgentsHash() != "" && services.AgentStatusHash() != "" }, 35*time.Second),
			"the edge keeps asking for the full table")
		refused("with newer lists")
		require.NotEmpty(t, services.AgentsHash())
		var stored models.App
		require.NoError(t, a.db.Select("agent_status").First(&stored, agent.ID).Error)
		require.Equal(t, models.AgentStatusActive, stored.AgentStatus, "only edges are told it is suspended")

		_, err = svc.SetAppActive(agent.ID, true, studio.admin.ID)
		require.NoError(t, err)
		for name, check := range checks {
			if name != "as subject" {
				within(t, time.Now(), sdb.name+": active again, "+name, nil, check, edge)
			}
		}

		// Suspended and switched off: switching the App on alone leaves it
		// suspended.
		_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusSuspended, studio.admin.ID)
		require.NoError(t, err)
		_, err = svc.SetAppActive(agent.ID, false, studio.admin.ID)
		require.NoError(t, err)
		_, err = svc.SetAppActive(agent.ID, true, studio.admin.ID)
		require.NoError(t, err)
		ownKey = authidentity.ErrAgentSuspended
		time.Sleep(time.Second) // several heartbeats and a push
		refused("suspended, switched off and on")
		_, err = svc.SetAgentStatus(agent.ID, models.AgentStatusActive, studio.admin.ID)
		require.NoError(t, err)
		for _, name := range []string{"as actor", "own key", "own token"} {
			within(t, time.Now(), sdb.name+": resumed, "+name, nil, checks[name], edge)
		}
	})
}
