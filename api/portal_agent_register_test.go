package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pendingAgentsSpy adds the pending agent members and agent member updates
// to agentProjectsSpy, standing in for the Enterprise projects service:
// it records who added what, and makes the member App the way the
// Enterprise service does (owned by the project, key off for approval).
type pendingAgentsSpy struct {
	*agentProjectsSpy
	f          *myAgentsFixture
	added      []uint // actor ids
	approved   []uint // App ids
	rejected   []uint // App ids
	pendingErr error  // PendingAgentApp fails with it
	updated    []string
	// badContexts: calls whose context has no deadline or was cancelled.
	badContexts []string
	// The acting user of each call's context.
	addedFor, approvedFor, rejectedFor []uint
}

var (
	_ projects.PendingAgentMembers = (*pendingAgentsSpy)(nil)
	_ projects.AgentMembers        = (*pendingAgentsSpy)(nil)
)

// noteContext records a call whose context ends with the request, or never.
func (s *pendingAgentsSpy) noteContext(ctx context.Context) {
	if _, bounded := ctx.Deadline(); !bounded {
		s.badContexts = append(s.badContexts, "no deadline")
	}
	if ctx.Err() != nil {
		s.badContexts = append(s.badContexts, ctx.Err().Error())
	}
}

func (s *pendingAgentsSpy) AddPendingAgentMember(ctx context.Context, actor *models.User, projectID uint, in projects.AgentMemberInput) (*projects.AgentMember, error) {
	s.added = append(s.added, actor.ID)
	s.addedFor = append(s.addedFor, audit.ActingUserFrom(ctx))
	s.noteContext(ctx)
	db := s.f.a.service.DB
	pid := projectID
	app := &models.App{Name: in.Name, UserID: actor.ID, Kind: models.AppKindAgent, OwnerType: models.AppOwnerProject,
		ManagedByProject: true, ProjectID: &pid, AgentType: in.AgentType, MinAssurance: in.MinAssurance,
		AgentStatus: models.AgentStatusSuspended}
	if err := app.Create(db); err != nil {
		return nil, err
	}
	if err := db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).
		Update("suspended_reason", models.CredentialSuspendedPendingApproval).Error; err != nil {
		return nil, err
	}
	m := models.ProjectMember{ProjectID: projectID, Kind: models.ProjectMemberKindAgent, Status: models.ProjectMemberPending, AppID: &app.ID}
	if err := db.Create(&m).Error; err != nil {
		return nil, err
	}
	return &projects.AgentMember{ProjectMember: m, Name: app.Name}, nil
}

func (s *pendingAgentsSpy) PendingAgentApp(_ context.Context, appID uint) (bool, error) {
	if s.pendingErr != nil {
		return false, s.pendingErr
	}
	var n int64
	err := s.f.a.service.DB.Model(&models.ProjectMember{}).
		Where("kind = ? AND app_id = ? AND status = ?", models.ProjectMemberKindAgent, appID, models.ProjectMemberPending).Count(&n).Error
	return n > 0, err
}

// ApprovePendingAgentMember makes the member active and approves its
// bindings, as the Enterprise service does: a SPIFFE ID for an administrator
// only.
func (s *pendingAgentsSpy) ApprovePendingAgentMember(ctx context.Context, appID uint) error {
	db := s.f.a.service.DB
	var app models.App
	if err := db.First(&app, appID).Error; err != nil {
		return err
	}
	var spiffe []uint
	if err := db.Model(&models.AppTokenBinding{}).Where("app_id = ? AND kind = ? AND approval_status = ?", appID,
		models.AppBindingSPIFFE, models.TokenBindingPending).Pluck("id", &spiffe).Error; err != nil {
		return err
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return services.ApproveSPIFFEBindings(tx, spiffe, projects.Approver(ctx))
	}); err != nil {
		return err
	}
	s.approved = append(s.approved, appID)
	s.approvedFor = append(s.approvedFor, audit.ActingUserFrom(ctx))
	return errors.Join(
		db.Model(&models.ProjectMember{}).Where("app_id = ?", appID).Update("status", models.ProjectMemberActive).Error,
		db.Model(&models.AppTokenBinding{}).Where("app_id = ?", appID).Update("approval_status", models.TokenBindingApproved).Error,
		db.Model(&models.App{}).Where("id = ?", appID).UpdateColumn("agent_status", models.AgentStatusActive).Error,
		db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).
			Updates(map[string]interface{}{"active": true, "suspended_reason": ""}).Error)
}

func (s *pendingAgentsSpy) RejectPendingAgentMember(ctx context.Context, appID uint) error {
	s.noteContext(ctx)
	s.rejected = append(s.rejected, appID)
	s.rejectedFor = append(s.rejectedFor, audit.ActingUserFrom(ctx))
	db := s.f.a.service.DB
	return errors.Join(
		db.Model(&models.ProjectMember{}).Where("app_id = ?", appID).Update("status", models.ProjectMemberRemoved).Error,
		db.Model(&models.AppTokenBinding{}).Where("app_id = ?", appID).Update("approval_status", models.TokenBindingRejected).Error,
		db.Model(&models.App{}).Where("id = ?", appID).UpdateColumn("agent_status", models.AgentStatusRevoked).Error)
}

func (s *pendingAgentsSpy) ListAgentMembers(context.Context, *models.User, uint) ([]projects.AgentMember, error) {
	return nil, nil
}

func (s *pendingAgentsSpy) AddAgentMember(context.Context, *models.User, uint, projects.AgentMemberInput) (*projects.AgentMember, error) {
	return nil, fmt.Errorf("not in this test")
}

func (s *pendingAgentsSpy) UpdateAgentMember(_ context.Context, actor *models.User, projectID, appID uint, in projects.MemberUpdate) (*projects.AgentMember, error) {
	s.updated = append(s.updated, fmt.Sprintf("%d:%d:%d:%s", actor.ID, projectID, appID, *in.Status))
	return &projects.AgentMember{}, nil
}

func (s *pendingAgentsSpy) RemoveAgentMember(context.Context, *models.User, uint, uint) error {
	return fmt.Errorf("not in this test")
}

// RequireProject: the fixture's projects do not require one (activating
// an App asks).
func (s *agentProjectsSpy) RequireProject() bool { return false }

// issuersOnly reads issuers from the database, as the Enterprise token auth
// service's GetIssuer does, for a Community build of these tests.
type issuersOnly struct {
	tokenauth.Service
	db *gorm.DB
}

func (s issuersOnly) GetIssuer(id uint) (*models.TokenIssuer, error) {
	var i models.TokenIssuer
	if err := s.db.First(&i, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, tokenauth.ErrNotFound
		}
		return nil, err
	}
	return &i, nil
}

func (s issuersOnly) ListIssuers() ([]models.TokenIssuer, error) {
	var out []models.TokenIssuer
	return out, s.db.Order("id DESC").Find(&out).Error
}

// withPendingAgents swaps the fixture's projects service for one with
// pending agent members.
func (f *myAgentsFixture) withPendingAgents() *pendingAgentsSpy {
	spy := &pendingAgentsSpy{agentProjectsSpy: f.spy, f: f}
	f.a.service.Projects = spy
	return spy
}

func (f *myAgentsFixture) register(t *testing.T, user *models.User, body map[string]interface{}) (int, PortalAgentRegisteredBody, string) {
	t.Helper()
	w := apitest.PerformAuthRequest(f.a.router, "POST", "/common/agent-identities", body, user.APIKey)
	var out PortalAgentRegisteredBody
	if w.Code == http.StatusCreated {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	}
	return w.Code, out, w.Body.String()
}

func (f *myAgentsFixture) setStatus(t *testing.T, user *models.User, id uint, verb string) (int, PortalAgentBody, string) {
	t.Helper()
	w := apitest.PerformAuthRequest(f.a.router, "POST", fmt.Sprintf("/common/agent-identities/%d/%s", id, verb), nil, user.APIKey)
	var out PortalAgentBody
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	}
	return w.Code, out, w.Body.String()
}

func (f *myAgentsFixture) appCount(t *testing.T) int64 {
	t.Helper()
	var n int64
	require.NoError(t, f.a.service.DB.Model(&models.App{}).Count(&n).Error)
	return n
}

// takeClientOnWrite binds the client to another App (Zeus's agent) just
// before the next token binding is written for it, as a registration on
// another replica would; the flag reports that it ran.
func (f *myAgentsFixture) takeClientOnWrite(t *testing.T, issuerID uint, client string) *bool {
	t.Helper()
	ran := new(bool)
	hook := func(tx *gorm.DB) {
		b, ok := tx.Statement.Dest.(*models.AppTokenBinding)
		if !ok || *ran || b.ClientID != client || b.AppID == f.zeusAgent.ID {
			return
		}
		*ran = true
		other := &models.AppTokenBinding{AppID: f.zeusAgent.ID, Kind: models.AppBindingTokenClient, IssuerID: issuerID,
			TenantID: b.TenantID, ClientID: client, ApprovalStatus: models.TokenBindingApproved}
		if err := tx.Session(&gorm.Session{NewDB: true}).Create(other).Error; err != nil {
			t.Errorf("taking the client: %v", err)
		}
	}
	f.beforeCreate.Store(&hook)
	t.Cleanup(func() { f.beforeCreate.Store(nil) })
	return ran
}

func keyAgent(name string) map[string]interface{} {
	return map[string]interface{}{"name": name, "agent_type": "claude_code", "identity": map[string]interface{}{"kind": "key"}}
}

func idpAgent(name string, issuerID uint, client string, projectID *uint) map[string]interface{} {
	body := map[string]interface{}{"name": name, "identity": map[string]interface{}{
		"kind": "idp_client", "issuer_id": issuerID, "tenant_id": "tenant-1", "client_id": client}}
	if projectID != nil {
		body["project_id"] = *projectID
	}
	return body
}

// A standalone agent registered with a key: the key is in the registration
// response, once; it is off until an administrator approves the agent, and
// nothing the portal answers afterwards carries it.
func TestRegisterMyAgent_KeyShownOnce(t *testing.T) {
	f := newMyAgentsFixture(t)
	code, reg, raw := f.register(t, f.alice, keyAgent("Alice's new agent"))
	require.Equal(t, http.StatusCreated, code, raw)
	require.NotNil(t, reg.Key)
	require.NotEmpty(t, reg.Key.Secret)
	assert.True(t, reg.AwaitingApproval)
	assert.True(t, reg.Data.Mine)
	assert.True(t, reg.Data.CanManage)
	assert.Equal(t, models.AgentStatusActive, reg.Data.AgentStatus)

	app, err := f.a.service.GetAppByID(reg.Data.ID)
	require.NoError(t, err)
	assert.True(t, app.IsAgent())
	assert.Equal(t, f.alice.ID, app.UserID)
	assert.Equal(t, models.AppOwnerUser, app.OwnerType)
	assert.Nil(t, app.ProjectID)
	assert.Equal(t, reg.Key.KeyID, app.Credential.KeyID)
	assert.Equal(t, reg.Key.Secret, app.Credential.Secret)
	assert.False(t, app.Credential.Active, "the key waits for an administrator")
	assert.Empty(t, app.LLMs, "an administrator grants its assets")

	secret := reg.Key.Secret
	for _, path := range []string{
		fmt.Sprintf("/common/agent-identities/%d", app.ID),
		"/common/agent-identities",
		fmt.Sprintf("/common/apps/%d", app.ID),
		"/common/apps",
	} {
		w := apitest.PerformAuthRequest(f.a.router, "GET", path, nil, f.alice.APIKey)
		require.Equal(t, http.StatusOK, w.Code, "%s: %s", path, w.Body.String())
		assert.NotContains(t, w.Body.String(), secret, "%s returned the agent's key", path)
	}
	for _, verb := range []string{"suspend", "resume"} {
		code, _, raw := f.setStatus(t, f.alice, app.ID, verb)
		require.Equal(t, http.StatusOK, code, raw)
		assert.NotContains(t, raw, secret, "%s returned the agent's key", verb)
	}

	t.Run("an App that is not an agent still shows its owner its key", func(t *testing.T) {
		var cred models.Credential
		require.NoError(t, f.a.service.DB.First(&cred, f.aliceApp.CredentialID).Error)
		w := apitest.PerformAuthRequest(f.a.router, "GET", fmt.Sprintf("/common/apps/%d", f.aliceApp.ID), nil, f.alice.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Contains(t, w.Body.String(), cred.Secret)
	})
}

// Suspending and resuming an agent awaiting approval never switches its
// key on.
func TestRegisterMyAgent_ResumeDoesNotApprove(t *testing.T) {
	f := newMyAgentsFixture(t)
	code, reg, raw := f.register(t, f.alice, keyAgent("Pending"))
	require.Equal(t, http.StatusCreated, code, raw)
	for _, verb := range []string{"suspend", "resume", "resume"} {
		code, body, raw := f.setStatus(t, f.alice, reg.Data.ID, verb)
		require.Equal(t, http.StatusOK, code, raw)
		app, err := f.a.service.GetAppByID(reg.Data.ID)
		require.NoError(t, err)
		assert.False(t, app.Credential.Active, "after %s", verb)
		if verb == "suspend" {
			assert.Equal(t, models.AgentStatusSuspended, body.Data.AgentStatus)
		} else {
			assert.Equal(t, models.AgentStatusActive, body.Data.AgentStatus)
		}
	}
}

// A portal-registered agent's generated key always waits for an
// administrator: the gateway refuses it until the key is activated, and
// accepts it after.
func TestRegisterMyAgent_KeyRefusedUntilApproved(t *testing.T) {
	f := newMyAgentsFixture(t)
	code, reg, raw := f.register(t, f.alice, keyAgent("Waiting"))
	require.Equal(t, http.StatusCreated, code, raw)
	require.NotNil(t, reg.Key)
	assert.True(t, reg.AwaitingApproval)

	// A tool granted, so an accepted key has something to reach.
	db := f.a.service.DB
	tool := &models.Tool{Name: "Waiting tool", Slug: "waiting-tool"}
	require.NoError(t, db.Create(tool).Error)
	require.NoError(t, db.Model(&models.App{ID: reg.Data.ID}).Association("Tools").Append(tool))

	cv := proxy.NewCredentialValidator(f.a.service, nil)
	check := func() bool {
		ok, _ := cv.CheckAPICredential(reg.Key.Secret, "", "", "", tool.Slug, httptest.NewRequest(http.MethodGet, "/", nil))
		return ok
	}
	assert.False(t, check(), "refused before an administrator approves it")
	for _, verb := range []string{"suspend", "resume"} {
		code, _, raw := f.setStatus(t, f.alice, reg.Data.ID, verb)
		require.Equal(t, http.StatusOK, code, raw)
	}
	assert.False(t, check(), "the owner's resume is not an approval")

	require.NoError(t, agentkey.Approve(f.a.service, reg.Data.ID))
	assert.True(t, check(), "accepted once an administrator activates the key")
}

func TestRegisterMyAgent_Refusals(t *testing.T) {
	f := newMyAgentsFixture(t)
	before := f.appCount(t)

	t.Run("a project the caller does not lead", func(t *testing.T) {
		for name, roles := range map[string]map[uint]string{
			"no role":                nil,
			"Coordinator":            {f.apollo.ID: authz.ProjectCoordinator},
			"another project's Lead": {f.zeus.ID: authz.ProjectLead},
		} {
			f.setRoles(t, f.alice, roles)
			code, _, raw := f.register(t, f.alice, idpAgent("x", 1, "c-"+name, &f.apollo.ID))
			assert.Equal(t, http.StatusForbidden, code, "%s: %s", name, raw)
			assert.Contains(t, raw, "a project you lead", name)
		}
		f.setRoles(t, f.alice, nil)
		// A project that does not exist is refused the same way.
		missing := uint(999999)
		code, _, raw := f.register(t, f.alice, idpAgent("x", 1, "c", &missing))
		assert.Equal(t, http.StatusForbidden, code, raw)
	})

	t.Run("invalid fields", func(t *testing.T) {
		for name, body := range map[string]map[string]interface{}{
			"no name":         {"identity": map[string]interface{}{"kind": "key"}},
			"unknown kind":    {"name": "n", "identity": map[string]interface{}{"kind": "password"}},
			"no identity":     {"name": "n"},
			"bad assurance":   {"name": "n", "min_assurance": "great", "identity": map[string]interface{}{"kind": "key"}},
			"idp, no client":  {"name": "n", "identity": map[string]interface{}{"kind": "idp_client", "issuer_id": 1, "tenant_id": "t"}},
			"no SPIFFE ID":    {"name": "n", "identity": map[string]interface{}{"kind": "spiffe"}},
			"not a SPIFFE ID": {"name": "n", "identity": map[string]interface{}{"kind": "spiffe", "spiffe_id": "https://example.org/w"}},
		} {
			code, _, raw := f.register(t, f.alice, body)
			assert.Equal(t, http.StatusBadRequest, code, "%s: %s", name, raw)
		}
	})

	t.Run("Community Edition: no identity provider clients or SPIFFE IDs", func(t *testing.T) {
		if services.EnterpriseBindingsAvailable() {
			t.Skip("Enterprise build")
		}
		code, _, raw := f.register(t, f.alice, idpAgent("x", 1, "c", nil))
		assert.Equal(t, http.StatusPaymentRequired, code, raw)
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		for _, pid := range []*uint{nil, &f.apollo.ID} {
			code, _, raw = f.register(t, f.alice, spiffeAgent("x", "spiffe://example.org/x", pid))
			assert.Equal(t, http.StatusPaymentRequired, code, raw)
		}
		f.setRoles(t, f.alice, nil)
		w := apitest.PerformAuthRequest(f.a.router, "GET", "/common/agent-identity-issuers", nil, f.alice.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, `{"data":[]}`, w.Body.String())
	})

	assert.Equal(t, before, f.appCount(t), "a refused registration leaves no App")
}

// A minimum assurance is checked as on every other write of it (znqr.288):
// Enterprise only, and refused while a connected Microgateway would ignore
// it. A refused registration leaves nothing behind.
func TestRegisterMyAgent_MinAssurance(t *testing.T) {
	defer func(prev func() bool) { services.EnterpriseBindingsAvailable = prev }(services.EnterpriseBindingsAvailable)
	services.EnterpriseBindingsAvailable = func() bool { return true }
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	iss := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(iss).Error)
	spy := f.withPendingAgents()
	f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
	bodies := map[string]func() map[string]interface{}{
		"standalone, key":        func() map[string]interface{} { return keyAgent("a") },
		"standalone, IdP client": func() map[string]interface{} { return idpAgent("b", iss.ID, "client-b", nil) },
		"project agent":          func() map[string]interface{} { return idpAgent("c", iss.ID, "client-c", &f.apollo.ID) },
	}
	count := func() (out [4]int64) {
		for i, m := range []interface{}{&models.App{}, &models.Credential{}, &models.AppTokenBinding{}, &models.ProjectMember{}} {
			require.NoError(t, db.Unscoped().Model(m).Count(&out[i]).Error)
		}
		return out
	}
	before := count()
	refused := func(code int, check func(t *testing.T, raw string)) {
		for name, body := range bodies {
			b := body()
			b["min_assurance"] = "jwt"
			got, _, raw := f.register(t, f.alice, b)
			require.Equal(t, code, got, "%s: %s", name, raw)
			check(t, raw)
		}
		assert.Equal(t, before, count(), "nothing is left behind")
		assert.Empty(t, spy.added)
	}

	f.a.tokenAuth = nil
	refused(http.StatusPaymentRequired, func(t *testing.T, raw string) {
		assert.Equal(t, authz.CodeEnterpriseRequired, decodeErrorCode(t, []byte(raw)))
	})

	f.a.tokenAuth = issuersOnly{db: db}
	old := registerEdge(t, f.a, "edge-eu-old", "eu", models.EdgeStatusConnected, false)
	refused(http.StatusConflict, func(t *testing.T, raw string) {
		var body IdentityRequirementsEdgesError
		require.NoError(t, json.Unmarshal([]byte(raw), &body))
		require.Len(t, body.Edges, 1)
		assert.Equal(t, "edge-eu-old", body.Edges[0].EdgeID)
	})

	// None asked for is not checked; once the edge enforces it, neither is
	// refused.
	code, _, raw := f.register(t, f.alice, keyAgent("none asked"))
	require.Equal(t, http.StatusCreated, code, raw)
	old.Metadata = map[string]interface{}{models.EdgeMetadataCapabilities: models.EdgeCapabilityIdentityRequirements}
	require.NoError(t, db.Save(old).Error)
	for name, body := range bodies {
		b := body()
		b["min_assurance"] = "jwt"
		code, reg, raw := f.register(t, f.alice, b)
		require.Equal(t, http.StatusCreated, code, "%s: %s", name, raw)
		assert.Equal(t, "jwt", reg.Data.MinAssurance, name)
	}
}

// An identity provider client: the agent waits in the token approvals
// (inactive, flagged, its binding pending), and a client bound to any App
// is refused without naming it or leaving an App behind.
func TestRegisterMyAgent_IdPClient(t *testing.T) {
	defer func(prev func() bool) { services.EnterpriseBindingsAvailable = prev }(services.EnterpriseBindingsAvailable)
	services.EnterpriseBindingsAvailable = func() bool { return true }
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	if !tokenauth.IsEnterpriseAvailable() {
		f.a.tokenAuth = issuersOnly{db: db}
	}
	iss := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(iss).Error)

	t.Run("standalone, awaiting approval", func(t *testing.T) {
		code, reg, raw := f.register(t, f.alice, idpAgent("Alice's IdP agent", iss.ID, "alice-client", nil))
		require.Equal(t, http.StatusCreated, code, raw)
		assert.Nil(t, reg.Key, "no key is shown for an identity provider client")
		assert.True(t, reg.AwaitingApproval)
		require.Len(t, reg.Data.Bindings, 2)
		assert.Equal(t, models.AppBindingKey, reg.Data.Bindings[0].Kind)
		assert.True(t, reg.Data.Bindings[0].SwitchedOff, "its own key was never switched on")
		assert.Equal(t, models.AppBindingTokenClient, reg.Data.Bindings[1].Kind)
		assert.Equal(t, models.TokenBindingPending, reg.Data.Bindings[1].ApprovalStatus)

		app, err := f.a.service.GetAppByID(reg.Data.ID)
		require.NoError(t, err)
		assert.False(t, app.IsActive)
		assert.False(t, app.Credential.Active)
		flags, _ := app.Metadata[services.AppGovernanceFlagsKey].(map[string]interface{})
		assert.Contains(t, flags, services.TokenClientPendingApprovalFlag)

		// The admins' approval makes it live.
		_, err = f.a.service.ApproveTokenBinding(app.ID, 1)
		require.NoError(t, err)
		app, err = f.a.service.GetAppByID(app.ID)
		require.NoError(t, err)
		assert.True(t, app.IsActive)
		assert.True(t, app.Credential.Active)
	})

	t.Run("suspended or revoked while it awaits approval: 409, and it still awaits it", func(t *testing.T) {
		code, reg, raw := f.register(t, f.alice, idpAgent("Suspended", iss.ID, "suspended-client", nil))
		require.Equal(t, http.StatusCreated, code, raw)
		approve := func() (int, string) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(reg.Data.ID)}}
			f.a.approveAppTokenBinding(c)
			return w.Code, w.Body.String()
		}
		stillAwaits := func() {
			t.Helper()
			app, err := f.a.service.GetAppByID(reg.Data.ID)
			require.NoError(t, err)
			assert.False(t, app.IsActive)
			assert.False(t, app.Credential.Active)
			var b models.AppTokenBinding
			require.NoError(t, db.Where("app_id = ?", app.ID).First(&b).Error)
			assert.Equal(t, models.TokenBindingPending, b.ApprovalStatus)
		}
		code, _, raw = f.setStatus(t, f.alice, reg.Data.ID, "suspend")
		require.Equal(t, http.StatusOK, code, raw)
		code, raw = approve()
		assert.Equal(t, http.StatusConflict, code, raw)
		assert.Contains(t, raw, "Resume it, then approve it")
		stillAwaits()

		_, err := f.a.service.SetAgentStatus(reg.Data.ID, models.AgentStatusActive, 1)
		require.NoError(t, err)
		app, err := f.a.service.ApproveTokenBinding(reg.Data.ID, 1)
		require.NoError(t, err)
		assert.True(t, app.IsActive && app.Credential.Active, "approved once it is resumed")

		code, reg, raw = f.register(t, f.alice, idpAgent("Revoked", iss.ID, "revoked-client", nil))
		require.Equal(t, http.StatusCreated, code, raw)
		_, err = f.a.service.SetAgentStatus(reg.Data.ID, models.AgentStatusRevoked, 1)
		require.NoError(t, err)
		code, raw = approve()
		assert.Equal(t, http.StatusConflict, code, raw)
		assert.Contains(t, raw, "Reject it instead")
		stillAwaits()
		require.NoError(t, f.a.service.RejectTokenBinding(reg.Data.ID, 1), "what the answer says to do works")
	})

	// Its client removed, it still awaits approval, until activating the App
	// decides that: then only its key is left to approve, as that of an agent
	// with a generated key, and a rejection never deletes it.
	t.Run("client removed, then activated by hand", func(t *testing.T) {
		register := func(name string) uint {
			code, reg, raw := f.register(t, f.alice, idpAgent(name, iss.ID, name, nil))
			require.Equal(t, http.StatusCreated, code, raw)
			require.NoError(t, models.DeleteAppTokenBinding(db, reg.Data.ID))
			return reg.Data.ID
		}
		live := func(id uint) {
			t.Helper()
			app, err := f.a.service.GetAppByID(id)
			require.NoError(t, err, "not deleted")
			assert.True(t, app.IsActive)
			assert.True(t, app.Credential.Active)
		}

		id := register("activated-client")
		_, err := f.a.service.SetAppActive(id, true, 1)
		require.NoError(t, err)
		require.NoError(t, agentkey.Approve(f.a.service, id))
		f.assertFlagged(t, false, id)
		assert.ErrorIs(t, f.a.service.RejectTokenBinding(id, 1), services.ErrTokenBindingNotPending)
		_, err = f.a.service.ApproveTokenBinding(id, 1)
		assert.ErrorIs(t, err, services.ErrTokenBindingNotPending)
		live(id)

		// Only the App is on: its key still awaits approval.
		id = register("app-on-client")
		_, err = f.a.service.SetAppActive(id, true, 1)
		require.NoError(t, err)
		f.assertFlagged(t, false, id)
		app, err := f.a.service.GetAppByID(id)
		require.NoError(t, err)
		awaiting, err := models.AgentsAwaitingApproval(db, []models.App{*app})
		require.NoError(t, err)
		assert.True(t, awaiting[id])
		assert.ErrorIs(t, f.a.service.RejectTokenBinding(id, 1), services.ErrTokenBindingNotPending)
		require.NoError(t, agentkey.Approve(f.a.service, id))
		live(id)

		id = register("rejected-client")
		require.NoError(t, f.a.service.RejectTokenBinding(id, 1))
		_, err = f.a.service.GetAppByID(id)
		assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	})

	// On by hand while its client is still pending: it serves by its key, so
	// it is not deleted.
	t.Run("live with a pending client: not rejected", func(t *testing.T) {
		code, reg, raw := f.register(t, f.alice, idpAgent("Live", iss.ID, "live-client", nil))
		require.Equal(t, http.StatusCreated, code, raw)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", reg.Data.ID).UpdateColumn("is_active", true).Error)
		require.NoError(t, agentkey.Approve(f.a.service, reg.Data.ID))
		assert.ErrorIs(t, f.a.service.RejectTokenBinding(reg.Data.ID, 1), services.ErrAgentInUse)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(reg.Data.ID)}}
		f.a.rejectAppTokenBinding(c)
		assert.Equal(t, http.StatusConflict, w.Code)
		assert.Contains(t, w.Body.String(), services.ErrAgentInUse.Error())
		app, err := f.a.service.GetAppByID(reg.Data.ID)
		require.NoError(t, err, "not deleted")
		assert.Equal(t, models.AgentStatusActive, app.AgentStatus)

		// Its owner is disabled, so it is not served now; it was approved, so
		// it is not deleted either.
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", app.UserID).UpdateColumn("disabled", true).Error)
		defer func() {
			require.NoError(t, db.Model(&models.User{}).Where("id = ?", app.UserID).UpdateColumn("disabled", false).Error)
		}()
		assert.ErrorIs(t, f.a.service.RejectTokenBinding(reg.Data.ID, 1), services.ErrAgentInUse)
		_, err = f.a.service.GetAppByID(reg.Data.ID)
		assert.NoError(t, err, "not deleted")
	})

	// The decision to reject and the deletion are one step: whatever is tried
	// before the clean-up is done, the agent does not go live.
	t.Run("approved or activated while it is being rejected", func(t *testing.T) {
		code, reg, raw := f.register(t, f.alice, idpAgent("Racing", iss.ID, "racing-client", nil))
		require.Equal(t, http.StatusCreated, code, raw)
		id, tried := reg.Data.ID, false
		app, err := f.a.service.GetAppByID(id)
		require.NoError(t, err)
		const cb = "test:race"
		// The clean-up looks for the deleted App of the key, outside any
		// transaction.
		require.NoError(t, db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
			if _, ok := tx.Statement.Model.(*models.App); !ok || !tx.Statement.Unscoped || tried {
				return
			}
			tried = true
			_, err := f.a.service.ApproveTokenBinding(id, 1)
			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
			assert.ErrorIs(t, f.a.service.ActivateAppCredential(id), gorm.ErrRecordNotFound)
			_, err = f.a.service.SetAppActive(id, true, 1)
			assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
		}))
		defer func() { require.NoError(t, db.Callback().Query().Remove(cb)) }()
		require.NoError(t, f.a.service.RejectTokenBinding(id, 1))
		assert.True(t, tried)
		assert.ErrorIs(t, db.First(&models.Credential{}, app.CredentialID).Error, gorm.ErrRecordNotFound, "its key is deleted too")
	})

	// A rejection that is refused or fails writes nothing: no update of the
	// App is even tried, so none has to be undone.
	t.Run("refused or failed: unchanged", func(t *testing.T) {
		unchanged := func(t *testing.T, id uint, want error) {
			t.Helper()
			before, err := f.a.service.GetAppByID(id)
			require.NoError(t, err)
			restore := f.failOn(t, "apps", errors.New("no write to the App may be needed"))
			got := f.a.service.RejectTokenBinding(id, 1)
			restore()
			assert.ErrorIs(t, got, want)
			after, err := f.a.service.GetAppByID(id)
			require.NoError(t, err)
			assert.Equal(t, before.AgentStatus, after.AgentStatus)
			assert.Equal(t, before.IsActive, after.IsActive)
			assert.Equal(t, before.Metadata, after.Metadata)
			assert.Equal(t, before.Credential.Active, after.Credential.Active)
			var b models.AppTokenBinding
			require.NoError(t, db.Where("app_id = ? AND kind = ?", id, models.AppBindingTokenClient).First(&b).Error)
			assert.Equal(t, models.TokenBindingPending, b.ApprovalStatus)
		}
		pending := func(t *testing.T, name string) uint {
			code, reg, raw := f.register(t, f.alice, idpAgent(name, iss.ID, name, nil))
			require.Equal(t, http.StatusCreated, code, raw)
			return reg.Data.ID
		}

		t.Run("a project's agent the project does not hold as pending", func(t *testing.T) {
			f.withPendingAgents()
			id := pending(t, "member-client")
			require.NoError(t, db.Model(&models.App{}).Where("id = ?", id).UpdateColumn("managed_by_project", true).Error)
			unchanged(t, id, projects.ErrManagedByProject)
			// In use too: its key is not the administrator's to switch off.
			require.NoError(t, db.Model(&models.App{}).Where("id = ?", id).UpdateColumn("is_active", true).Error)
			app, err := f.a.service.GetAppByID(id)
			require.NoError(t, err)
			require.NoError(t, app.ActivateCredential(db))
			unchanged(t, id, projects.ErrManagedByProject)
		})
		t.Run("a template of token authentication mappings", func(t *testing.T) {
			id := pending(t, "template-client")
			m := &models.TokenAuthTemplateMapping{PermissionTag: "tag", TemplateAppID: id}
			require.NoError(t, db.Create(m).Error)
			code := &services.AppIsTemplateError{}
			before, err := f.a.service.GetAppByID(id)
			require.NoError(t, err)
			assert.ErrorAs(t, f.a.service.RejectTokenBinding(id, 1), &code)
			after, err := f.a.service.GetAppByID(id)
			require.NoError(t, err)
			assert.Equal(t, before.AgentStatus, after.AgentStatus)
			require.NoError(t, db.Unscoped().Delete(m).Error)
		})
		for _, table := range []string{"apps", "credentials"} {
			t.Run("the deletion fails: "+table, func(t *testing.T) {
				id := pending(t, "kept-client-"+table)
				refused := errors.New("refused")
				const cb = "test:fail-delete"
				require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register(cb, func(tx *gorm.DB) {
					if tx.Statement.Table == table {
						_ = tx.AddError(refused)
					}
				}))
				unchanged(t, id, refused)
				require.NoError(t, db.Callback().Delete().Remove(cb))
				require.NoError(t, f.a.service.RejectTokenBinding(id, 1), "rejecting it again works")
			})
		}
	})

	t.Run("a client already bound elsewhere", func(t *testing.T) {
		require.NoError(t, models.CreateAppBinding(db, &models.AppTokenBinding{AppID: f.bobAgent.ID, Kind: models.AppBindingTokenClient,
			IssuerID: iss.ID, TenantID: "tenant-1", ClientID: "bobs-client", ApprovalStatus: models.TokenBindingApproved}))
		code, _, raw := f.register(t, f.alice, idpAgent("First", iss.ID, "alice-second-client", nil))
		require.Equal(t, http.StatusCreated, code, raw)
		before := f.appCount(t)
		code, _, raw = f.register(t, f.alice, idpAgent("Claim", iss.ID, "bobs-client", nil))
		assert.Equal(t, http.StatusConflict, code, raw)
		assert.NotContains(t, raw, f.bobAgent.Name)
		assert.NotContains(t, raw, fmt.Sprint(f.bobAgent.ID))
		// Alice's own pending client is taken too.
		code, _, raw = f.register(t, f.alice, idpAgent("Again", iss.ID, "alice-second-client", nil))
		assert.Equal(t, http.StatusConflict, code, raw)
		assert.Equal(t, before, f.appCount(t), "no App is left behind")
		var b models.AppTokenBinding
		require.NoError(t, db.Where("client_id = ?", "bobs-client").First(&b).Error)
		assert.Equal(t, f.bobAgent.ID, b.AppID, "the binding still names Bob's agent")
	})

	t.Run("a client taken between the check and the write", func(t *testing.T) {
		before := f.appCount(t)
		race := f.takeClientOnWrite(t, iss.ID, "racy")
		code, _, raw := f.register(t, f.alice, idpAgent("Racy", iss.ID, "racy", nil))
		assert.Equal(t, http.StatusConflict, code, raw)
		require.True(t, *race, "the race ran")
		assert.Equal(t, before, f.appCount(t), "the App is removed")
	})

	t.Run("the issuers a user can pick: enabled ones, id and name only", func(t *testing.T) {
		off := &models.TokenIssuer{Name: "Off", Slug: "off", IssuerURL: "https://off.example.com"}
		require.NoError(t, db.Create(off).Error)
		w := apitest.PerformAuthRequest(f.a.router, "GET", "/common/agent-identity-issuers", nil, f.alice.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, fmt.Sprintf(`{"data":[{"id":%d,"name":"IdP"}]}`, iss.ID), w.Body.String())
	})

	t.Run("no issuer is offered that registering would refuse", func(t *testing.T) {
		defer func(prev tokenauth.Service) { f.a.tokenAuth = prev }(f.a.tokenAuth)
		f.a.tokenAuth = nil
		w := apitest.PerformAuthRequest(f.a.router, "GET", "/common/agent-identity-issuers", nil, f.alice.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, `{"data":[]}`, w.Body.String())
		code, _, raw := f.register(t, f.alice, idpAgent("x", iss.ID, "unoffered", nil))
		assert.Equal(t, http.StatusPaymentRequired, code, raw)
	})

	t.Run("an issuer that does not exist", func(t *testing.T) {
		code, _, raw := f.register(t, f.alice, idpAgent("x", 424242, "c", nil))
		assert.Equal(t, http.StatusBadRequest, code, raw)
	})

	t.Run("a disabled issuer, whatever the form offers", func(t *testing.T) {
		off := &models.TokenIssuer{Name: "Disabled", Slug: "disabled", IssuerURL: "https://disabled.example.com"}
		require.NoError(t, db.Create(off).Error)
		require.NoError(t, db.Model(off).UpdateColumn("enabled", false).Error)
		before := f.appCount(t)
		for _, pid := range []*uint{nil, &f.apollo.ID} {
			f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
			code, _, raw := f.register(t, f.alice, idpAgent("Off", off.ID, "off-client", pid))
			assert.Equal(t, http.StatusBadRequest, code, raw)
			assert.Contains(t, raw, "disabled")
		}
		f.setRoles(t, f.alice, nil)
		assert.Equal(t, before, f.appCount(t), "nothing is created")
	})

	t.Run("in a project the caller leads: a pending agent member", func(t *testing.T) {
		spy := f.withPendingAgents()
		defer func() { f.a.service.Projects = f.spy }()
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})

		code, reg, raw := f.register(t, f.alice, idpAgent("Apollo: Alice's bot", iss.ID, "apollo-client", &f.apollo.ID))
		require.Equal(t, http.StatusCreated, code, raw)
		assert.Equal(t, []uint{f.alice.ID}, spy.added, "added by Alice")
		assert.True(t, reg.AwaitingApproval)
		assert.Nil(t, reg.Key)
		assert.Equal(t, models.AppOwnerProject, reg.Data.OwnerType)
		assert.True(t, reg.Data.CanManage, "its project's Lead manages it")
		app, err := f.a.service.GetAppByID(reg.Data.ID)
		require.NoError(t, err)
		require.NotNil(t, app.ProjectID)
		assert.Equal(t, f.apollo.ID, *app.ProjectID)
		flags, _ := app.Metadata[services.AppGovernanceFlagsKey].(map[string]interface{})
		assert.Contains(t, flags, services.TokenClientPendingApprovalFlag)
		var b models.AppTokenBinding
		require.NoError(t, db.Where("app_id = ? AND kind = ?", app.ID, models.AppBindingTokenClient).First(&b).Error)
		assert.Equal(t, models.TokenBindingPending, b.ApprovalStatus)
		assert.Empty(t, spy.rejected)

		// A client taken after the check: the member is withdrawn.
		race := f.takeClientOnWrite(t, iss.ID, "late")
		code, _, raw = f.register(t, f.alice, idpAgent("Late", iss.ID, "late", &f.apollo.ID))
		assert.Equal(t, http.StatusConflict, code, raw)
		require.True(t, *race, "the race ran")
		require.Len(t, spy.added, 2)
		var late models.App
		require.NoError(t, db.Where("name = ?", "Late").First(&late).Error)
		assert.Equal(t, []uint{late.ID}, spy.rejected, "the half-made member is withdrawn")
		lateApp, err := f.a.service.GetAppByID(late.ID)
		require.NoError(t, err)
		flags, _ = lateApp.Metadata[services.AppGovernanceFlagsKey].(map[string]interface{})
		assert.NotContains(t, flags, services.TokenClientPendingApprovalFlag, "a withdrawn member is not listed for approval")
		assert.False(t, lateApp.Credential.Active)
	})
}

// A project agent's description is saved with it; if it cannot be, the
// registration fails and the member is withdrawn, not made without it.
func TestRegisterMyAgent_MemberDescription(t *testing.T) {
	defer func(prev func() bool) { services.EnterpriseBindingsAvailable = prev }(services.EnterpriseBindingsAvailable)
	services.EnterpriseBindingsAvailable = func() bool { return true }
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	f.a.tokenAuth = issuersOnly{db: db}
	iss := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(iss).Error)
	spy := f.withPendingAgents()
	defer func() { f.a.service.Projects = f.spy }()
	f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})

	body := idpAgent("Described", iss.ID, "described-client", &f.apollo.ID)
	body["description"] = "  Sorts the inbox  "
	code, reg, raw := f.register(t, f.alice, body)
	require.Equal(t, http.StatusCreated, code, raw)
	assert.Equal(t, "Sorts the inbox", reg.Data.Description)
	app, err := f.a.service.GetAppByID(reg.Data.ID)
	require.NoError(t, err)
	assert.Equal(t, "Sorts the inbox", app.Description)

	// The description's write fails: no agent is left without it.
	hook := func(tx *gorm.DB) {
		if m, ok := tx.Statement.Dest.(map[string]interface{}); ok {
			if _, ok := m["description"]; ok {
				_ = tx.AddError(fmt.Errorf("disk full"))
			}
		}
		if col, ok := tx.Statement.Dest.(string); ok && col == "description" {
			_ = tx.AddError(fmt.Errorf("disk full"))
		}
	}
	f.beforeUpdate.Store(&hook)
	body = idpAgent("Undescribed", iss.ID, "undescribed-client", &f.apollo.ID)
	body["description"] = "lost?"
	code, _, raw = f.register(t, f.alice, body)
	assert.Equal(t, http.StatusInternalServerError, code, raw)
	var failed models.App
	require.NoError(t, db.Where("name = ?", "Undescribed").First(&failed).Error)
	assert.Equal(t, []uint{failed.ID}, spy.rejected, "the member is withdrawn")
	var n int64
	require.NoError(t, db.Model(&models.AppTokenBinding{}).Where("client_id = ?", "undescribed-client").Count(&n).Error)
	assert.Zero(t, n, "it holds no binding")

	// Adding and withdrawing outlive a cancelled request, but not for ever.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = f.a.service.RegisterPortalAgent(cancelled, f.alice, services.PortalAgentRegistration{
		Name: "Cancelled", Description: "lost?", ProjectID: &f.apollo.ID,
		Identity: services.PortalAgentIdentity{Kind: services.PortalAgentIdentityIdP, IssuerID: iss.ID, TenantID: "tenant-1", ClientID: "cancelled-client"},
	}, func(uint) (*models.TokenIssuer, error) { return iss, nil })
	require.ErrorContains(t, err, "disk full")
	assert.Len(t, spy.rejected, 2, "withdrawn although the request was cancelled")
	assert.Empty(t, spy.badContexts)

	// The audit names the user for the registration, not for a withdrawal.
	assert.Equal(t, []uint{f.alice.ID, f.alice.ID, f.alice.ID}, spy.addedFor)
	assert.Equal(t, []uint{0, 0}, spy.rejectedFor)
}

// The owner, or the agent's project's Lead, suspends and resumes it;
// anyone else who sees it is refused, and one who does not gets a 404.
func TestMyAgents_SuspendResume(t *testing.T) {
	f := newMyAgentsFixture(t)

	t.Run("the owner", func(t *testing.T) {
		code, body, raw := f.setStatus(t, f.alice, f.aliceAgent.ID, "suspend")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, models.AgentStatusSuspended, body.Data.AgentStatus)
		app, err := f.a.service.GetAppByID(f.aliceAgent.ID)
		require.NoError(t, err)
		assert.False(t, app.Credential.Active)
		assert.Equal(t, models.CredentialSuspendedAgent, app.Credential.SuspendedReason)

		code, body, raw = f.setStatus(t, f.alice, f.aliceAgent.ID, "resume")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, models.AgentStatusActive, body.Data.AgentStatus)
		app, err = f.a.service.GetAppByID(f.aliceAgent.ID)
		require.NoError(t, err)
		assert.True(t, app.Credential.Active)
	})

	t.Run("another user's agent: not found", func(t *testing.T) {
		for _, verb := range []string{"suspend", "resume"} {
			code, _, raw := f.setStatus(t, f.alice, f.bobAgent.ID, verb)
			assert.Equal(t, http.StatusNotFound, code, raw)
		}
		app, err := f.a.service.GetAppByID(f.bobAgent.ID)
		require.NoError(t, err)
		assert.Equal(t, models.AgentStatusActive, app.AgentStatus)
	})

	t.Run("an agent the caller only sees", func(t *testing.T) {
		// Alice is a member of Apollo, not its Lead.
		for _, app := range []*models.App{f.bobMember, f.apolloAgent} {
			code, _, raw := f.setStatus(t, f.alice, app.ID, "suspend")
			assert.Equal(t, http.StatusForbidden, code, "%s: %s", app.Name, raw)
		}
	})

	t.Run("a revoked agent", func(t *testing.T) {
		f.setRoles(t, f.alice, map[uint]string{f.zeus.ID: authz.ProjectLead})
		require.NoError(t, f.a.service.DB.Model(&models.App{}).Where("id = ?", f.alicePinned.ID).
			UpdateColumn("agent_status", models.AgentStatusRevoked).Error)
		code, _, raw := f.setStatus(t, f.alice, f.alicePinned.ID, "resume")
		assert.Equal(t, http.StatusConflict, code, raw)
	})

	t.Run("a project's revoked agent, by its Lead", func(t *testing.T) {
		spy := f.withPendingAgents()
		defer func() { f.a.service.Projects = f.spy }()
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		setStatus := func(status string) {
			require.NoError(t, f.a.service.DB.Model(&models.App{}).Where("id = ?", f.apolloAgent.ID).UpdateColumn("agent_status", status).Error)
		}
		before, err := f.a.service.GetAppByID(f.apolloAgent.ID)
		require.NoError(t, err)
		setStatus(models.AgentStatusRevoked)
		defer setStatus(before.AgentStatus)
		for _, op := range []string{"resume", "suspend"} {
			code, _, raw := f.setStatus(t, f.alice, f.apolloAgent.ID, op)
			assert.Equal(t, http.StatusConflict, code, "%s: %s", op, raw)
			assert.Contains(t, raw, models.ErrAgentRevoked.Error())
		}
		assert.Empty(t, spy.updated, "its membership is not touched")
	})

	t.Run("a project's agent, by its Lead", func(t *testing.T) {
		spy := f.withPendingAgents()
		defer func() { f.a.service.Projects = f.spy }()
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})

		// An agent member goes through its membership, as its Lead.
		code, _, raw := f.setStatus(t, f.alice, f.apolloAgent.ID, "resume")
		require.Equal(t, http.StatusOK, code, raw)
		code, _, raw = f.setStatus(t, f.alice, f.apolloAgent.ID, "suspend")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, []string{
			fmt.Sprintf("%d:%d:%d:%s", f.alice.ID, f.apollo.ID, f.apolloAgent.ID, models.ProjectMemberActive),
			fmt.Sprintf("%d:%d:%d:%s", f.alice.ID, f.apollo.ID, f.apolloAgent.ID, models.ProjectMemberSuspended),
		}, spy.updated)

		// Another user's agent only charged to the project is not shown to
		// its Lead (znqr.69), so not managed either.
		code, _, raw = f.setStatus(t, f.alice, f.bobPinned.ID, "suspend")
		assert.Equal(t, http.StatusNotFound, code, raw)

		// A user's agent that is an agent member of the project: its Lead.
		code, body, raw := f.setStatus(t, f.alice, f.bobMember.ID, "suspend")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, models.AgentStatusSuspended, body.Data.AgentStatus)
		code, _, raw = f.setStatus(t, f.alice, f.bobMember.ID, "resume")
		require.Equal(t, http.StatusOK, code, raw)

		// While its membership counts: a suspended one does, one awaiting
		// approval or removed does not. Its owner still manages it.
		db := f.a.service.DB
		setMembership := func(status string) {
			require.NoError(t, db.Model(&models.ProjectMember{}).Where("app_id = ?", f.bobMember.ID).Update("status", status).Error)
		}
		defer setMembership(models.ProjectMemberActive)
		setMembership(models.ProjectMemberSuspended)
		code, body, raw = f.setStatus(t, f.alice, f.bobMember.ID, "suspend")
		require.Equal(t, http.StatusOK, code, raw)
		assert.True(t, body.Data.CanManage)
		for _, status := range []string{models.ProjectMemberPending, models.ProjectMemberRemoved} {
			setMembership(status)
			for _, op := range []string{"resume", "suspend"} {
				code, _, raw = f.setStatus(t, f.alice, f.bobMember.ID, op)
				assert.Equal(t, http.StatusForbidden, code, "%s, %s: %s", status, op, raw)
			}
			code, body, raw = f.get(t, f.alice, f.bobMember.ID)
			require.Equal(t, http.StatusOK, code, raw)
			assert.False(t, body.Data.CanManage, status)
			assert.Equal(t, models.AgentStatusSuspended, body.Data.AgentStatus, status)
		}
		code, _, raw = f.setStatus(t, f.bob, f.bobMember.ID, "resume")
		require.Equal(t, http.StatusOK, code, raw)
	})

	t.Run("the Lead of another project does not manage a project's agent", func(t *testing.T) {
		db := f.a.service.DB
		row := models.ProjectMember{ProjectID: f.zeus.ID, Kind: models.ProjectMemberKindAgent, Status: models.ProjectMemberActive, AppID: &f.apolloAgent.ID}
		require.NoError(t, db.Create(&row).Error)
		defer db.Unscoped().Delete(&row)
		f.setRoles(t, f.alice, map[uint]string{f.zeus.ID: authz.ProjectLead})
		code, body, raw := f.get(t, f.alice, f.apolloAgent.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.False(t, body.Data.CanManage, "as suspend and resume decide")
		code, _, raw = f.setStatus(t, f.alice, f.apolloAgent.ID, "suspend")
		assert.Equal(t, http.StatusForbidden, code, raw)
	})

	t.Run("a project's agent awaiting approval is left alone", func(t *testing.T) {
		spy := f.withPendingAgents()
		defer func() { f.a.service.Projects = f.spy }()
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		m, err := spy.AddPendingAgentMember(context.Background(), f.alice, f.apollo.ID, projects.AgentMemberInput{Name: "Apollo: waiting"})
		require.NoError(t, err)
		for _, op := range []string{"resume", "suspend"} {
			code, _, raw := f.setStatus(t, f.alice, *m.AppID, op)
			assert.Equal(t, http.StatusConflict, code, raw)
			assert.Contains(t, raw, "awaits an administrator's approval")
		}
		spy.pendingErr = fmt.Errorf("secret detail")
		for _, op := range []string{"resume", "suspend"} {
			code, _, raw := f.setStatus(t, f.alice, f.apolloAgent.ID, op)
			assert.Equal(t, http.StatusInternalServerError, code, "not known to be approved: refused")
			assert.NotContains(t, raw, "secret detail")
		}
		assert.Empty(t, spy.updated, "the membership is never touched")
	})

	t.Run("a Lead of another project manages nothing here", func(t *testing.T) {
		f.withPendingAgents()
		defer func() { f.a.service.Projects = f.spy }()
		f.setRoles(t, f.alice, map[uint]string{f.zeus.ID: authz.ProjectLead})
		code, _, raw := f.setStatus(t, f.alice, f.apolloAgent.ID, "suspend")
		assert.Equal(t, http.StatusForbidden, code, raw)
	})
}

// The projects the register form offers are those the register route
// accepts: a Project Lead in force, whether or not they hold a membership
// row, and active projects only.
func TestMyAgentProjects_TheRegisterRule(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	hermes := &models.Project{Name: "Hermes", BudgetCode: "HER-70", Status: models.ProjectStatusArchived}
	require.NoError(t, db.Create(hermes).Error)
	// Alice holds roles only (stored project roles); her one membership is a
	// member of Apollo, with no row for Zeus.
	f.setRoles(t, f.alice, map[uint]string{
		f.zeus.ID:   authz.ProjectLead,
		f.apollo.ID: authz.ProjectCoordinator,
		hermes.ID:   authz.ProjectLead,
	})
	w := apitest.PerformAuthRequest(f.a.router, "GET", "/common/agent-identity-projects", nil, f.alice.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, fmt.Sprintf(`{"data":[{"id":%d,"name":"Zeus"}]}`, f.zeus.ID), w.Body.String())

	// Each listed project registers; each one left out is refused.
	spy := f.withPendingAgents()
	defer func() { f.a.service.Projects = f.spy }()
	f.a.tokenAuth = issuersOnly{db: db}
	defer func(prev func() bool) { services.EnterpriseBindingsAvailable = prev }(services.EnterpriseBindingsAvailable)
	services.EnterpriseBindingsAvailable = func() bool { return true }
	iss := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(iss).Error)
	code, _, raw := f.register(t, f.alice, idpAgent("Zeus bot", iss.ID, "zeus-client", &f.zeus.ID))
	assert.Equal(t, http.StatusCreated, code, raw)
	assert.Len(t, spy.added, 1)
	code, _, raw = f.register(t, f.alice, idpAgent("Apollo bot", iss.ID, "apollo-client", &f.apollo.ID))
	assert.Equal(t, http.StatusForbidden, code, raw)

	// Without roles: none.
	w = apitest.PerformAuthRequest(f.a.router, "GET", "/common/agent-identity-projects", nil, f.bob.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"data":[]}`, w.Body.String())
}

// An agent waiting for an administrator says so in the list and on its
// page; an approved, suspended or revoked one does not.
func TestMyAgents_AwaitingApproval(t *testing.T) {
	f := newMyAgentsFixture(t)
	code, reg, raw := f.register(t, f.alice, keyAgent("New key agent"))
	require.Equal(t, http.StatusCreated, code, raw)
	assert.True(t, reg.Data.AwaitingApproval)

	awaiting := func() map[uint]bool {
		_, body, _ := f.list(t, f.alice, "")
		out := map[uint]bool{}
		for _, a := range body.Data {
			out[a.ID] = a.AwaitingApproval
		}
		return out
	}
	got := awaiting()
	assert.True(t, got[reg.Data.ID])
	assert.False(t, got[f.aliceAgent.ID], "an approved agent")
	_, detail, _ := f.get(t, f.alice, reg.Data.ID)
	assert.True(t, detail.Data.AwaitingApproval)

	// Suspended, it reads as suspended: it is resumed before it can be
	// approved. Resumed, it awaits approval again.
	for _, verb := range []string{"suspend", "resume"} {
		code, body, raw := f.setStatus(t, f.alice, reg.Data.ID, verb)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, verb == "resume", body.Data.AwaitingApproval, "after %s", verb)
	}

	// An approved agent suspended by its owner is suspended, not awaiting.
	code, body, raw := f.setStatus(t, f.alice, f.aliceAgent.ID, "suspend")
	require.Equal(t, http.StatusOK, code, raw)
	assert.False(t, body.Data.AwaitingApproval)

	// The administrator switches the key on: no longer awaiting.
	require.NoError(t, agentkey.Approve(f.a.service, reg.Data.ID))
	assert.False(t, awaiting()[reg.Data.ID])

	// A revoked agent awaits nothing.
	gone, err := f.a.service.CreateApp("Gone", "", f.alice.ID, nil, nil, nil, nil, nil, nil,
		services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, models.SetAgentStatus(f.a.service.DB, gone.ID, models.AgentStatusRevoked))
	assert.False(t, awaiting()[gone.ID])
}

// No portal route shows an agent's key again once its registration
// returned it: not the tool's Apps list either (znqr.277), which still
// shows a non-agent App's key to its owner.
func TestRegisterMyAgent_KeyNotOnToolApps(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	code, reg, raw := f.register(t, f.alice, keyAgent("Tool agent"))
	require.Equal(t, http.StatusCreated, code, raw)
	tool := &models.Tool{Name: "fetch"}
	require.NoError(t, db.Create(tool).Error)
	for _, id := range []uint{reg.Data.ID, f.aliceApp.ID} {
		require.NoError(t, db.Exec("INSERT INTO app_tools (app_id, tool_id) VALUES (?, ?)", id, tool.ID).Error)
	}
	// An administrator approves the agent: its key works now.
	require.NoError(t, agentkey.Approve(f.a.service, reg.Data.ID))

	w := apitest.PerformAuthRequest(f.a.router, "GET", fmt.Sprintf("/common/tools/%d/user-apps", tool.ID), nil, f.alice.APIKey)
	if w.Code == http.StatusPaymentRequired {
		t.Skip("the tool catalogue is Enterprise: checked in the ENT run")
	}
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Tool agent", "the agent is listed")
	assert.NotContains(t, w.Body.String(), reg.Key.Secret, "the agent's key is not shown again")
	var cred models.Credential
	require.NoError(t, db.First(&cred, f.aliceApp.CredentialID).Error)
	assert.Contains(t, w.Body.String(), cred.Secret, "a non-agent App's key is shown to its owner, as before")
}

// An administrator's suspension holds the agent: the owner
// cannot resume it, whoever suspended it first, and only an administrator's
// reactivate lifts it. The gateway refuses the key throughout.
func TestMyAgents_AdminHold(t *testing.T) {
	type step struct {
		admin bool
		verb  string // portal: suspend, resume; admin: suspend, reactivate
		code  int
		held  bool
		live  bool
	}
	owner := func(verb string, code int, held, live bool) step { return step{false, verb, code, held, live} }
	admin := func(verb string, held, live bool) step { return step{true, verb, http.StatusOK, held, live} }
	for name, steps := range map[string][]step{
		"owner suspends, owner resumes":     {owner("suspend", 200, false, false), owner("resume", 200, false, true)},
		"owner suspends, admin reactivates": {owner("suspend", 200, false, false), admin("reactivate", false, true)},
		"admin suspends, owner resumes":     {admin("suspend", true, false), owner("resume", 409, true, false)},
		"admin suspends, admin reactivates": {admin("suspend", true, false), admin("reactivate", false, true)},
		"admin suspends what the owner suspended": {owner("suspend", 200, false, false), admin("suspend", true, false),
			owner("resume", 409, true, false), admin("reactivate", false, true)},
		"the owner's suspend keeps the hold": {admin("suspend", true, false), owner("suspend", 200, true, false),
			owner("resume", 409, true, false)},
		"a lifted hold leaves nothing": {admin("suspend", true, false), admin("reactivate", false, true),
			owner("suspend", 200, false, false), owner("resume", 200, false, true)},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMyAgentsFixture(t)
			db := f.a.service.DB
			code, reg, raw := f.register(t, f.alice, keyAgent("Held"))
			require.Equal(t, http.StatusCreated, code, raw)
			tool := &models.Tool{Name: "Held tool", Slug: "held-tool"}
			require.NoError(t, db.Create(tool).Error)
			require.NoError(t, db.Model(&models.App{ID: reg.Data.ID}).Association("Tools").Append(tool))
			require.NoError(t, agentkey.Approve(f.a.service, reg.Data.ID))
			cv := proxy.NewCredentialValidator(f.a.service, nil)

			for i, s := range steps {
				at := fmt.Sprintf("step %d: admin %v %s", i, s.admin, s.verb)
				if s.admin {
					status := models.AgentStatusSuspended
					if s.verb == "reactivate" {
						status = models.AgentStatusActive
					}
					w := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(w)
					c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
					c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(reg.Data.ID)}}
					f.a.setAgentStatus(status)(c)
					require.Equal(t, s.code, w.Code, "%s: %s", at, w.Body.String())
				} else {
					code, body, raw := f.setStatus(t, f.alice, reg.Data.ID, s.verb)
					require.Equal(t, s.code, code, "%s: %s", at, raw)
					if s.code == http.StatusConflict {
						assert.Contains(t, raw, "an administrator suspended this agent", at)
					} else {
						assert.Equal(t, s.held, body.Data.SuspendedByAdmin, at)
					}
				}
				w := apitest.PerformAuthRequest(f.a.router, "GET", fmt.Sprintf("/common/agent-identities/%d", reg.Data.ID), nil, f.alice.APIKey)
				var got PortalAgentBody
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got), at)
				assert.Equal(t, s.held, got.Data.SuspendedByAdmin, at)
				ok, _ := cv.CheckAPICredential(reg.Key.Secret, "", "", "", tool.Slug, httptest.NewRequest(http.MethodGet, "/", nil))
				assert.Equal(t, s.live, ok, "%s: the key at the gateway", at)
			}
		})
	}
}

// The key is only in the registration response, so a failed read of the
// agent's details does not lose it.
func TestRegisterMyAgent_KeySurvivesAFailedRead(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	name := "test:bindings-unreadable"
	require.NoError(t, db.Callback().Query().Before("gorm:query").Register(name, func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]models.AppTokenBinding); ok {
			_ = tx.AddError(errors.New("unreadable"))
		}
	}))
	t.Cleanup(func() { _ = db.Callback().Query().Remove(name) })
	w := apitest.PerformAuthRequest(f.a.router, "POST", "/common/agent-identities", keyAgent("Unread"), f.alice.APIKey)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var reg PortalAgentRegisteredBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
	require.NotNil(t, reg.Key)
	assert.NotEmpty(t, reg.Key.Secret)
	assert.Equal(t, "Unread", reg.Data.Name)
	assert.True(t, reg.Data.AwaitingApproval)
	assert.Empty(t, reg.Data.Bindings, "the read did fail")
}

// Suspending names the keys that may still be on, without the reason, which
// can name the Dashboard; resuming names none.
func TestMyAgents_SuspendNamesTheUnconfirmedKeys(t *testing.T) {
	f := newMyAgentsFixture(t)
	f.withPendingAgents()
	f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
	f.a.service.TykMCP = unconfirmedKey{}
	for name, agent := range map[string]*models.App{"the owner's agent": f.aliceAgent, "a project's agent": f.apolloAgent} {
		t.Run(name, func(t *testing.T) {
			code, body, raw := f.setStatus(t, f.alice, agent.ID, "suspend")
			require.Equal(t, http.StatusOK, code, raw)
			assert.Equal(t, []string{"The App's Tyk key …wxyz on Prod may still be on. AI Studio tries again with every sync."}, body.Warnings)
			assert.NotContains(t, raw, "no answer")

			code, _, raw = f.setStatus(t, f.alice, agent.ID, "resume")
			require.Equal(t, http.StatusOK, code, raw)
			assert.NotContains(t, raw, `"warnings"`)
		})
	}
}

// An agent whose pending identity was removed or replaced, and that an
// administrator then switched on, was approved: whatever switches it off later,
// a rejection answers 409 and deletes nothing.
func TestRejectAgent_NeverDeletesOneThatServed(t *testing.T) {
	enterpriseBindings(t)
	f := newMyAgentsFixture(t)
	s, db := f.a.service, f.a.service.DB
	s.Projects = nil // the edition's own: disabling a user ends their memberships
	iss := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	if !tokenauth.IsEnterpriseAvailable() {
		f.a.tokenAuth = issuersOnly{db: db}
	}
	require.NoError(t, db.Create(iss).Error)
	admin := f.administrator(t)

	off := map[string]func(app *models.App) error{
		"key switched off by hand": func(app *models.App) error { return s.DeactivateAppCredential(app.ID) },
		"suspended": func(app *models.App) error {
			_, err := s.SetAgentStatus(app.ID, models.AgentStatusSuspended, admin)
			return err
		},
		"suspended by its owner": func(app *models.App) error {
			_, err := s.SetOwnAgentStatus(app.ID, models.AgentStatusSuspended, app.UserID)
			return err
		},
		"App and key switched off": func(app *models.App) error {
			if _, err := s.SetAppActive(app.ID, false, admin); err != nil {
				return err
			}
			return s.DeactivateAppCredential(app.ID)
		},
		"owner disabled": func(app *models.App) error {
			_, err := s.SetUserDisabled(admin, app.UserID, true)
			return err
		},
	}
	for name, switchOff := range off {
		for _, kind := range []string{"client", "client replaced", "spiffe"} {
			t.Run(name+", "+kind, func(t *testing.T) {
				ident := strings.NewReplacer(" ", "-", ",", "").Replace(name + "-" + kind)
				body := idpAgent(ident, iss.ID, ident, nil)
				if kind == "spiffe" {
					body = spiffeAgent(ident, "spiffe://example.org/"+ident, nil)
				}
				code, reg, raw := f.register(t, f.alice, body)
				require.Equal(t, http.StatusCreated, code, raw)
				id := reg.Data.ID
				require.NoError(t, models.DeleteAppBindings(db, id))
				if kind == "client replaced" {
					require.NoError(t, models.CreateAppBinding(db, &models.AppTokenBinding{AppID: id, Kind: models.AppBindingTokenClient,
						IssuerID: iss.ID, TenantID: "t", ClientID: ident + "-2", ApprovalStatus: models.TokenBindingApproved}))
				}
				_, err := s.SetAppActive(id, true, admin)
				require.NoError(t, err)
				require.NoError(t, agentkey.Approve(s, id))
				before, err := s.GetAppByID(id)
				require.NoError(t, err)
				require.True(t, before.IsActive && before.Credential.Active)

				require.NoError(t, switchOff(before))
				if name == "owner disabled" {
					defer func() {
						_, err := s.SetUserDisabled(admin, before.UserID, false)
						require.NoError(t, err)
					}()
				}
				app, err := s.GetAppByID(id)
				require.NoError(t, err)
				require.False(t, app.Credential.Active)

				w := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(w)
				c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
				c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(id)}}
				f.a.rejectAppTokenBinding(c)
				assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
				after, err := s.GetAppByID(id)
				require.NoError(t, err, "not deleted")
				assert.Equal(t, app.AgentStatus, after.AgentStatus)
				assert.Equal(t, before.CredentialID, after.Credential.ID)
			})
		}
	}
}

// An agent activated between the first steps of its registration and its
// binding awaits approval once the binding is there, and is off until then.
func TestRegisterMyAgent_IdPClientActivatedMeanwhile(t *testing.T) {
	enterpriseBindings(t)
	f := newMyAgentsFixture(t)
	s, db := f.a.service, f.a.service.DB
	if !tokenauth.IsEnterpriseAvailable() {
		f.a.tokenAuth = issuersOnly{db: db}
	}
	iss := &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(iss).Error)
	bus := eventbridge.NewBus()
	s.SystemEvents = services.NewSystemEventEmitter(bus, "test")
	var activated uint
	bus.Subscribe(services.TopicAppUpdated, func(eventbridge.Event) {
		if activated != 0 {
			return
		}
		var app models.App
		require.NoError(t, db.Last(&app).Error)
		require.False(t, app.IsActive)
		activated = app.ID
		_, err := s.SetAppActive(app.ID, true, f.alice.ID)
		require.NoError(t, err)
	})
	code, reg, raw := f.register(t, f.alice, idpAgent("Early", iss.ID, "early-client", nil))
	require.Equal(t, http.StatusCreated, code, raw)
	require.Equal(t, reg.Data.ID, activated)
	flagged, _ := f.flagged(t, activated)
	assert.True(t, flagged)
	app, err := s.GetAppByID(activated)
	require.NoError(t, err)
	assert.False(t, app.IsActive, "off again: its client is pending")
	_, err = s.ApproveTokenBinding(activated, f.alice.ID)
	require.NoError(t, err)
	flagged, _ = f.flagged(t, activated)
	assert.False(t, flagged)
}
