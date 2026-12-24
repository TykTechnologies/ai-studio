package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// fakeTokenClients is a control plane answering ProvisionTokenClient.
type fakeTokenClients struct {
	mu     sync.Mutex
	asked  []*pb.ProvisionTokenClientRequest
	answer func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error)
	delay  time.Duration
}

func (f *fakeTokenClients) ProvisionTokenClient(ctx context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
	f.mu.Lock()
	f.asked = append(f.asked, req)
	answer, delay := f.answer, f.delay
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return answer(req)
}

func (f *fakeTokenClients) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.asked)
}

func readyApp(id uint32) *pb.ProvisionTokenClientResponse {
	return &pb.ProvisionTokenClientResponse{
		Status: pb.ProvisionTokenClientResponse_READY, AppId: id,
		App: &pb.AppConfig{Id: id, Name: "Auto: Support", IsActive: true, LlmIds: []uint32{}, CreatedAt: timestamppb.Now(), UpdatedAt: timestamppb.Now()},
	}
}

func installProvisioning(enabled, requireApproval bool, timeoutSeconds int32) {
	installTokenAuth(nil, &pb.TokenAuthSettingsConfig{AutoProvisionEnabled: enabled, RequireApproval: requireApproval, ProvisionTimeoutSeconds: timeoutSeconds})
}

type resolverFixture struct {
	a     *TokenAuthenticator
	store *TokenBindingStore
	hub   *fakeTokenClients
}

func newResolverFixture(t *testing.T) *resolverFixture {
	t.Helper()
	resetInstalledTokenAuth(t)
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db))
	tokenauth.Register(func() tokenauth.Validator { return &stubValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	store, err := NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	f := &resolverFixture{a: NewTokenAuthenticator(db, tokenFakeDecrypt, store), store: store, hub: &fakeTokenClients{}}
	f.a.SetTokenClientResolver(f.hub)
	installProvisioning(true, false, 3)
	return f
}

func (f *resolverFixture) auth(credential string) (*TokenAuthentication, error) {
	return f.a.Authenticate(context.Background(), "Bearer "+credential, EndpointTokenAuthSetting{})
}

// Without approval a new client with permissions is resolved by the
// control plane on its first request: the App it sends is stored and the
// request served; the next requests are served without asking again.
// (plugin: TestHandler_FirstSeenClientWithoutApproval)
func TestTokenClients_FirstSeenClientIsServed(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.answer = func(req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(50), nil
	}

	auth, err := f.auth("good:new:support,billing")
	require.NoError(t, err)
	assert.EqualValues(t, 50, auth.AppID)
	require.Equal(t, 1, f.hub.count())
	assert.Equal(t, &pb.ProvisionTokenClientRequest{IssuerId: 7, TenantId: "t", ClientId: "new", Permissions: []string{"support", "billing"}}, f.hub.asked[0])
	var app database.App
	require.NoError(t, f.a.db.First(&app, 50).Error, "the App is stored")
	assert.True(t, app.IsActive)

	_, err = f.auth("good:new:support")
	require.NoError(t, err)
	// Then the binding arrives on the stream.
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "new"}: {AppID: 50}})))
	_, err = f.auth("good:new:support")
	require.NoError(t, err)
	assert.Equal(t, 1, f.hub.count(), "asked once")
}

// A control plane that does not answer within the provisioning timeout
// refuses the request; it is asked again after a short while.
func TestTokenClients_Timeout(t *testing.T) {
	f := newResolverFixture(t)
	installProvisioning(true, false, 1)
	f.hub.delay = 5 * time.Second
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(50), nil
	}
	start := time.Now()
	_, err := f.auth("good:slow:support")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	assert.Less(t, time.Since(start), 3*time.Second, "bounded by provision_timeout_seconds")
}

// A first-seen client whose App awaits approval is refused with
// pending_approval, and the control plane is asked again at most once per
// interval: requests in between are refused at once, whatever their token
// asks for. (plugin: TestHandler_FirstSeenClientIsPending,
// TestHandler_HeldClientIsRefusedAtOnce, TestGatewayListener_KeepsApprovalMarker)
func TestTokenClients_PendingClientIsHeld(t *testing.T) {
	f := newResolverFixture(t)
	installProvisioning(true, true, 3)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING, AppId: 60}, nil
	}
	for _, cred := range []string{"good:gated:admin", "good:gated:admin", "good:gated:support"} {
		_, err := f.auth(cred)
		assert.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err), cred)
	}
	assert.Equal(t, 1, f.hub.count())
	ans, ok := f.a.clients.answer(tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "gated"}, time.Now().Add(tokenClientPendingTTL-time.Minute))
	require.True(t, ok, "held for the pending interval")
	assert.Equal(t, pb.ProvisionTokenClientResponse_PENDING, ans.status)
}

// A client held while approval was required is asked about again once the
// approval setting changes, instead of waiting out the interval. (plugin:
// TestHandler_ApprovalSwitchedOffAsksAgain)
func TestTokenClients_ApprovalSwitchedOffAsksAgain(t *testing.T) {
	f := newResolverFixture(t)
	installProvisioning(true, true, 3)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING, AppId: 60}, nil
	}
	_, err := f.auth("good:c:support")
	require.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))

	installProvisioning(true, false, 3)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(60), nil
	}
	auth, err := f.auth("good:c:support")
	require.NoError(t, err)
	assert.EqualValues(t, 60, auth.AppID)
	assert.Equal(t, 2, f.hub.count())
}

// Nothing is asked when auto-provisioning is off or the token carries no
// permissions; a refused client is not asked about again for a while; an
// unreachable or older control plane refuses the client.
func TestTokenClients_Refusals(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: "no mapping"}, nil
	}
	_, err := f.auth("good:no-perms")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	assert.Zero(t, f.hub.count())

	for range 3 {
		_, err = f.auth("good:stranger:nothing")
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	}
	assert.Equal(t, 1, f.hub.count(), "a refusal is kept")

	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return nil, status.Error(codes.Unimplemented, "unknown method")
	}
	_, err = f.auth("good:old-hub:support")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return nil, errors.New("down")
	}
	_, err = f.auth("good:down:support")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))

	installProvisioning(false, false, 3)
	n := f.hub.count()
	_, err = f.auth("good:off:support")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	assert.Equal(t, n, f.hub.count(), "auto-provisioning off: nothing asked")
}

// A client the binding table names, whose App this edge does not hold yet
// (bound or approved since the edge last synced), gets its App from the
// control plane, whether or not auto-provisioning is on.
func TestTokenClients_BoundClientsAppIsPulled(t *testing.T) {
	f := newResolverFixture(t)
	installProvisioning(false, false, 3)
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "bound"}: {AppID: 70}})))
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(70), nil
	}

	auth, err := f.auth("good:bound")
	require.NoError(t, err)
	assert.EqualValues(t, 70, auth.AppID)
	_, err = f.auth("good:bound")
	require.NoError(t, err)
	assert.Equal(t, 1, f.hub.count(), "the App is held now")
}

// A client the control plane resolves to an agent App is known as the
// agent's before its binding arrives with the table (TAS-84 znqr.25).
func TestTokenClients_ResolvedAgentIsKnown(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		r := readyApp(80)
		r.Agent = true
		return r, nil
	}
	_, err := f.auth("good:agent-new:support")
	require.NoError(t, err)
	assert.True(t, f.store.AgentApp(80))
	assert.False(t, f.store.AgentApp(50))
}

// Requests for one client wait for a single question to the control plane.
func TestTokenClients_OneQuestionPerClient(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.delay = 200 * time.Millisecond
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(80), nil
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			auth, err := f.auth("good:busy:support")
			if assert.NoError(t, err) {
				assert.EqualValues(t, 80, auth.AppID)
			}
		}()
	}
	wg.Wait()
	assert.Equal(t, 1, f.hub.count())
}

// A held client whose App is approved meanwhile is served once its binding
// arrives, without waiting out the pending interval: the edge asks the
// control plane for the App it now does not hold.
func TestTokenClients_ApprovedClientIsServedOnItsBinding(t *testing.T) {
	f := newResolverFixture(t)
	installProvisioning(true, true, 3)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING, AppId: 90}, nil
	}
	_, err := f.auth("good:waiting:admin")
	require.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))

	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(90), nil
	}
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "waiting"}: {AppID: 90}})))
	auth, err := f.auth("good:waiting:admin")
	require.NoError(t, err)
	assert.EqualValues(t, 90, auth.AppID)
}

// A client revoked once its binding reached the table is refused as soon
// as the table drops it: the hub's earlier READY answer does not outlive a
// table change. (review ddge.49)
func TestTokenClients_RevokedAfterItsBindingIsRefusedAtOnce(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(50), nil
	}
	_, err := f.auth("good:new:support")
	require.NoError(t, err)
	key := tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "new"}
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{key: {AppID: 50}})))
	_, err = f.auth("good:new:support")
	require.NoError(t, err)

	// Revoked: the hub refuses it and the table drops it.
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: "revoked"}, nil
	}
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{})))
	_, err = f.auth("good:new:support")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
}

// A client revoked before its binding was ever pushed leaves the table
// unchanged; the READY answer bridges only the push, so it is refused
// within tokenClientReadyTTL. (review ddge.49, criterion 6)
func TestTokenClients_RevokedBeforeItsBindingIsPushedIsRefusedWithinTheBound(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(50), nil
	}
	_, err := f.auth("good:new:support")
	require.NoError(t, err)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: "revoked"}, nil
	}

	// Criterion 6: about a second; the slack is for a loaded CI runner.
	assert.Eventually(t, func() bool {
		_, err := f.auth("good:new:support")
		return tokenauth.ReasonOf(err) == tokenauth.ReasonUnknownClient
	}, 2*time.Second, 50*time.Millisecond, "refused within the bound")
}

// A bound client whose App this edge does not hold, and which the hub
// refuses, is not asked about on every request: the refusal holds while
// the binding table is unchanged, and a new table asks again. (Visor #1286)
func TestTokenClients_BoundClientsRefusalIsKept(t *testing.T) {
	f := newResolverFixture(t)
	key := tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "bound"}
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{key: {AppID: 70}})))
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: "the client's App 70 is not active"}, nil
	}
	for range 5 {
		_, err := f.auth("good:bound:support")
		assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	}
	assert.Equal(t, 1, f.hub.count(), "one question while the table is unchanged")

	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(70), nil
	}
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{key: {AppID: 70}, {IssuerID: 7, TenantID: "t", ClientID: "other"}: {AppID: 71}})))
	auth, err := f.auth("good:bound:support")
	require.NoError(t, err, "a new table asks again")
	assert.EqualValues(t, 70, auth.AppID)
	assert.Equal(t, 2, f.hub.count())
}

// A refusal kept while the table named the client does not outlive the
// binding: once the binding is removed (a new table), the hub is asked.
func TestTokenClients_BoundRefusalEndsWithTheBinding(t *testing.T) {
	f := newResolverFixture(t)
	key := tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "unbound"}
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{key: {AppID: 70}})))
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: "the client's App 70 is not active"}, nil
	}
	_, err := f.auth("good:unbound:support")
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	assert.Equal(t, 1, f.hub.count())

	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING}, nil
	}
	require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{{IssuerID: 7, TenantID: "t", ClientID: "other"}: {AppID: 71}})))
	_, err = f.auth("good:unbound:support")
	assert.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err), "the hub is asked once the binding is gone")
	assert.Equal(t, 2, f.hub.count())
}

// A slow answer is kept for its full time from when it arrived.
func TestTokenClients_SlowAnswerIsKeptFromItsArrival(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		time.Sleep(300 * time.Millisecond)
		return readyApp(63), nil
	}
	asked := time.Now()
	auth, err := f.auth("good:slow:support")
	require.NoError(t, err)
	assert.EqualValues(t, 63, auth.AppID)
	_, ok := f.a.clients.answer(tokenbinding.Key{IssuerID: 7, TenantID: "t", ClientID: "slow"}, asked.Add(tokenClientReadyTTL+150*time.Millisecond))
	assert.True(t, ok, "the READY answer runs from the hub's answer, not from the question")
}

// A client waiting on the control plane does not hold up another client.
func TestTokenClients_OtherClientsDoNotWait(t *testing.T) {
	f := newResolverFixture(t)
	release := make(chan struct{})
	f.hub.answer = func(req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		if req.ClientId == "slow" {
			<-release
			return readyApp(60), nil
		}
		return readyApp(61), nil
	}
	slow := make(chan error, 1)
	go func() {
		_, err := f.auth("good:slow:support")
		slow <- err
	}()
	require.Eventually(t, func() bool { return f.hub.count() == 1 }, 2*time.Second, 5*time.Millisecond)

	done := make(chan error, 1)
	go func() {
		_, err := f.auth("good:fast:support")
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("another client waited for the slow one")
	}
	close(release)
	require.NoError(t, <-slow)
}

// A request that ends while its client is being resolved stops waiting at
// once; the resolution goes on and its answer serves the next request.
func TestTokenClients_EndedRequestStopsWaiting(t *testing.T) {
	f := newResolverFixture(t)
	release := make(chan struct{})
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		<-release
		return readyApp(62), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := f.a.Authenticate(ctx, "Bearer good:waiter:support", EndpointTokenAuthSetting{})
		done <- err
	}()
	require.Eventually(t, func() bool { return f.hub.count() == 1 }, 2*time.Second, 5*time.Millisecond)
	cancel()
	select {
	case err := <-done:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(2 * time.Second):
		t.Fatal("the ended request kept waiting for the control plane")
	}

	close(release)
	require.Eventually(t, func() bool {
		auth, err := f.auth("good:waiter:support")
		return err == nil && auth.AppID == 62
	}, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, 1, f.hub.count(), "the resolution's answer was kept")
}

// A missing App is looked up once per configuration generation, not on
// every request; once the control plane's App is stored it is found.
// (Visor #1286)
func TestTokenClients_MissingAppIsLookedUpOnce(t *testing.T) {
	f := newResolverFixture(t)
	var lookups atomic.Int32
	require.NoError(t, f.a.db.Callback().Query().After("gorm:query").Register("test:app_lookups", func(tx *gorm.DB) {
		if tx.Statement.Table == "apps" {
			lookups.Add(1)
		}
	}))
	for range 5 {
		held, err := f.a.hasApp(99)
		require.NoError(t, err)
		assert.False(t, held)
	}
	assert.EqualValues(t, 1, lookups.Load(), "the miss is kept")

	require.NoError(t, storePulledApp(f.a.db, readyApp(99).App))
	f.a.appStored(99)
	held, err := f.a.hasApp(99)
	require.NoError(t, err)
	assert.True(t, held, "a kept miss never hides an App stored since")
}

// A kept refusal or pending answer is served without the client's flight:
// a request that finds one does not wait on a resolution in progress.
func TestTokenClients_KeptAnswerNeedsNoFlight(t *testing.T) {
	f := newResolverFixture(t)
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING}, nil
	}
	_, err := f.auth("good:held:support")
	require.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))

	// Hold the client's flight.
	release := make(chan struct{})
	flight := f.a.clients.flights.DoChan(fmt.Sprintf("%d\x00%s\x00%s", 7, "t", "held"), func() (any, error) {
		<-release
		return uint32(0), nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := f.auth("good:held:support")
		done <- err
	}()
	select {
	case err := <-done:
		assert.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))
	case <-time.After(2 * time.Second):
		t.Fatal("a request with a kept answer waited on the flight")
	}
	close(release)
	<-flight
	assert.Equal(t, 1, f.hub.count())
}

// Without a database a resolved client's App cannot be stored: the client
// is refused, and nothing panics. (Visor #1286)
func TestTokenClients_NoDatabaseRefusesAResolvedClient(t *testing.T) {
	f := newResolverFixture(t)
	f.a.db = nil
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		return readyApp(63), nil
	}
	var err error
	require.NotPanics(t, func() { _, err = f.auth("good:nodb:support") })
	assert.Equal(t, tokenauth.ReasonUnknownClient, tokenauth.ReasonOf(err))
	assert.ErrorIs(t, err, errNoAppStore)
}
