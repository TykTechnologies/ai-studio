package services

import (
	"context"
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

const fetchedBot = "spiffe://example.org/fetched"

// newWorkloadFixture is an edge that was sent agent App 60 with its live
// SPIFFE binding, and does not hold the App.
func newWorkloadFixture(t *testing.T) *resolverFixture {
	t.Helper()
	f := newResolverFixture(t)
	installProvisioning(false, false, 3) // it is not auto-provisioning
	t.Cleanup(ForgetAgents)
	agentStatus(models.AgentStatusActive)
	holdSPIFFE(t, f.store, &pb.SPIFFEBinding{SpiffeId: fetchedBot, AppId: 60})
	f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		resp := readyApp(60)
		resp.Agent = true
		return resp, nil
	}
	return f
}

func agentStatus(status string) {
	installAgentApps([]*pb.AgentAppConfig{{AppId: 60, Status: status,
		Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: fetchedBot}}}}, time.Time{}, time.Time{})
}

// TAS-84 znqr.575: an agent approved since the edge's last configuration push
// is served on its workload's first request. Many at once ask the control
// plane once, and later ones not at all.
func TestAuthenticateWorkload_FetchesTheAgentApp(t *testing.T) {
	f := newWorkloadFixture(t)
	f.hub.delay = 50 * time.Millisecond
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			got, err := f.auth("svid:" + fetchedBot)
			if assert.NoError(t, err) {
				assert.EqualValues(t, 60, got.AppID)
			}
		})
	}
	wg.Wait()
	require.Equal(t, 1, f.hub.count())
	assert.EqualValues(t, 60, f.hub.asked[0].AgentAppId)
	assert.Empty(t, f.hub.asked[0].ClientId)
	var app database.App
	require.NoError(t, f.a.db.First(&app, 60).Error, "the App is stored")

	_, err := f.auth("svid:" + fetchedBot)
	require.NoError(t, err)
	assert.Equal(t, 1, f.hub.count())

	assert.True(t, f.a.agentApp(60))
	installAgentApps(nil, time.Time{}, time.Time{})
	assert.False(t, f.a.agentApp(60), "the agent list decides, also about an App that was fetched")
}

// Only a verified SVID whose SPIFFE ID the control plane lists as live for a
// usable agent has it asked.
func TestAuthenticateWorkload_AsksOnlyForLiveAgents(t *testing.T) {
	f := newWorkloadFixture(t)
	refused := func(credential, code string) {
		t.Helper()
		_, err := f.auth(credential)
		var e *authidentity.Error
		require.ErrorAs(t, err, &e, credential)
		assert.Equal(t, code, e.Code, credential)
	}
	refused("svid:spiffe://example.org/stranger", authidentity.ErrInvalidToken)
	refused("svid-refused", authidentity.ErrInvalidToken)
	agentStatus(models.AgentStatusSuspended)
	refused("svid:"+fetchedBot, authidentity.ErrAgentSuspended)
	agentStatus(models.AgentStatusActive)
	holdSPIFFE(t, f.store)
	refused("svid:"+fetchedBot, authidentity.ErrInvalidToken)
	assert.Zero(t, f.hub.count())

	// Without a control plane to ask, as before.
	holdSPIFFE(t, f.store, &pb.SPIFFEBinding{SpiffeId: fetchedBot, AppId: 60})
	f.a.clients.resolver = nil
	refused("svid:"+fetchedBot, authidentity.ErrInvalidToken)
}

// A control plane that cannot answer is a retryable 503, one that has no such
// live agent invalid_token; neither is asked again on every request, and both
// are once the bindings change.
func TestAuthenticateWorkload_KeepsTheAnswer(t *testing.T) {
	other := readyApp(61)
	for name, tc := range map[string]struct {
		resp  *pb.ProvisionTokenClientResponse
		err   error
		retry bool
	}{
		"not connected":          {nil, errors.New("not connected to control instance"), true},
		"unavailable":            {nil, status.Error(codes.Unavailable, "down"), true},
		"an internal error":      {nil, status.Error(codes.Internal, "database"), true},
		"refused":                {&pb.ProvisionTokenClientResponse{Reason: "not live"}, nil, false},
		"an older control plane": {nil, status.Error(codes.Unimplemented, "no such call"), false},
		"another App":            {other, nil, true},
		"no App":                 {&pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_READY, AppId: 60}, nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkloadFixture(t)
			ready := f.hub.answer
			f.hub.answer = func(*pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
				return tc.resp, tc.err
			}
			for range 3 {
				_, err := f.auth("svid:" + fetchedBot)
				require.Error(t, err)
				assert.Equal(t, tc.retry, errors.Is(err, coresvc.ErrCredentialCheckUnavailable), "%v", err)
				var e *authidentity.Error
				if assert.Equal(t, !tc.retry, errors.As(err, &e), "%v", err) && !tc.retry {
					assert.Equal(t, authidentity.ErrInvalidToken, e.Code)
					assert.Equal(t, tokenauth.ReasonUnboundSPIFFEID, tokenauth.ReasonOf(err))
				}
			}
			assert.Equal(t, 1, f.hub.count())
			var n int64
			require.NoError(t, f.a.db.Model(&database.App{}).Count(&n).Error)
			assert.Zero(t, n, "nothing is stored")

			f.hub.answer = ready
			require.NoError(t, f.store.Apply(tokenbinding.Full(tokenbinding.Table{})))
			holdSPIFFE(t, f.store, &pb.SPIFFEBinding{SpiffeId: fetchedBot, AppId: 60}) // sent with the full table
			_, err := f.auth("svid:" + fetchedBot)
			require.NoError(t, err)
			assert.Equal(t, 2, f.hub.count())
		})
	}
}

// An agent suspended while the control plane answers is not served, and a
// request that ends meanwhile does not wait for the answer.
func TestAuthenticateWorkload_WhileTheControlPlaneAnswers(t *testing.T) {
	f := newWorkloadFixture(t)
	ready := f.hub.answer
	f.hub.answer = func(req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
		agentStatus(models.AgentStatusSuspended)
		return ready(req)
	}
	_, err := f.auth("svid:" + fetchedBot)
	var e *authidentity.Error
	require.ErrorAs(t, err, &e)
	assert.Equal(t, authidentity.ErrAgentSuspended, e.Code)

	f = newWorkloadFixture(t)
	f.hub.delay = 500 * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = f.a.Authenticate(ctx, "Bearer svid:"+fetchedBot, EndpointTokenAuthSetting{})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Eventually(t, func() bool { held, err := f.a.hasApp(60); return err == nil && held }, 5*time.Second, 10*time.Millisecond, "the answer is still stored")
}
