package grpc

import (
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokenAuthServer is setupTestServer on db (a pgtest database).
func tokenAuthServer(t *testing.T, db *gorm.DB) *ControlServer {
	t.Helper()
	t.Setenv("MICROGATEWAY_ENCRYPTION_KEY", testEncryptionKey)
	server, err := NewControlServer(&Config{GRPCHost: "localhost", AuthToken: testAuthToken, MaxConcurrentStreams: 100}, db)
	require.NoError(t, err)
	t.Cleanup(server.Stop) // or its background services go on into the next tests
	return server
}

// Enabled issuers travel with their URLs resolved and header values
// encrypted; a reference the hub cannot resolve arrives refused, and a
// $SECRET/ reference never leaves the hub.
func TestSnapshotTokenIssuers(t *testing.T) {
	server, db := setupTestServer(t, nil)
	key := os.Getenv("MICROGATEWAY_ENCRYPTION_KEY")
	t.Setenv("TYK_AI_SECRET_KEY", "token-auth-snapshot-test")
	secrets.SetDBRef(db)
	t.Cleanup(func() { secrets.SetDBRef(nil) })
	require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: "IDP_URL", Value: "https://idp.example.com/tenant"}))
	require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: "JWKS_TOKEN", Value: "Bearer from-secret"}))

	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.Empty(t, snap.TokenIssuers)
	assert.Nil(t, snap.TokenAuthSettings, "nothing saved: edges use the defaults")

	good := &models.TokenIssuer{Name: "Good", Slug: "good", IssuerURL: "$SECRET/IDP_URL", Audience: "api://ai", Enabled: true,
		PermissionsClaim: "roles", SubjectMode: "never", AdditionalClaims: map[string]string{"ext.org": "tyk"},
		RequestHeaders: map[string]string{"Authorization": "$SECRET/JWKS_TOKEN", "X-Literal": "literal-value"}, CABundle: "PEM"}
	broken := &models.TokenIssuer{Name: "Broken", Slug: "broken", IssuerURL: "https://broken.example.com", Enabled: true,
		RequestHeaders: map[string]string{"Authorization": "$SECRET/MISSING"}}
	off := &models.TokenIssuer{Name: "Off", Slug: "off", IssuerURL: "https://off.example.com"}
	for _, i := range []*models.TokenIssuer{good, broken, off} {
		require.NoError(t, db.Create(i).Error)
	}
	require.NoError(t, db.Model(off).Update("enabled", false).Error)

	snap, err = server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.Len(t, snap.TokenIssuers, 2, "disabled issuers are not sent")
	g, b := snap.TokenIssuers[0], snap.TokenIssuers[1]
	assert.Equal(t, uint32(good.ID), g.Id)
	assert.Equal(t, "good", g.Slug)
	assert.Equal(t, "https://idp.example.com/tenant", g.IssuerUrl, "URL reference resolved")
	assert.Equal(t, "", g.JwksUri)
	assert.Equal(t, "api://ai", g.Audience)
	assert.Equal(t, "tid", g.TenantClaim)
	assert.Equal(t, "azp", g.ClientIdClaim)
	assert.Equal(t, "sub", g.SubjectClaim)
	assert.Equal(t, "roles", g.PermissionsClaim)
	assert.Equal(t, "generic", g.Adapter, "the default adapter is sent")
	assert.Equal(t, "never", g.SubjectMode)
	assert.Equal(t, map[string]string{"ext.org": "tyk"}, g.AdditionalClaims)
	assert.Equal(t, "PEM", g.CaBundle)
	assert.True(t, g.Enabled)
	assert.Equal(t, "Bearer from-secret", decryptLikeMicrogateway(t, key, g.RequestHeadersEncrypted["Authorization"]))
	assert.Equal(t, "literal-value", decryptLikeMicrogateway(t, key, g.RequestHeadersEncrypted["X-Literal"]))
	assert.Equal(t, secrets.RefusedCredential, decryptLikeMicrogateway(t, key, b.RequestHeadersEncrypted["Authorization"]))
	for _, i := range snap.TokenIssuers {
		for _, v := range i.RequestHeadersEncrypted {
			assert.NotContains(t, v, "$SECRET/")
			assert.NotContains(t, v, "from-secret")
		}
	}

	// A URL reference that does not resolve goes out as a bare "$ENV/".
	require.NoError(t, db.Model(broken).Update("issuer_url", "$SECRET/NO_SUCH_URL").Error)
	snap, err = server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.Equal(t, secrets.EnvRefPrefix, snap.TokenIssuers[1].IssuerUrl)

	// Headers that cannot be encrypted: the issuer is still sent, without
	// them and with a bare "$ENV/" URL, so the edge refuses its tokens as
	// issuer_unusable rather than unknown_issuer.
	server.encryptionKey = "too-short"
	snap, err = server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.Len(t, snap.TokenIssuers, 2)
	assert.Equal(t, secrets.EnvRefPrefix, snap.TokenIssuers[0].IssuerUrl)
	assert.Empty(t, snap.TokenIssuers[0].RequestHeadersEncrypted)
}

// Issuers, settings and endpoint token auth count in the checksum; the
// binding table does not.
func TestSnapshotTokenAuthChecksum_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		testSnapshotTokenAuthChecksum(t, tokenAuthServer(t, db), db)
	})
}

func testSnapshotTokenAuthChecksum(t *testing.T, server *ControlServer, db *gorm.DB) {
	llms := createTestLLMs(db, "")
	require.NotEmpty(t, llms)
	app := &models.App{Name: "Bound", IsActive: true}
	require.NoError(t, app.Create(db))
	checksum := func() string {
		t.Helper()
		snap, err := server.getConfigurationSnapshot("")
		require.NoError(t, err)
		return snap.Checksum
	}
	base := checksum()

	issuer := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true,
		RequestHeaders: map[string]string{"Authorization": "Bearer x"}}
	require.NoError(t, db.Create(issuer).Error)
	withIssuer := checksum()
	assert.NotEqual(t, base, withIssuer, "an issuer moves the checksum")
	assert.Equal(t, withIssuer, checksum(), "a rebuild keeps it (header ciphertexts are digested)")

	issuer.Audience = "api://ai"
	require.NoError(t, db.Save(issuer).Error)
	edited := checksum()
	assert.NotEqual(t, withIssuer, edited, "an issuer change moves it")
	issuer.RequestHeaders = map[string]string{"Authorization": "Bearer y"}
	require.NoError(t, db.Save(issuer).Error)
	newHeader := checksum()
	assert.NotEqual(t, edited, newHeader, "a header value change moves it")

	s := models.DefaultTokenAuthSettings()
	require.NoError(t, models.SaveTokenAuthSettings(db, &s))
	saved := checksum()
	assert.NotEqual(t, newHeader, saved, "saved settings move it")
	s.TokenLeewaySeconds = 0
	require.NoError(t, models.SaveTokenAuthSettings(db, &s))
	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.NotEqual(t, saved, snap.Checksum, "a settings change moves it")
	require.NotNil(t, snap.TokenAuthSettings)
	assert.Equal(t, int32(0), snap.TokenAuthSettings.TokenLeewaySeconds)
	assert.Equal(t, int32(3600), snap.TokenAuthSettings.JwksCacheTtlSeconds)
	settingsChanged := snap.Checksum

	// A binding is not in the snapshot.
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: issuer.ID, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)
	assert.Equal(t, settingsChanged, checksum(), "a binding does not move the checksum")

	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: llms[0].ID, Enabled: true, IssuerIDs: []uint{issuer.ID}}))
	snap, err = server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.NotEqual(t, settingsChanged, snap.Checksum, "endpoint token auth moves it")
	for _, l := range snap.Llms {
		if l.Id == uint32(llms[0].ID) {
			require.NotNil(t, l.TokenAuth)
			assert.True(t, l.TokenAuth.Enabled)
			assert.Equal(t, []uint32{uint32(issuer.ID)}, l.TokenAuth.IssuerIds)
			assert.False(t, l.TokenAuth.AllowAppKeys)
		} else {
			assert.Nil(t, l.TokenAuth)
		}
	}

	// Turned off: the endpoint has none again, and the snapshot is as before.
	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeLLM, ObjectID: llms[0].ID, Enabled: false}))
	assert.Equal(t, settingsChanged, checksum())
}

// Every endpoint kind carries its token auth.
func TestSnapshotEndpointTokenAuthOnEveryEndpoint(t *testing.T) {
	server, db := setupTestServer(t, nil)
	tool := &models.Tool{Name: "Tool", ToolType: models.ToolTypeREST}
	require.NoError(t, db.Create(tool).Error)
	ds := &models.Datasource{Name: "DS", Active: true}
	require.NoError(t, db.Create(ds).Error)
	plugin := &models.Plugin{Name: "Endpoint", Command: "file:///bin/true", HookType: "custom_endpoint", IsActive: true}
	require.NoError(t, db.Create(plugin).Error)
	for typ, id := range map[string]uint{models.EndpointTypeTool: tool.ID, models.EndpointTypeDatasource: ds.ID, models.EndpointTypePlugin: plugin.ID} {
		require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: typ, ObjectID: id, Enabled: true, AllowAppKeys: true}))
	}
	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	found := 0
	for _, x := range snap.Tools {
		if x.Id == uint32(tool.ID) && x.TokenAuth != nil && x.TokenAuth.AllowAppKeys {
			found++
		}
	}
	for _, x := range snap.Datasources {
		if x.Id == uint32(ds.ID) && x.TokenAuth != nil && x.TokenAuth.AllowAppKeys {
			found++
		}
	}
	for _, x := range snap.Plugins {
		if x.Id == uint32(plugin.ID) && x.TokenAuth != nil && x.TokenAuth.AllowAppKeys {
			found++
		}
	}
	assert.Equal(t, 3, found, "tool, datasource and plugin endpoint carry their token auth")
}

// system.token_auth.changed recomputes the checksum and marks edges
// pending.
func TestTokenAuthChangedMarksEdgesPending(t *testing.T) {
	server, db := setupTestServer(t, nil)
	edge := models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered, SyncStatus: models.EdgeSyncStatusInSync}
	require.NoError(t, db.Create(&edge).Error)
	server.onConfigurationChanged(topicTokenAuthChanged, eventbridge.Event{ID: "0"})
	require.NoError(t, db.Model(&models.EdgeInstance{}).Where("edge_id = ?", "edge-1").Update("sync_status", models.EdgeSyncStatusInSync).Error)

	require.NoError(t, db.Create(&models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}).Error)
	ev, err := eventbridge.NewEvent(topicTokenAuthChanged, "control", eventbridge.DirLocal, map[string]any{})
	require.NoError(t, err)
	server.eventBus.Publish(ev)
	require.Eventually(t, func() bool {
		var e models.EdgeInstance
		require.NoError(t, db.Where("edge_id = ?", "edge-1").First(&e).Error)
		return e.SyncStatus == models.EdgeSyncStatusPending
	}, 5*time.Second, 20*time.Millisecond)
}

// bindingIssuer creates issuer 1, enabled, which the binding tests bind
// clients of.
func bindingIssuer(t *testing.T, db *gorm.DB) *models.TokenIssuer {
	t.Helper()
	is := &models.TokenIssuer{ID: 1, Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(is).Error)
	return is
}

func tokenBindingMessages(stream *fakeEdgeStream) []*pb.TokenBindingTable {
	var out []*pb.TokenBindingTable
	for _, m := range stream.sent() {
		if tb := m.GetTokenBindings(); tb != nil {
			out = append(out, tb)
		}
	}
	return out
}

// The binding table of the edge's namespace: in full when the stream
// opens and on request, as a delta from what was sent on a change, its
// hash on every heartbeat.
func TestTokenBindingTableOnTheStream_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		testTokenBindingTableOnTheStream(t, tokenAuthServer(t, db), db)
	})
}

func testTokenBindingTableOnTheStream(t *testing.T, server *ControlServer, db *gorm.DB) {
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered}).Error)
	bindingIssuer(t, db)

	app := func(name, ns string, active bool) *models.App {
		a := &models.App{Name: name, Namespace: ns, IsActive: true}
		require.NoError(t, a.Create(db))
		require.NoError(t, a.ActivateCredential(db), "an approved App: its key is served")
		if !active {
			require.NoError(t, db.Model(a).Update("is_active", false).Error)
		}
		return a
	}
	bind := func(a *models.App, client, status string) {
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, TenantID: "t", ClientID: client, ApprovalStatus: status}).Error)
	}
	global, eu, us := app("global", "", true), app("eu", "eu", true), app("us", "us", true)
	inactive, pending := app("inactive", "", false), app("pending", "", true)
	bind(global, "global-client", models.TokenBindingApproved)
	bind(eu, "eu-client", models.TokenBindingApproved)
	bind(us, "us-client", models.TokenBindingApproved)
	bind(inactive, "inactive-client", models.TokenBindingApproved)
	bind(pending, "pending-client", models.TokenBindingPending)

	// A namespace's table: its own Apps and the global ones.
	euTable, err := liveTokenBindings(db, "eu")
	require.NoError(t, err)
	assert.Equal(t, tokenbinding.Table{
		{IssuerID: 1, TenantID: "t", ClientID: "global-client"}:   {AppID: uint32(global.ID)},
		{IssuerID: 1, TenantID: "t", ClientID: "eu-client"}:       {AppID: uint32(eu.ID)},
		{IssuerID: 1, TenantID: "t", ClientID: "inactive-client"}: {AppID: uint32(inactive.ID), Off: true},
	}, euTable)

	stream, stop := connect(t, server, "edge-1", "default")
	defer stop()
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 1 }, 5*time.Second, 10*time.Millisecond)
	first := tokenBindingMessages(stream)[0]
	assert.True(t, first.Full)
	table := tokenbinding.FromProto(first.Bindings)
	assert.Equal(t, tokenbinding.Table{
		{IssuerID: 1, TenantID: "t", ClientID: "global-client"}:   {AppID: uint32(global.ID)},
		{IssuerID: 1, TenantID: "t", ClientID: "inactive-client"}: {AppID: uint32(inactive.ID), Off: true},
	}, table, "approved bindings of the edge's namespace only, an inactive App's marked off")
	assert.Equal(t, table.Hash(), first.Hash)

	// A heartbeat announces the hash.
	heartbeat(stream, "edge-1")
	require.Eventually(t, func() bool {
		for _, m := range stream.sent() {
			if hb := m.GetHeartbeatResponse(); hb != nil {
				return hb.TokenBindingHash == first.Hash
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	// A change is pushed as a delta from the table sent, after the
	// debounce, once for several changes.
	require.NoError(t, db.Model(pending).Update("is_active", true).Error)
	require.NoError(t, db.Model(&models.AppTokenBinding{}).Where("app_id = ?", pending.ID).Update("approval_status", models.TokenBindingApproved).Error)
	require.NoError(t, models.DeleteAppTokenBinding(db, global.ID))
	for i := 0; i < 3; i++ {
		ev, err := eventbridge.NewEvent(topicTokenBindingsChanged, "control", eventbridge.DirLocal, map[string]any{})
		require.NoError(t, err)
		server.eventBus.Publish(ev)
	}
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 2 }, 5*time.Second, 20*time.Millisecond)
	delta := tokenBindingMessages(stream)[1]
	assert.False(t, delta.Full)
	assert.Equal(t, first.Hash, delta.BaseHash)
	require.Len(t, delta.Bindings, 1)
	assert.Equal(t, "pending-client", delta.Bindings[0].ClientId)
	require.Len(t, delta.Removed, 1)
	assert.Equal(t, "global-client", delta.Removed[0].ClientId)
	applied, err := tokenbinding.Apply(table, first.Hash, delta)
	require.NoError(t, err)
	assert.Equal(t, delta.Hash, applied.Hash())

	// Nothing changed: nothing is sent.
	<-server.pushTokenBindings()
	assert.Len(t, tokenBindingMessages(stream), 2)

	// Asked for: the full table.
	stream.in <- &pb.EdgeMessage{Message: &pb.EdgeMessage_TokenBindingRequest{TokenBindingRequest: &pb.TokenBindingTableRequest{Hash: "stale"}}}
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) == 3 }, 5*time.Second, 10*time.Millisecond)
	again := tokenBindingMessages(stream)[2]
	assert.True(t, again.Full)
	assert.Equal(t, delta.Hash, again.Hash)
	assert.Equal(t, applied, tokenbinding.FromProto(again.Bindings))
}

// A binding change while an edge is disconnected (its Stream nil until the
// stale sweep removes it) or its stream has ended skips that edge; it gets
// the full table when it registers again. It used to dereference the nil
// Stream in the debounce goroutine and take Studio down.
func TestPushTokenBindingsSkipsDisconnectedEdges(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	a := &models.App{Name: "a", IsActive: true}
	require.NoError(t, a.Create(db))
	require.NoError(t, a.ActivateCredential(db))
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)

	ended := newFakeEdgeStream()
	ended.cancel()
	live := newFakeEdgeStream()
	server.edgeMutex.Lock()
	server.edgeConnections["gone"] = &EdgeInstanceConnection{EdgeID: "gone", Namespace: "default", Status: "disconnected"}
	server.edgeConnections["ended"] = &EdgeInstanceConnection{EdgeID: "ended", Namespace: "default", Stream: ended, LastHeartbeat: time.Now()}
	server.edgeConnections["live"] = &EdgeInstanceConnection{EdgeID: "live", Namespace: "default", Stream: live, LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()

	assert.NotPanics(t, func() { <-server.pushTokenBindings() })
	assert.Empty(t, tokenBindingMessages(ended))
	require.Len(t, tokenBindingMessages(live), 1)
	assert.True(t, tokenBindingMessages(live)[0].Full, "nothing sent before: the full table")
}

// tokenBindingReads observes the queries that read the binding table
// (liveTokenBindings reads with Scan: the row callbacks).
type tokenBindingReads struct {
	n atomic.Int32
	// during, when set, runs inside each such query.
	during atomic.Pointer[func()]
}

// tokenBindingReadsServer is setupTestServer with tokenBindingReads hooked
// into its database. The hooks are registered before the server starts its
// goroutines: registering a gorm callback while queries run is a data race.
func tokenBindingReadsServer(t *testing.T) (*ControlServer, *gorm.DB, *tokenBindingReads) {
	t.Helper()
	t.Setenv("MICROGATEWAY_ENCRYPTION_KEY", testEncryptionKey)
	db := setupTestDB(t)
	reads := &tokenBindingReads{}
	hook := func(tx *gorm.DB) {
		if tx.Statement.Table != "app_token_bindings" {
			return
		}
		reads.n.Add(1)
		if f := reads.during.Load(); f != nil {
			(*f)()
		}
	}
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register("test:token_binding_reads", hook))
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:token_binding_reads", hook))
	server, err := NewControlServer(&Config{GRPCHost: "localhost", AuthToken: testAuthToken, MaxConcurrentStreams: 100}, db)
	require.NoError(t, err)
	t.Cleanup(server.Stop) // or its background services go on into the next tests
	return server, db, reads
}

// liveTestApp creates a global App whose binding would be live: the App
// and its key active.
func liveTestApp(t *testing.T, db *gorm.DB) *models.App {
	t.Helper()
	a := &models.App{Name: "a", IsActive: true}
	require.NoError(t, a.Create(db))
	require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", a.CredentialID).Update("active", true).Error)
	return a
}

// enabledTestIssuer creates the enabled issuer 1 that test bindings use: a
// binding is live only with its issuer enabled.
func enabledTestIssuer(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Create(&models.TokenIssuer{ID: 1, Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}).Error)
}

// A push reads each namespace's table once, whatever the number of its
// edges. (Visor on #1256)
func TestPushTokenBindingsReadsANamespaceOnce(t *testing.T) {
	server, db, reads := tokenBindingReadsServer(t)
	t.Cleanup(server.Stop)
	enabledTestIssuer(t, db)
	a := liveTestApp(t, db)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)

	streams := map[string]*fakeEdgeStream{}
	server.edgeMutex.Lock()
	for id, ns := range map[string]string{"d1": "default", "d2": "", "eu1": "eu"} {
		streams[id] = newFakeEdgeStream()
		server.edgeConnections[id] = &EdgeInstanceConnection{EdgeID: id, Namespace: ns, Stream: streams[id], LastHeartbeat: time.Now()}
	}
	server.edgeMutex.Unlock()
	reads.n.Store(0)

	<-server.pushTokenBindings()
	for id, st := range streams {
		require.Len(t, tokenBindingMessages(st), 1, id)
	}
	assert.EqualValues(t, 2, reads.n.Load(), "one read per namespace (default and eu), not per edge")
	assert.Same(t, tokenBindingMessages(streams["d1"])[0], tokenBindingMessages(streams["d2"])[0], "one full table built per namespace")

	// A change: the delta is built once for the namespace's edges too.
	b := liveTestApp(t, db)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: b.ID, IssuerID: 1, ClientID: "c2", ApprovalStatus: models.TokenBindingApproved}).Error)
	server.tokenBindingTables.invalidate()
	<-server.pushTokenBindings()
	for id, st := range streams {
		require.Len(t, tokenBindingMessages(st), 2, id)
		assert.False(t, tokenBindingMessages(st)[1].Full, id)
	}
	assert.Same(t, tokenBindingMessages(streams["d1"])[1], tokenBindingMessages(streams["d2"])[1], "one delta built per namespace")
	assert.NotSame(t, tokenBindingMessages(streams["d1"])[1], tokenBindingMessages(streams["eu1"])[1])
}

// Heartbeats read the cached hash; a change event drops it, so the next
// heartbeat carries the changed table's hash. (Visor on #1256)
func TestTokenBindingHashIsCachedUntilAChange(t *testing.T) {
	server, db, reads := tokenBindingReadsServer(t)
	t.Cleanup(server.Stop)
	enabledTestIssuer(t, db)
	a := liveTestApp(t, db)
	reads.n.Store(0)

	empty := server.heartbeatTokenState("default").hash
	assert.Equal(t, empty, server.heartbeatTokenState("default").hash)
	assert.EqualValues(t, 1, reads.n.Load(), "the second heartbeat reads the cache")

	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)
	assert.Equal(t, empty, server.heartbeatTokenState("default").hash, "no event yet: the cached hash")
	ev, err := eventbridge.NewEvent(topicTokenBindingsChanged, "control", eventbridge.DirLocal, map[string]any{})
	require.NoError(t, err)
	server.eventBus.Publish(ev)
	want := tokenbinding.Table{{IssuerID: 1, ClientID: "c"}: {AppID: uint32(a.ID)}}.Hash()
	require.Eventually(t, func() bool { return server.heartbeatTokenState("default").hash == want }, 5*time.Second, 10*time.Millisecond)

	// A change while the table is read: what was read is not cached over
	// it, so the next heartbeat reads again.
	server.tokenBindingTables.invalidate()
	change := server.tokenBindingTables.invalidate
	reads.during.Store(&change)
	before := reads.n.Load()
	server.heartbeatTokenState("default")
	reads.during.Store(nil)
	server.heartbeatTokenState("default")
	assert.EqualValues(t, before+2, reads.n.Load(), "the read that met a change was not cached")
}

// An unlicensed namespace's edges get the empty binding table, in pushes
// and in the heartbeat hash, like no configuration; the same App's binding
// reaches a licensed namespace. (Visor on #1256)
func TestTokenBindingsWithheldFromUnlicensedNamespaces(t *testing.T) {
	server, db := licensedTestServer(t, 1)
	t.Cleanup(server.Stop)
	enabledTestIssuer(t, db)
	a := liveTestApp(t, db)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)
	admitted, err := server.entitlementsService().AdmitNamespace(db, "team-a")
	require.NoError(t, err)
	require.True(t, admitted)

	want := tokenbinding.Table{{IssuerID: 1, ClientID: "c"}: {AppID: uint32(a.ID)}}
	assert.Equal(t, want.Hash(), server.heartbeatTokenState("team-a").hash)
	assert.Equal(t, tokenbinding.Table{}.Hash(), server.heartbeatTokenState("team-b").hash, "unlicensed: the empty table's hash")

	licensed, unlicensed := newFakeEdgeStream(), newFakeEdgeStream()
	server.edgeMutex.Lock()
	server.edgeConnections["a"] = &EdgeInstanceConnection{EdgeID: "a", Namespace: "team-a", Stream: licensed, LastHeartbeat: time.Now()}
	server.edgeConnections["b"] = &EdgeInstanceConnection{EdgeID: "b", Namespace: "team-b", Stream: unlicensed, LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()
	<-server.pushTokenBindings()
	require.Len(t, tokenBindingMessages(licensed), 1)
	assert.Equal(t, want, tokenbinding.FromProto(tokenBindingMessages(licensed)[0].Bindings))
	require.Len(t, tokenBindingMessages(unlicensed), 1)
	assert.Empty(t, tokenBindingMessages(unlicensed)[0].Bindings)
}

// Stop cancels a scheduled push, and no push is scheduled after it.
// (Visor on #1256)
func TestStopCancelsTheTokenBindingsPush(t *testing.T) {
	server, _ := setupTestServer(t, nil)
	server.tokenBindingsChanged()
	server.Stop()
	server.tokenBindingsPushMu.Lock()
	assert.Nil(t, server.tokenBindingsPushTimer)
	server.tokenBindingsPushMu.Unlock()
	server.tokenBindingsChanged()
	server.tokenBindingsPushMu.Lock()
	assert.Nil(t, server.tokenBindingsPushTimer, "nothing scheduled once stopping")
	server.tokenBindingsPushMu.Unlock()
}

// blockingEdgeStream is an edge stream whose sends block until released,
// like a slow edge whose gRPC flow-control window is full.
type blockingEdgeStream struct {
	*fakeEdgeStream
	release chan struct{}
	sends   atomic.Int32
}

func (b *blockingEdgeStream) Send(m *pb.ControlMessage) error {
	b.sends.Add(1)
	<-b.release
	return b.fakeEdgeStream.Send(m)
}

// A slow edge delays no other edge's push, and holds at most one push:
// while it is still sending, later pushes mark it instead, and once its
// send returns it is sent the table then current, without waiting for a
// heartbeat or another push. (Visor on #1256; .54)
func TestPushTokenBindingsSlowEdgeDelaysNoOther(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	enabledTestIssuer(t, db)
	a := liveTestApp(t, db)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)

	slow := &blockingEdgeStream{fakeEdgeStream: newFakeEdgeStream(), release: make(chan struct{})}
	fast := newFakeEdgeStream()
	server.edgeMutex.Lock()
	server.edgeConnections["slow"] = &EdgeInstanceConnection{EdgeID: "slow", Namespace: "default", Stream: slow, LastHeartbeat: time.Now()}
	server.edgeConnections["fast"] = &EdgeInstanceConnection{EdgeID: "fast", Namespace: "default", Stream: fast, LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()

	first := server.pushTokenBindings()
	require.Eventually(t, func() bool { return len(tokenBindingMessages(fast)) == 1 }, 10*time.Second, 5*time.Millisecond,
		"the fast edge gets the push while the slow one blocks")
	// Its sender may start later than the fast edge's. One that has not read
	// the table yet would send the changes below with its first message.
	require.Eventually(t, func() bool { return slow.sends.Load() == 1 }, 10*time.Second, 5*time.Millisecond,
		"the push to the slow edge is in flight")

	// Two more changes while the slow edge is still sending its first.
	for i, client := range []string{"c2", "c3"} {
		b := liveTestApp(t, db)
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: b.ID, IssuerID: 1, ClientID: client, ApprovalStatus: models.TokenBindingApproved}).Error)
		server.tokenBindingTables.invalidate()
		<-server.pushTokenBindings() // the slow edge is skipped, so this returns
		// The fast edge's previous sender may not have ended yet. It then
		// sends this change, and the push did not wait for it.
		require.Eventually(t, func() bool { return len(tokenBindingMessages(fast)) == i+2 }, 10*time.Second, 5*time.Millisecond,
			"the fast edge gets change %d", i+1)
	}
	assert.EqualValues(t, 1, slow.sends.Load(), "one push in flight to the slow edge, none piled up")

	close(slow.release)
	<-first
	got := tokenBindingMessages(slow.fakeEdgeStream)
	require.Len(t, got, 2, "the push in flight, then one catch-up for both changes")
	assert.True(t, got[0].Full)
	assert.False(t, got[1].Full, "the catch-up is the delta from what it holds")
	assert.Equal(t, server.heartbeatTokenState("default").hash, got[1].Hash, "current without a heartbeat or another push")
	assert.False(t, server.edgeConnections["slow"].tokenBindings.pushing.Load(), "its sender has ended")

	// Free again: the next change reaches it as before.
	b := liveTestApp(t, db)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: b.ID, IssuerID: 1, ClientID: "c4", ApprovalStatus: models.TokenBindingApproved}).Error)
	server.tokenBindingTables.invalidate()
	<-server.pushTokenBindings()
	require.Len(t, tokenBindingMessages(slow.fakeEdgeStream), 3)
	assert.Equal(t, server.heartbeatTokenState("default").hash, tokenBindingMessages(slow.fakeEdgeStream)[2].Hash)
}

// A sender whose edge reconnected while it was sending sends its catch-up
// to no superseded stream: the new connection was sent the full table when
// it registered, and later pushes reach it. (Visor on #1280)
func TestPushTokenBindingsCatchUpSkipsASupersededStream(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	enabledTestIssuer(t, db)
	a := liveTestApp(t, db)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: a.ID, IssuerID: 1, ClientID: "c", ApprovalStatus: models.TokenBindingApproved}).Error)

	old := &blockingEdgeStream{fakeEdgeStream: newFakeEdgeStream(), release: make(chan struct{})}
	server.edgeMutex.Lock()
	server.edgeConnections["e"] = &EdgeInstanceConnection{EdgeID: "e", Namespace: "default", Stream: old, LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()
	first := server.pushTokenBindings()
	require.Eventually(t, func() bool { return old.sends.Load() == 1 }, time.Second, 5*time.Millisecond)

	// A change marks the busy sender; then the edge reconnects on a new
	// stream while the old one is still open.
	b := liveTestApp(t, db)
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: b.ID, IssuerID: 1, ClientID: "c2", ApprovalStatus: models.TokenBindingApproved}).Error)
	server.tokenBindingTables.invalidate()
	<-server.pushTokenBindings()
	server.edgeMutex.Lock()
	server.edgeConnections["e"] = &EdgeInstanceConnection{EdgeID: "e", Namespace: "default", Stream: newFakeEdgeStream(), LastHeartbeat: time.Now()}
	server.edgeMutex.Unlock()

	close(old.release)
	<-first
	assert.Len(t, tokenBindingMessages(old.fakeEdgeStream), 1, "no catch-up on the superseded stream")
}

// TAS-84 znqr.49: enabled SPIFFE trust domains travel to edges and count in
// the checksum; disabled ones do not.
func TestSnapshotSPIFFETrustDomains(t *testing.T) {
	server, db := setupTestServer(t, nil)
	checksum := func() (*pb.ConfigurationSnapshot, string) {
		t.Helper()
		snap, err := server.getConfigurationSnapshot("")
		require.NoError(t, err)
		return snap, snap.Checksum
	}
	snap, base := checksum()
	assert.Empty(t, snap.SpiffeTrustDomains)

	bundle := `{"keys":[{"kty":"EC","use":"jwt-svid","kid":"k1"}]}`
	on := &models.SPIFFETrustDomain{Name: "Prod", TrustDomain: "example.org", Audiences: []string{"gw", "gw2"}, BundleSource: "static", StaticBundle: bundle, Enabled: true}
	web := &models.SPIFFETrustDomain{Name: "Web", TrustDomain: "web.example", Audiences: []string{"gw"}, BundleSource: "https_web",
		BundleEndpointURL: "https://spire.web.example/bundle", CABundle: "PEM", Enabled: true}
	off := &models.SPIFFETrustDomain{Name: "Off", TrustDomain: "off.example", Audiences: []string{"gw"}, StaticBundle: bundle}
	for _, d := range []*models.SPIFFETrustDomain{on, web, off} {
		require.NoError(t, db.Create(d).Error)
	}
	require.NoError(t, db.Model(off).Update("enabled", false).Error)

	snap, with := checksum()
	assert.NotEqual(t, base, with, "a trust domain moves the checksum")
	require.Len(t, snap.SpiffeTrustDomains, 2, "disabled trust domains are not sent")
	assert.Equal(t, &pb.SPIFFETrustDomainConfig{Id: uint32(on.ID), Name: "Prod", TrustDomain: "example.org", Audiences: []string{"gw", "gw2"},
		BundleSource: "static", StaticBundle: bundle}, snap.SpiffeTrustDomains[0])
	w := snap.SpiffeTrustDomains[1]
	assert.Equal(t, "https_web", w.BundleSource)
	assert.Equal(t, "https://spire.web.example/bundle", w.BundleEndpointUrl)
	assert.Equal(t, "PEM", w.CaBundle)

	on.Audiences = []string{"gw"}
	require.NoError(t, db.Save(on).Error)
	_, edited := checksum()
	assert.NotEqual(t, with, edited, "a change moves it")

	require.NoError(t, db.Model(on).Update("enabled", false).Error)
	require.NoError(t, db.Model(web).Update("enabled", false).Error)
	_, none := checksum()
	assert.Equal(t, base, none, "all disabled: as before")
}
