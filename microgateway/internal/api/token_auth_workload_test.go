//go:build !enterprise

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// svidValidator accepts any credential as the JWT-SVID of id.
type svidValidator struct{ id string }

func (svidValidator) Update(tokenauth.Config) {}

func (v svidValidator) Validate(context.Context, string, []uint) (*tokenauth.Result, error) {
	return &tokenauth.Result{TrustDomainID: 3, SPIFFEID: v.id, Actor: v.id, Identity: &authidentity.IdentityContext{
		CredentialType: authidentity.CredentialSVIDJWT,
		Actor:          &authidentity.Principal{Issuer: "spiffe://example.org", ID: v.id, Verification: authidentity.VerificationVerified},
	}}, nil
}

// A JWT-SVID on a plugin endpoint (TAS-84 znqr.49): accepted when the
// endpoint names no issuers, refused when it does. The LLM routes are in
// tests/integration/workload_identity_test.go.
func TestPluginEndpoint_WorkloadIdentity(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const bot = "spiffe://example.org/bot"
	tokenauth.Register(func() tokenauth.Validator { return svidValidator{bot} })
	t.Cleanup(func() { tokenauth.Register(nil) })

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_svid_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, database.Migrate(db))
	created := timestamppb.New(time.Now().Add(-time.Hour))
	sync := func(snap *pb.ConfigurationSnapshot) {
		snap.Version, snap.SnapshotTime = fmt.Sprint(time.Now().UnixNano()), timestamppb.Now()
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snap))
	}
	sync(&pb.ConfigurationSnapshot{
		Apps: []*pb.AppConfig{{Id: 7401, Name: "bot", IsActive: true, CreatedAt: created, UpdatedAt: created}},
		AgentApps: []*pb.AgentAppConfig{{AppId: 7401, Status: models.AgentStatusActive,
			Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}},
	})
	t.Cleanup(func() { sync(&pb.ConfigurationSnapshot{}) })
	const open, restricted = 41, 42
	require.NoError(t, db.Create(&[]database.EndpointTokenAuth{
		{ObjectType: proxy.AuthTargetPlugin, ObjectID: open},
		{ObjectType: proxy.AuthTargetPlugin, ObjectID: restricted, IssuerIDs: []uint{7}},
	}).Error)
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{Bindings: []*pb.SPIFFEBinding{{SpiffeId: bot, AppId: 7401}}}})
	hook := newTokenAuthHook(services.NewTokenAuthenticator(db, func(string) (string, error) { return "", errors.New("no headers") }, store))

	serve := func(pluginID uint) (*httptest.ResponseRecorder, *endpointPluginManager) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: pluginID, PluginName: "svid-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, TokenAuth: hook,
			Services: &services.ServiceContainer{Management: services.NewManagementService(db, database.NewRepository(db), nil)}}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/svid-ep/things", nil)
		req.Header.Set("Authorization", "Bearer svid")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr, pm
	}

	rr, pm := serve(open)
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.NotNil(t, pm.got)
	assert.EqualValues(t, 7401, pm.got.App.GetId(), "as the agent the SPIFFE ID is bound to")

	rr, pm = serve(restricted)
	assert.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
	assert.JSONEq(t, `{"error":"invalid_token"}`, rr.Body.String())
	assert.Nil(t, pm.got, "the plugin is not called")

	// A suspended agent's is on the agent trace, with its App and SPIFFE ID
	// (znqr.320).
	sync(&pb.ConfigurationSnapshot{
		Apps: []*pb.AppConfig{{Id: 7401, Name: "bot", IsActive: true, CreatedAt: created, UpdatedAt: created}},
		AgentApps: []*pb.AgentAppConfig{{AppId: 7401, Status: models.AgentStatusSuspended,
			Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}},
	})
	sink := &endpointSink{}
	agenttrace.SetSink(sink)
	agenttrace.SetEnabled(true)
	t.Cleanup(func() { agenttrace.SetSink(nil); agenttrace.SetEnabled(false) })
	rr, pm = serve(open)
	assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
	assert.JSONEq(t, `{"error":"agent_suspended"}`, rr.Body.String())
	assert.Nil(t, pm.got, "the plugin is not called")
	require.Len(t, sink.events, 1)
	ev := sink.events[0]
	require.Len(t, ev.GatewayEvents, 1)
	assert.Equal(t, authidentity.ErrAgentSuspended, ev.GatewayEvents[0].Name)
	assert.EqualValues(t, 7401, ev.Identity.AppID)
	require.NotNil(t, ev.Identity.Context)
	require.NotNil(t, ev.Identity.Context.Actor)
	assert.Equal(t, bot, ev.Identity.Context.Actor.ID)
}
