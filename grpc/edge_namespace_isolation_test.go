package grpc

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	grpclib "google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/credsync"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// isolationHub serves server over an in-memory connection, through the real
// interceptors, and returns a client.
func isolationHub(t *testing.T, server *ControlServer) pb.ConfigurationSyncServiceClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	go func() { _ = server.Serve(lis) }()
	conn, err := grpclib.NewClient("passthrough:///bufnet",
		grpclib.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpclib.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return pb.NewConfigurationSyncServiceClient(conn)
}

// as is ctx presenting token the way an edge does.
func as(token string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "authorization", "Bearer "+token)
}

// enterpriseHub is a replica with Enterprise namespace handling (requested
// namespaces kept) on db.
func enterpriseHub(t *testing.T, db *gorm.DB) *ControlServer {
	t.Helper()
	s := replicaServer(t, db, "node-a")
	s.edgeManagementService = passthroughNamespaces{}
	return s
}

// streamRegister opens a stream as token, registers edgeID naming ns and
// returns the stream's first answer: the registration response, or the
// error that ended the stream.
func streamRegister(t *testing.T, client pb.ConfigurationSyncServiceClient, token, edgeID, ns string) (*pb.ControlMessage, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(as(token), 10*time.Second)
	t.Cleanup(cancel)
	stream, err := client.SubscribeToChanges(ctx)
	require.NoError(t, err)
	require.NoError(t, stream.Send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{
		Registration: &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: ns, Version: "test"}}}))
	return stream.Recv()
}

// E-H4: a token for team-a is refused, on every RPC, when the request names
// team-b or an edge registered in team-b. An unknown edge ID cannot choose
// a namespace: it registers in the token's.
func TestEdgeNamespaceIsolation_EveryRPC_Postgres(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		server := enterpriseHub(t, db)
		client := isolationHub(t, server)
		tokA, _, err := models.NewEdgeToken(db, "team-a", "a", 1)
		require.NoError(t, err)
		tokB, _, err := models.NewEdgeToken(db, "team-b", "b", 1)
		require.NoError(t, err)
		_, err = client.RegisterEdge(as(tokB), &pb.EdgeRegistrationRequest{EdgeId: "edge-b", Version: "1"})
		require.NoError(t, err)

		// Credential sync answers for the namespace it is handed: a stub
		// handler, so the refusal (not Unimplemented) is what is tested.
		credsync.Register(func(_ credsync.Source, _ *pb.CredentialSyncRequest, out grpclib.ServerStreamingServer[pb.CredentialSyncPage]) error {
			return out.Send(&pb.CredentialSyncPage{Last: true})
		})
		t.Cleanup(func() { credsync.Register(nil) })

		rpcs := map[string]func(ctx context.Context, edgeID, ns string) error{
			"RegisterEdge": func(ctx context.Context, edgeID, ns string) error {
				_, err := client.RegisterEdge(ctx, &pb.EdgeRegistrationRequest{EdgeId: edgeID, EdgeNamespace: ns, Version: "1"})
				return err
			},
			"GetFullConfiguration": func(ctx context.Context, edgeID, ns string) error {
				_, err := client.GetFullConfiguration(ctx, &pb.ConfigurationRequest{EdgeId: edgeID, EdgeNamespace: ns})
				return err
			},
			"ValidateToken": func(ctx context.Context, edgeID, ns string) error {
				_, err := client.ValidateToken(ctx, &pb.TokenValidationRequest{Token: "x", EdgeId: edgeID, EdgeNamespace: ns})
				return err
			},
			"SendAnalyticsPulse": func(ctx context.Context, edgeID, ns string) error {
				_, err := client.SendAnalyticsPulse(ctx, &pb.AnalyticsPulse{EdgeId: edgeID, EdgeNamespace: ns})
				return err
			},
			"SendPluginControlBatch": func(ctx context.Context, edgeID, ns string) error {
				_, err := client.SendPluginControlBatch(ctx, &pb.PluginControlBatch{EdgeId: edgeID, EdgeNamespace: ns})
				return err
			},
			"ProvisionTokenClient": func(ctx context.Context, edgeID, ns string) error {
				_, err := client.ProvisionTokenClient(ctx, &pb.ProvisionTokenClientRequest{IssuerId: 1, ClientId: "c", EdgeId: edgeID, EdgeNamespace: ns})
				return err
			},
			"SyncTokenUser": func(ctx context.Context, edgeID, ns string) error {
				_, err := client.SyncTokenUser(ctx, &pb.SyncTokenUserRequest{IssuerId: 1, Token: "t", EdgeId: edgeID, EdgeNamespace: ns})
				return err
			},
			"SyncCredentials": func(ctx context.Context, edgeID, ns string) error {
				stream, err := client.SyncCredentials(ctx, &pb.CredentialSyncRequest{EdgeId: edgeID, EdgeNamespace: ns, HashVersion: "v1"})
				if err != nil {
					return err
				}
				for {
					if _, err := stream.Recv(); err != nil {
						if err == io.EOF {
							return nil
						}
						return err
					}
				}
			},
			"SubscribeToChanges": func(_ context.Context, edgeID, ns string) error {
				_, err := streamRegister(t, client, tokA, edgeID, ns)
				return err
			},
		}
		// Only an edge ID, no namespace.
		edgeOnly := map[string]func(ctx context.Context, edgeID string) error{
			"SendHeartbeat": func(ctx context.Context, edgeID string) error {
				_, err := client.SendHeartbeat(ctx, &pb.HeartbeatRequest{EdgeId: edgeID})
				return err
			},
			"UnregisterEdge": func(ctx context.Context, edgeID string) error {
				_, err := client.UnregisterEdge(ctx, &pb.EdgeUnregistrationRequest{EdgeId: edgeID})
				return err
			},
		}

		for name, call := range rpcs {
			t.Run(name+"/names another namespace", func(t *testing.T) {
				err := call(as(tokA), "edge-new-"+name, "team-b")
				assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
				assert.Contains(t, status.Convert(err).Message(), `token is for namespace "team-a"`)
			})
			t.Run(name+"/another namespace's edge", func(t *testing.T) {
				err := call(as(tokA), "edge-b", "")
				assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
				assert.Contains(t, status.Convert(err).Message(), `registered in namespace "team-b"`)
			})
		}
		for name, call := range edgeOnly {
			t.Run(name+"/another namespace's edge", func(t *testing.T) {
				err := call(as(tokA), "edge-b")
				assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
			})
		}

		// Nothing above touched edge-b.
		row := streamEdgeRow(t, db, "edge-b")
		assert.Equal(t, "team-b", row.Namespace)
		assert.Equal(t, models.EdgeStatusRegistered, row.Status)

		// A key of another namespace's App is answered as an unknown key,
		// with nothing about the App; the namespace's own and global Apps'
		// keys validate.
		owner := models.User{Email: "iso@example.com", Name: "iso"}
		require.NoError(t, db.Create(&owner).Error)
		for _, k := range []struct{ secret, ns string }{{"key-of-b", "team-b"}, {"key-of-a", "team-a"}, {"key-global", ""}} {
			cred := &models.Credential{KeyID: k.secret + "-id", Secret: k.secret, Active: true}
			require.NoError(t, db.Create(cred).Error)
			require.NoError(t, db.Create(&models.App{Name: "app-" + k.secret, UserID: owner.ID, CredentialID: cred.ID, IsActive: true, Namespace: k.ns}).Error)
		}
		v, err := client.ValidateToken(as(tokA), &pb.TokenValidationRequest{Token: "key-of-b"})
		require.NoError(t, err)
		assert.False(t, v.Valid)
		assert.Equal(t, "Invalid token", v.ErrorMessage)
		assert.Zero(t, v.AppId)
		assert.Empty(t, v.AppName)
		assert.Nil(t, v.App)
		for _, key := range []string{"key-of-a", "key-global"} {
			v, err := client.ValidateToken(as(tokA), &pb.TokenValidationRequest{Token: key})
			require.NoError(t, err)
			assert.True(t, v.Valid, key)
			assert.NotNil(t, v.App, key)
		}
		v, err = client.ValidateToken(as(testAuthToken), &pb.TokenValidationRequest{Token: "key-of-a"})
		require.NoError(t, err)
		assert.False(t, v.Valid, "the shared token is for the default namespace")

		// An unknown edge ID registers in the token's namespace.
		_, err = client.RegisterEdge(as(tokA), &pb.EdgeRegistrationRequest{EdgeId: "edge-a", Version: "1"})
		require.NoError(t, err)
		assert.Equal(t, "team-a", streamEdgeRow(t, db, "edge-a").Namespace)
		// It restarts in the same namespace, named or not.
		_, err = client.RegisterEdge(as(tokA), &pb.EdgeRegistrationRequest{EdgeId: "edge-a", EdgeNamespace: "team-a", Version: "2"})
		require.NoError(t, err)
		msg, err := streamRegister(t, client, tokA, "edge-a", "")
		require.NoError(t, err)
		assert.True(t, msg.GetRegistrationResponse().GetSuccess())
		// Another namespace's token cannot take it over.
		_, err = client.RegisterEdge(as(tokB), &pb.EdgeRegistrationRequest{EdgeId: "edge-a", Version: "3"})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Contains(t, status.Convert(err).Message(), "an administrator must delete the edge")
		assert.Equal(t, "team-a", streamEdgeRow(t, db, "edge-a").Namespace)
	})
}

// The legacy shared token authenticates the default namespace only; in
// Community Edition every namespace is the default one, so bundled edges
// (any EDGE_NAMESPACE) work as before.
func TestEdgeNamespaceIsolation_LegacyToken_Postgres(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		ent := enterpriseHub(t, db)
		client := isolationHub(t, ent)
		_, err := client.RegisterEdge(as(testAuthToken), &pb.EdgeRegistrationRequest{EdgeId: "edge-d", Version: "1"})
		require.NoError(t, err)
		assert.Equal(t, models.DefaultNamespace, streamEdgeRow(t, db, "edge-d").Namespace)
		_, err = client.RegisterEdge(as(testAuthToken), &pb.EdgeRegistrationRequest{EdgeId: "edge-t", EdgeNamespace: "team-a", Version: "1"})
		assert.Equal(t, codes.PermissionDenied, status.Code(err))
		assert.Contains(t, status.Convert(err).Message(), `token is for namespace "default"`)

		ce := replicaServer(t, db, "node-ce")
		ce.edgeManagementService = defaultOnlyNamespaces{} // Community Edition
		ceClient := isolationHub(t, ce)
		_, err = ceClient.RegisterEdge(as(testAuthToken), &pb.EdgeRegistrationRequest{EdgeId: "edge-ce", EdgeNamespace: "team-x", Version: "1"})
		require.NoError(t, err)
		assert.Equal(t, models.DefaultNamespace, streamEdgeRow(t, db, "edge-ce").Namespace)
		// An edge token in CE is a default-namespace token too.
		tok, _, err := models.NewEdgeToken(db, "team-a", "ce", 1)
		require.NoError(t, err)
		_, err = ceClient.GetFullConfiguration(as(tok), &pb.ConfigurationRequest{EdgeId: "edge-ce"})
		require.NoError(t, err)
	})
}

// A revoked token authenticates nothing more, and the stream it opened is
// closed at the edge's next heartbeat by the replica that holds it (the
// edge's OwnerNodeID); the stream's ownership is released.
func TestEdgeNamespaceIsolation_RevokedToken_Postgres(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		a := enterpriseHub(t, db)
		b := replicaServer(t, db, "node-b")
		b.edgeManagementService = passthroughNamespaces{}
		clientA := isolationHub(t, a)
		clientB := isolationHub(t, b)

		tok, row, err := models.NewEdgeToken(db, "team-a", "a", 1)
		require.NoError(t, err)
		_, err = clientA.RegisterEdge(as(tok), &pb.EdgeRegistrationRequest{EdgeId: "edge-r", Version: "1"})
		require.NoError(t, err)

		ctx, cancel := context.WithTimeout(as(tok), 20*time.Second)
		defer cancel()
		stream, err := clientB.SubscribeToChanges(ctx)
		require.NoError(t, err)
		require.NoError(t, stream.Send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Registration{
			Registration: &pb.EdgeRegistrationRequest{EdgeId: "edge-r", Version: "1"}}}))
		first, err := stream.Recv()
		require.NoError(t, err)
		require.NotNil(t, first.GetRegistrationResponse())
		require.Eventually(t, func() bool { return streamEdgeRow(t, db, "edge-r").OwnerNodeID == "node-b" }, 5*time.Second, 10*time.Millisecond)

		now := time.Now()
		require.NoError(t, db.Model(&models.EdgeToken{}).Where("id = ?", row.ID).Update("revoked_at", &now).Error)

		// Unary calls fail at once, on any replica.
		_, err = clientA.GetFullConfiguration(as(tok), &pb.ConfigurationRequest{EdgeId: "edge-r"})
		assert.Equal(t, codes.Unauthenticated, status.Code(err))

		// The open stream ends at the next heartbeat.
		require.NoError(t, stream.Send(&pb.EdgeMessage{Message: &pb.EdgeMessage_Heartbeat{Heartbeat: &pb.HeartbeatRequest{EdgeId: "edge-r"}}}))
		for {
			_, err = stream.Recv()
			if err != nil {
				break
			}
		}
		assert.Equal(t, codes.Unauthenticated, status.Code(err), "%v", err)
		assert.Contains(t, status.Convert(err).Message(), "revoked")
		require.Eventually(t, func() bool { return streamEdgeRow(t, db, "edge-r").StreamSessionID == "" }, 5*time.Second, 10*time.Millisecond,
			"the stream's ownership is released")
		assert.Equal(t, models.EdgeStatusDisconnected, streamEdgeRow(t, db, "edge-r").Status)
	})
}

// A payload for a plugin of another namespace is refused for good; the
// batch's other payloads (a global plugin, the namespace's own) go through.
func TestEdgeNamespaceIsolation_PluginPayloads_Postgres(t *testing.T) {
	forEachClusterDB(t, func(t *testing.T, db *gorm.DB) {
		server := enterpriseHub(t, db)
		fwd := &recordingPayloads{}
		server.SetEdgePayloadForwarder(fwd)
		client := isolationHub(t, server)

		plugins := map[string]*models.Plugin{}
		for _, ns := range []string{"", "team-a", "team-b"} {
			p := &models.Plugin{Name: "p-" + ns, Command: "/bin/p", HookType: models.HookTypePostAuth, IsActive: true, Namespace: ns}
			require.NoError(t, db.Create(p).Error)
			plugins[ns] = p
		}
		tok, _, err := models.NewEdgeToken(db, "team-a", "a", 1)
		require.NoError(t, err)

		resp, err := client.SendPluginControlBatch(as(tok), &pb.PluginControlBatch{Payloads: []*pb.PluginControlPayload{
			{PluginId: uint32(plugins[""].ID), CorrelationId: "global"},
			{PluginId: uint32(plugins["team-b"].ID), CorrelationId: "other"},
			{PluginId: uint32(plugins["team-a"].ID), CorrelationId: "own"},
		}})
		require.NoError(t, err)
		require.Len(t, resp.Errors, 1)
		assert.Equal(t, "other", resp.Errors[0].CorrelationId)
		assert.Equal(t, uint32(1), resp.Errors[0].PayloadIndex)
		assert.False(t, resp.Errors[0].Retry, "refused for good")
		assert.Contains(t, resp.Errors[0].ErrorMessage, `does not run in namespace "team-a"`)
		var delivered []string
		for _, p := range fwd.got {
			delivered = append(delivered, p.CorrelationId)
		}
		assert.Equal(t, []string{"global", "own"}, delivered)
	})
}

// defaultOnlyNamespaces is the Community Edition edge management behaviour:
// every namespace is the default one.
type defaultOnlyNamespaces struct{ passthroughNamespaces }

func (defaultOnlyNamespaces) GetNamespaceForEdge(string) string { return models.DefaultNamespace }
