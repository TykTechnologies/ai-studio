package services

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// Delegated tokens for alice through the client web, which is bound to no
// App: fetched-sub is the token subject of agent App 60.
const (
	fetchedActor  = "act:alice:web:fetched-sub"
	strangerActor = "act:alice:web:someone"
)

// newActorFixture is an edge that was sent agent App 60 with its binding,
// does not hold the App, and has alice linked to user 42.
func newActorFixture(t *testing.T) *resolverFixture {
	t.Helper()
	f := newResolverFixture(t)
	t.Cleanup(ForgetAgents)
	installUserIssuer(t, false)
	tokenauth.Register(func() tokenauth.Validator { return certUserValidator{} })
	f.a = NewTokenAuthenticator(f.a.db, tokenFakeDecrypt, f.store)
	f.a.SetTokenClientResolver(f.hub)
	actorStatus(models.AgentStatusActive)
	require.NoError(t, f.store.ApplyUserLinks(true, []*pb.TokenUserLink{agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: []uint32{1}})}))
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		resp := readyApp(60)
		resp.Agent = true
		return resp, nil
	}
	return f
}

func actorStatus(status string) {
	installAgentApps([]*pb.AgentAppConfig{{AppId: 60, Status: status, Bindings: []*pb.AgentBindingConfig{
		{Kind: models.AppBindingTokenSubject, IssuerId: 7, TenantId: "t", Value: "fetched-sub"}}}}, time.Time{}, time.Time{})
}

// TAS-84 znqr.587: a token of an unbound client is served as the agent that
// acts, one approved since the edge's last configuration push, on its first
// request. Many at once ask the control plane once, and later ones not at all.
func TestActorApp_FetchesTheAgentApp(t *testing.T) {
	f := newActorFixture(t)
	f.hub.delay = 50 * time.Millisecond
	served := func() {
		got, err := f.auth(fetchedActor)
		if assert.NoError(t, err) {
			assert.EqualValues(t, 60, got.AppID)
			assert.EqualValues(t, 42, got.ForUserID)
			assert.Zero(t, got.UserID, "never the user's own access")
		}
	}
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(served)
	}
	wg.Wait()
	require.Equal(t, 1, f.hub.count())
	assert.EqualValues(t, 60, f.hub.asked[0].AgentAppId)
	assert.Empty(t, f.hub.asked[0].ClientId)
	served()
	assert.Equal(t, 1, f.hub.count())
}

// Only a valid token whose verified actor is a usable agent has the control
// plane asked for an agent's App.
func TestActorApp_AsksOnlyForUsableAgents(t *testing.T) {
	f := newActorFixture(t)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Reason: "no such client"}, nil
	}
	_, err := f.auth("nonsense")
	require.Error(t, err)
	_, err = f.auth(strangerActor)
	require.Error(t, err)
	actorStatus(models.AgentStatusSuspended)
	_, err = f.auth(fetchedActor)
	var e *authidentity.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, authidentity.ErrAgentSuspended, e.Code)
	for _, req := range f.hub.asked {
		assert.Zero(t, req.AgentAppId, "%v", req)
	}

	// Without a control plane to ask: retryable, as when it cannot answer.
	actorStatus(models.AgentStatusActive)
	f.a.clients.resolver = nil
	_, err = f.auth(fetchedActor)
	assert.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
}

// Without the App the answer is a retryable 503 whatever the reason, never
// the user's own access and never invalid_token. The control plane is not
// asked again on every request, and is once the bindings change.
func TestActorApp_KeepsTheAnswer(t *testing.T) {
	for name, tc := range map[string]struct {
		resp *pb.ProvisionTokenClientResponse
		err  error
	}{
		"not connected":          {nil, errors.New("not connected to control instance")},
		"unavailable":            {nil, status.Error(codes.Unavailable, "down")},
		"refused":                {&pb.ProvisionTokenClientResponse{Reason: "not live"}, nil},
		"an older control plane": {nil, status.Error(codes.Unimplemented, "no such call")},
		"another App":            {readyApp(61), nil},
	} {
		t.Run(name, func(t *testing.T) {
			f := newActorFixture(t)
			ready := f.hub.answer
			f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
				return tc.resp, tc.err
			}
			for range 3 {
				got, err := f.auth(fetchedActor)
				require.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
				var e *authidentity.Error
				assert.False(t, errors.As(err, &e), "%v", err)
				assert.Nil(t, got)
			}
			assert.Equal(t, 1, f.hub.count())
			var n int64
			require.NoError(t, f.a.db.Model(&database.App{}).Count(&n).Error)
			assert.Zero(t, n, "nothing is stored")

			f.hub.answer = ready
			require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{})))
			require.NoError(t, f.store.ApplyUserLinks(true, []*pb.TokenUserLink{agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: []uint32{1}})}))
			_, err := f.auth(fetchedActor)
			require.NoError(t, err)
			assert.Equal(t, 2, f.hub.count())
		})
	}
}

// An agent suspended, or unbound from the actor, while the control plane
// answers is not served.
func TestActorApp_WhileTheControlPlaneAnswers(t *testing.T) {
	f := newActorFixture(t)
	ready := f.hub.answer
	during := func(change func()) error {
		f.hub.answer = func(req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
			change()
			return ready(req)
		}
		_, err := f.auth(fetchedActor)
		return err
	}
	var e *authidentity.Error
	require.ErrorAs(t, during(func() { actorStatus(models.AgentStatusSuspended) }), &e)
	assert.Equal(t, authidentity.ErrAgentSuspended, e.Code)

	f = newActorFixture(t)
	assert.ErrorIs(t, during(func() { installAgentApps(nil, time.Time{}, time.Time{}) }), coresvc.ErrCredentialCheckUnavailable)
}

// TAS-84 znqr.587: the acting agent's App is fetched the same way when the
// token's client is bound to another App: the request stays that App's, and
// the proxy needs the agent's grants to limit it.
func TestActorApp_OfAnotherAppsClient(t *testing.T) {
	const token, stranger = "act:alice:bound-cli:fetched-sub", "act:alice:bound-cli:someone"
	fixture := func(t *testing.T) *resolverFixture {
		t.Helper()
		f := newActorFixture(t)
		client := &database.App{Name: "Client", IsActive: true}
		client.ID = 5
		require.NoError(t, f.a.db.Create(client).Error)
		require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "bound-cli"}: {AppID: 5}})))
		require.NoError(t, f.store.ApplyUserLinks(true, []*pb.TokenUserLink{agentUserLink("alice", 42, &pb.UserEntitlements{LlmIds: []uint32{1}})}))
		return f
	}
	holds := func(t *testing.T, f *resolverFixture) bool {
		t.Helper()
		var n int64
		require.NoError(t, f.a.db.Model(&database.App{}).Where("id = ?", 60).Count(&n).Error)
		return n > 0
	}

	t.Run("fetched once", func(t *testing.T) {
		f := fixture(t)
		f.hub.delay = 50 * time.Millisecond
		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				got, err := f.auth(token)
				if assert.NoError(t, err) {
					assert.EqualValues(t, 5, got.AppID, "the client's App")
					assert.EqualValues(t, 42, got.ForUserID)
				}
			})
		}
		wg.Wait()
		_, err := f.auth(token)
		require.NoError(t, err)
		require.Equal(t, 1, f.hub.count())
		assert.EqualValues(t, 60, f.hub.asked[0].AgentAppId)
		assert.True(t, holds(t, f))
	})
	t.Run("refused by the control plane", func(t *testing.T) {
		f := fixture(t)
		f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
			return &pb.ProvisionTokenClientResponse{Reason: "not live"}, nil
		}
		for range 3 {
			got, err := f.auth(token)
			require.ErrorIs(t, err, coresvc.ErrCredentialCheckUnavailable)
			assert.Nil(t, got)
		}
		assert.Equal(t, 1, f.hub.count())
		assert.False(t, holds(t, f), "nothing is stored")
	})
	t.Run("no usable agent", func(t *testing.T) {
		f := fixture(t)
		tellNoAgents(t, f.store)
		got, err := f.auth(stranger)
		require.NoError(t, err, "an actor that is no agent")
		assert.EqualValues(t, 5, got.AppID)
		actorStatus(models.AgentStatusSuspended)
		_, err = f.auth(token)
		var e *authidentity.Error
		require.ErrorAs(t, err, &e)
		assert.Equal(t, authidentity.ErrAgentSuspended, e.Code)
		assert.Zero(t, f.hub.count())
	})
	t.Run("suspended while the control plane answers", func(t *testing.T) {
		f := fixture(t)
		ready := f.hub.answer
		f.hub.answer = func(req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
			actorStatus(models.AgentStatusSuspended)
			return ready(req)
		}
		_, err := f.auth(token)
		var e *authidentity.Error
		require.ErrorAs(t, err, &e)
		assert.Equal(t, authidentity.ErrAgentSuspended, e.Code)
	})
}
