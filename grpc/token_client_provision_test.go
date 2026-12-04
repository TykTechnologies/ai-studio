package grpc

import (
	"context"
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// fakeProvisioner answers as configured and records what it was asked.
type fakeProvisioner struct {
	asked  []tokenauth.ProvisionRequest
	answer func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error)
}

func (f *fakeProvisioner) ProvisionClient(_ context.Context, req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
	f.asked = append(f.asked, req)
	return f.answer(req)
}

// tokenClientApp creates an active App with an active key, bound to client
// with status.
func tokenClientApp(t *testing.T, db *gorm.DB, client, namespace, status string) *models.App {
	t.Helper()
	app := &models.App{Name: client, IsActive: true, Namespace: namespace}
	require.NoError(t, app.Create(db))
	require.NoError(t, app.ActivateCredential(db))
	require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, TenantID: "t", ClientID: client, ApprovalStatus: status}).Error)
	return app
}

func provisionRequest(client string, permissions ...string) *pb.ProvisionTokenClientRequest {
	return &pb.ProvisionTokenClientRequest{IssuerId: 1, TenantId: "t", ClientId: client, Permissions: permissions}
}

// ProvisionTokenClient (TAS-51): a live client is READY with its App (an
// edge that does not hold the App stores it); a client whose App awaits
// approval is PENDING; without a provisioner nothing is created; anything
// not live for the edge's namespace is REFUSED.
func TestProvisionTokenClient_BoundClients(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	live := tokenClientApp(t, db, "live", "", models.TokenBindingApproved)
	pending := tokenClientApp(t, db, "pending", "", models.TokenBindingPending)
	tokenClientApp(t, db, "elsewhere", "eu", models.TokenBindingApproved)
	ctx := context.Background()

	resp, err := server.ProvisionTokenClient(ctx, provisionRequest("live"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status)
	assert.Equal(t, uint32(live.ID), resp.AppId)
	require.NotNil(t, resp.App, "the App travels with the answer")
	assert.Equal(t, uint32(live.ID), resp.App.Id)

	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("pending"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_PENDING, resp.Status)
	assert.Equal(t, uint32(pending.ID), resp.AppId)
	assert.Nil(t, resp.App)

	for _, client := range []string{"elsewhere", "unbound", ""} {
		resp, err = server.ProvisionTokenClient(ctx, provisionRequest(client, "support"))
		require.NoError(t, err)
		assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status, client)
		assert.Nil(t, resp.App, client)
	}
	var n int64
	require.NoError(t, db.Model(&models.App{}).Count(&n).Error)
	assert.EqualValues(t, 3, n, "nothing is provisioned without a provisioner")
}

// With a provisioner, a client the hub cannot answer for from its binding
// is the provisioner's, given the token's permissions; the answer is READY
// only once the binding is live for the edge's namespace.
func TestProvisionTokenClient_Provisioner(t *testing.T) {
	server, db := setupTestServer(t, nil)
	t.Cleanup(server.Stop)
	bindingIssuer(t, db)
	prov := &fakeProvisioner{}
	server.SetTokenClientProvisioner(prov)
	ctx := context.Background()

	// A new client provisioned live.
	prov.answer = func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		app := tokenClientApp(t, db, req.ClientID, "", models.TokenBindingApproved)
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: app.ID}, nil
	}
	resp, err := server.ProvisionTokenClient(ctx, provisionRequest("new", "support", "billing"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_READY, resp.Status)
	require.NotNil(t, resp.App)
	require.Len(t, prov.asked, 1)
	assert.Equal(t, tokenauth.ProvisionRequest{IssuerID: 1, TenantID: "t", ClientID: "new", Permissions: []string{"support", "billing"}}, prov.asked[0])

	// Already live: the provisioner is not asked.
	_, err = server.ProvisionTokenClient(ctx, provisionRequest("new", "support"))
	require.NoError(t, err)
	assert.Len(t, prov.asked, 1)

	// Ready, but the App is another namespace's.
	prov.answer = func(req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		app := tokenClientApp(t, db, req.ClientID, "eu", models.TokenBindingApproved)
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: app.ID}, nil
	}
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("eu-client", "support"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status)

	prov.answer = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionPending, AppID: 42}, nil
	}
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("gated", "admin"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_PENDING, resp.Status)
	assert.Equal(t, uint32(42), resp.AppId)

	prov.answer = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionRefused, Reason: "no template mapping matches"}, nil
	}
	resp, err = server.ProvisionTokenClient(ctx, provisionRequest("nobody", "nothing"))
	require.NoError(t, err)
	assert.Equal(t, pb.ProvisionTokenClientResponse_REFUSED, resp.Status)
	assert.Equal(t, "no template mapping matches", resp.Reason)

	prov.answer = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		return nil, errors.New("database down")
	}
	_, err = server.ProvisionTokenClient(ctx, provisionRequest("broken", "support"))
	assert.Equal(t, codes.Internal, status.Code(err))
}
