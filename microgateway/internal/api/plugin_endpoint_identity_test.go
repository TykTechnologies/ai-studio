package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// syncedKeys is the credential sync of an edge.
type syncedKeys []services.SyncedCredentialUpdate

func (k syncedKeys) SyncCredentials(_ context.Context, _ uint64, apply func(*services.CredentialSyncPage) error) error {
	return apply(&services.CredentialSyncPage{Full: true, Last: true, Watermark: 1, Credentials: k})
}

// A personal key on a custom endpoint continues as the user's member App, as
// on the LLM routes, or is refused (4pxw). The edge is a real one with full
// credential sync.
func TestPluginEndpoint_PersonalKey(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_personal_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	created := timestamppb.New(time.Now().Add(-time.Hour))
	member := func(id uint32, project uint32, code string, active bool) *pb.AppConfig {
		return &pb.AppConfig{Id: id, Name: code, IsActive: active, CreatedAt: created, UpdatedAt: created,
			UserId: 42, ProjectId: project, ProjectCode: code, ManagedByProject: true}
	}
	snapshot := func(version string, personalKeys bool, agents ...*pb.AgentAppConfig) {
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, Checksum: "plugin-endpoint-personal-" + version, SnapshotTime: timestamppb.Now(),
			Apps:            []*pb.AppConfig{member(7501, 1, "PROJ-A", true), member(7502, 2, "PROJ-B", true), member(7503, 3, "PROJ-C", true)},
			ProjectSettings: &pb.ProjectSettingsConfig{PersonalKeysEnabled: personalKeys}, AgentApps: agents,
		}))
	}
	snapshot("1", true)
	dropCachedApps(t, 7501, 7502, 7503)
	t.Cleanup(func() { snapshot("9", false) }) // settings and registry are process-wide

	hasher, err := credhash.New("0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	hybrid := services.NewHybridGatewayService(db, database.NewRepository(db), "", config.HubSpokeConfig{}, hasher)
	t.Cleanup(hybrid.Stop)
	list, err := services.NewCredentialSync(db, time.Hour)
	require.NoError(t, err)
	now := time.Now()
	require.NoError(t, list.Sync(context.Background(), syncedKeys{
		{CredentialID: 1, SecretHash: "h1", AppID: 7501, Active: true, UpdatedAt: now},
		{CredentialID: 2, SecretHash: "h2", AppID: 7502, Active: true, UpdatedAt: now},
		{CredentialID: 3, SecretHash: "h3", AppID: 7503, Active: false, UpdatedAt: now}, // suspended membership
		{CredentialID: 4, SecretHash: hasher.Hash("personal"), Active: true, UpdatedAt: now,
			Kind: models.CredentialKindPersonal, UserID: 42, DefaultProjectID: 1},
	}))
	hybrid.SetCredentialSync(list)

	serve := func(project string) (*httptest.ResponseRecorder, *endpointPluginManager) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 40, PluginName: "pers-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
			PluginManager: pm,
			Services: &services.ServiceContainer{DB: db, GatewayService: hybrid,
				Management: services.NewManagementService(db, database.NewRepository(db), nil)},
			AppProjects: &edgeAppProjects{db: db, ps: services.NewEdgeProjects(db, func(id uint) (*models.App, error) {
				var a database.App
				if err := db.First(&a, id).Error; err != nil {
					return nil, err
				}
				return &models.App{ID: a.ID, IsActive: a.IsActive, ProjectID: &a.ProjectID}, nil
			})},
		}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/pers-ep/things", nil)
		req.Header.Set("Authorization", "Bearer personal")
		if project != "" {
			req.Header.Set(projects.HeaderProject, project)
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr, pm
	}

	for project, app := range map[string]uint32{"": 7501, "proj-b": 7502} {
		rr, pm := serve(project)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.NotNil(t, pm.got)
		assert.Equal(t, app, pm.got.App.GetId(), "%q: the plugin gets the member App", project)
		assert.Equal(t, map[uint32]string{7501: "PROJ-A", 7502: "PROJ-B"}[app], rr.Header().Get(projects.HeaderProject), "%q: the budget code", project)
	}
	for project, code := range map[string]string{"PROJ-C": "membership_suspended", "NOT-MINE": "project_not_allowed"} {
		rr, pm := serve(project)
		assert.Equal(t, http.StatusForbidden, rr.Code, project)
		assert.JSONEq(t, `{"error":"`+code+`"}`, rr.Body.String())
		assert.Nil(t, pm.got, project)
	}

	// An inactive member App, and a member App that is a suspended agent's.
	require.NoError(t, db.Model(&database.App{}).Where("id = ?", 7501).Update("is_active", false).Error)
	rr, pm := serve("")
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"app is inactive"}`, rr.Body.String())
	assert.Nil(t, pm.got)
	snapshot("2", true, &pb.AgentAppConfig{AppId: 7502, Status: models.AgentStatusSuspended})
	rr, pm = serve("PROJ-B")
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"agent_suspended"}`, rr.Body.String())
	assert.Nil(t, pm.got)
	snapshot("3", false)
	rr, pm = serve("PROJ-B")
	assert.Equal(t, http.StatusForbidden, rr.Code, "personal keys turned off")
	assert.JSONEq(t, `{"error":"project_not_allowed"}`, rr.Body.String())
	assert.Nil(t, pm.got)

	// The member App cannot be read: not a refusal.
	snapshot("4", true)
	require.NoError(t, db.Migrator().RenameTable("apps", "apps_gone"))
	rr, pm = serve("PROJ-B")
	require.NoError(t, db.Migrator().RenameTable("apps_gone", "apps"))
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.NotEmpty(t, rr.Header().Get("Retry-After"))
	assert.Nil(t, pm.got)
}

// The Agent of a custom endpoint's request comes from its actor or client too,
// not only from its App: a suspended one is refused, and so is a request below
// its Agent's minimum assurance, under the App the request authenticated as
// (0hho).
func TestPluginEndpoint_AgentFromActorOrClient(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_actor_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	bind := func(kind, value string) *pb.AgentBindingConfig {
		return &pb.AgentBindingConfig{Kind: kind, IssuerId: 6, TenantId: "t", Value: value}
	}
	snapshot := func(version string, issuers []*pb.TokenIssuerConfig, agents ...*pb.AgentAppConfig) {
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, Checksum: "plugin-endpoint-actor-" + version, SnapshotTime: timestamppb.Now(), TokenIssuers: issuers, AgentApps: agents}))
	}
	snapshot("1", []*pb.TokenIssuerConfig{{Id: 6, Slug: "idp", IssuerUrl: "https://idp.example.test", Enabled: true}},
		&pb.AgentAppConfig{AppId: 7601, Status: models.AgentStatusSuspended, Bindings: []*pb.AgentBindingConfig{
			bind(models.AppBindingTokenSubject, "bad-actor"), bind(models.AppBindingTokenClient, "bad-client")}},
		&pb.AgentAppConfig{AppId: 7602, Status: models.AgentStatusActive, MinAssurance: "jwt", Bindings: []*pb.AgentBindingConfig{
			bind(models.AppBindingTokenSubject, "good-actor")}},
		&pb.AgentAppConfig{AppId: 7604, Status: models.AgentStatusActive, MinAssurance: "attested", Bindings: []*pb.AgentBindingConfig{
			bind(models.AppBindingTokenSubject, "strict-actor")}})
	// The Enterprise enforcer's check.
	authidentity.RegisterRequirementsEnforcer(func(r authidentity.Requirements, c *authidentity.IdentityContext) *authidentity.Error {
		return r.Check(c)
	})
	t.Cleanup(func() { authidentity.RegisterRequirementsEnforcer(nil) })
	t.Cleanup(func() { snapshot("2", nil) }) // process-wide
	dropCachedApps(t, 7603)
	endpointAppCache.set(7603, &pb.App{Id: 7603, IsActive: true})

	agenttrace.SetEnabled(true)
	t.Cleanup(func() { agenttrace.SetSink(nil); agenttrace.SetEnabled(false) })
	verified := func(id string) *authidentity.Principal {
		return &authidentity.Principal{Issuer: "https://idp.example.test", ID: id, Verification: authidentity.VerificationVerified}
	}
	for _, tc := range []struct {
		name, client string
		subject      *authidentity.Principal
		actor        *authidentity.Principal
		status       int
		code         string
	}{
		{"suspended actor", "client", verified("alice"), verified("bad-actor"), http.StatusForbidden, "agent_suspended"},
		{"suspended client", "bad-client", verified("alice"), nil, http.StatusForbidden, "agent_suspended"},
		{"below the actor's minimum assurance", "client", verified("alice"), verified("strict-actor"), http.StatusForbidden, "insufficient_identity_assurance"},
		{"active actor", "client", verified("alice"), verified("good-actor"), http.StatusOK, ""},
		{"an actor of that name that another issuer names", "client", verified("alice"),
			&authidentity.Principal{Issuer: "https://other.example.test", ID: "strict-actor", Verification: authidentity.VerificationVerified}, http.StatusOK, ""},
		{"no agent", "client", verified("alice"), verified("someone"), http.StatusOK, ""},
		{"an agent as the human subject", "client", verified("good-actor"), nil, http.StatusUnauthorized, "invalid_token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := &endpointSink{}
			agenttrace.SetSink(sink)
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 41, PluginName: "act-ep", RequireAuth: true}}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
				PluginManager: pm,
				Services:      &services.ServiceContainer{Management: &tracedAppManagement{}},
				TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
					return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7603, IssuerSlug: "idp", TenantID: "t", ClientID: tc.client,
						Identity: &authidentity.IdentityContext{Subject: tc.subject, Actor: tc.actor, Client: &authidentity.Client{ID: tc.client}}}
				},
			}))
			req := httptest.NewRequest(http.MethodGet, "/plugins/act-ep/things", nil)
			req.Header.Set("Authorization", "Bearer "+testJWT)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			require.Equal(t, tc.status, rr.Code, rr.Body.String())
			if tc.code == "" {
				assert.NotNil(t, pm.got)
				return
			}
			assert.JSONEq(t, `{"error":"`+tc.code+`"}`, rr.Body.String())
			assert.Nil(t, pm.got)
			require.Len(t, sink.events, 1)
			if tc.code == authidentity.ErrInvalidToken { // not recorded
				assert.Empty(t, sink.events[0].GatewayEvents)
				return
			}
			assert.Equal(t, tc.code, sink.events[0].ErrorType)
			assert.EqualValues(t, 7603, sink.events[0].Identity.AppID, "the App the request authenticated as")
			require.NotNil(t, sink.events[0].Identity.Context)
			assert.Equal(t, "alice", sink.events[0].Identity.Context.Subject.ID)
		})
	}
}

// dropCachedApps removes the Apps from the process-wide endpoint cache now and
// when the test ends.
func dropCachedApps(t *testing.T, ids ...uint) {
	drop := func() {
		endpointAppCache.mu.Lock()
		defer endpointAppCache.mu.Unlock()
		for _, id := range ids {
			delete(endpointAppCache.items, id)
		}
	}
	drop()
	t.Cleanup(drop)
}

// agentGrantsManagement answers GetAppGrants with one acting agent's App.
type agentGrantsManagement struct {
	services.ManagementServiceInterface
	app *database.App
	err error
}

func (m *agentGrantsManagement) GetAppGrants(uint) (*database.App, error) { return m.app, m.err }

// TestPluginEndpoint_ActingAgentGrants: a token whose client is App A's and
// whose actor is agent B gives the plugin App A with only the plugin
// resources B holds too (TAS-84 znqr.307).
func TestPluginEndpoint_ActingAgentGrants(t *testing.T) {
	gin.SetMode(gin.TestMode)
	assoc := func(plugin uint32, kind string, ids ...string) *pb.AppPluginResourceAssociation {
		a := &pb.AppPluginResourceAssociation{PluginId: plugin, ResourceTypeSlug: kind, InstanceIds: ids}
		for _, id := range ids {
			a.Instances = append(a.Instances, &pb.AppPluginResourceInstance{Id: id, Name: "name-" + id})
		}
		return a
	}
	// The JSON the gateway's sync stores for the agent's App.
	held, err := json.Marshal([]*pb.AppPluginResourceAssociation{assoc(41, "servers", "shared", "agent-only"), assoc(42, "servers", "app-only")})
	require.NoError(t, err)
	own := []*pb.AppPluginResourceAssociation{assoc(41, "servers", "shared", "app-only"), assoc(41, "prompts", "shared")}
	appA := &pb.App{Id: 7611, Name: "A", IsActive: true, MonthlyBudget: 5, Metadata: map[string]string{"k": "v"}, PluginResources: own}
	dropCachedApps(t, 7611)
	endpointAppCache.set(7611, appA, false)

	for _, tc := range []struct {
		name, agentID string
		mgmt          agentGrantsManagement
		noStore       bool
		status        int
		body          string
		want          []*pb.AppPluginResourceAssociation
	}{
		{name: "both hold one instance", agentID: "7612", mgmt: agentGrantsManagement{app: &database.App{IsActive: true, PluginResourcesJSON: held}},
			status: http.StatusOK, want: []*pb.AppPluginResourceAssociation{assoc(41, "servers", "shared")}},
		{name: "the agent holds none", agentID: "7612", mgmt: agentGrantsManagement{app: &database.App{IsActive: true}}, status: http.StatusOK},
		{name: "the App is the agent", agentID: "7611", mgmt: agentGrantsManagement{err: errors.New("not read")}, status: http.StatusOK, want: own},
		{name: "no agent", mgmt: agentGrantsManagement{err: errors.New("not read")}, status: http.StatusOK, want: own},
		{name: "inactive agent App", agentID: "7612", mgmt: agentGrantsManagement{app: &database.App{PluginResourcesJSON: held}},
			status: http.StatusForbidden, body: "app is inactive"},
		{name: "no agent App", agentID: "7612", status: http.StatusServiceUnavailable, body: "credential_check_unavailable"},
		{name: "no App store", agentID: "7612", noStore: true, status: http.StatusServiceUnavailable, body: "credential_check_unavailable"},
		{name: "agent App not readable", agentID: "7612", mgmt: agentGrantsManagement{err: errors.New("db down")},
			status: http.StatusServiceUnavailable, body: "credential_check_unavailable"},
		{name: "agent grants not readable", agentID: "7612", mgmt: agentGrantsManagement{app: &database.App{IsActive: true, PluginResourcesJSON: []byte("{")}},
			status: http.StatusServiceUnavailable, body: "credential_check_unavailable"},
		{name: "agent has a null grant", agentID: "7612", mgmt: agentGrantsManagement{app: &database.App{IsActive: true, PluginResourcesJSON: []byte("[null]")}},
			status: http.StatusServiceUnavailable, body: "credential_check_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 41, PluginName: "grants-ep", RequireAuth: true}}
			svcs := &services.ServiceContainer{Management: &tc.mgmt}
			if tc.noStore {
				svcs = nil
			}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
				PluginManager: pm,
				Services:      svcs,
				TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
					return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7611, IssuerSlug: "idp", ClientID: "client",
						Identity: &authidentity.IdentityContext{AgentID: tc.agentID, Client: &authidentity.Client{ID: "client"}}}
				},
			}))
			req := httptest.NewRequest(http.MethodGet, "/plugins/grants-ep/things", nil)
			req.Header.Set("Authorization", "Bearer "+testJWT)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			require.Equal(t, tc.status, rr.Code, rr.Body.String())
			if tc.status != http.StatusOK {
				assert.Contains(t, rr.Body.String(), tc.body)
				assert.Nil(t, pm.got)
				return
			}
			require.NotNil(t, pm.got)
			want, _ := proto.Clone(appA).(*pb.App)
			want.PluginResources = tc.want
			assert.True(t, proto.Equal(want, pm.got.App), "got %v", pm.got.App)
			assert.Len(t, appA.PluginResources, 2, "the cached App is not changed")
			assert.Len(t, appA.PluginResources[0].InstanceIds, 2)
		})
	}
}

// An App key on a custom endpoint names the same caller as on the LLM routes
// (rule R7): a project member's key its user, any other App's key nobody.
func TestEndpointAppKey_NamesTheMember(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_member_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	created := timestamppb.New(time.Now().Add(-time.Hour))
	app := func(id uint32, kind string) *pb.AppConfig {
		return &pb.AppConfig{Id: id, Name: kind, IsActive: true, CreatedAt: created, UpdatedAt: created, UserId: 42, Kind: kind}
	}
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
		Version: "1", Checksum: "plugin-endpoint-member-1", SnapshotTime: timestamppb.Now(),
		Apps: []*pb.AppConfig{app(7511, models.AppKindProjectMember), app(7512, models.AppKindApp)}}))
	hasher, err := credhash.New("0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	hybrid := services.NewHybridGatewayService(db, database.NewRepository(db), "", config.HubSpokeConfig{}, hasher)
	t.Cleanup(hybrid.Stop)
	list, err := services.NewCredentialSync(db, time.Hour)
	require.NoError(t, err)
	require.NoError(t, list.Sync(context.Background(), syncedKeys{
		{CredentialID: 1, SecretHash: hasher.Hash("member"), AppID: 7511, Active: true, UpdatedAt: time.Now()},
		{CredentialID: 2, SecretHash: hasher.Hash("shared"), AppID: 7512, Active: true, UpdatedAt: time.Now()},
	}))
	hybrid.SetCredentialSync(list)

	res, err := hybrid.ValidateAPIToken("member")
	require.NoError(t, err)
	id := endpointAppKey(res)
	assert.Equal(t, uint(7511), id.AppID)
	assert.Equal(t, uint(42), id.UserID)
	assert.True(t, id.Subject.Verified())
	res, err = hybrid.ValidateAPIToken("shared")
	require.NoError(t, err)
	id = endpointAppKey(res)
	assert.Equal(t, uint(7512), id.AppID)
	assert.Zero(t, id.UserID)
	assert.Nil(t, id.Subject)
}
