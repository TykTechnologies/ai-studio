package services

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Member Apps (midsommar-clean-uise.6): created and changed only by the
// projects service; every other path is refused with managed_by_project.

func memberAppFixture(t *testing.T) (*Service, *models.App, *models.User, *models.LLM) {
	t.Helper()
	svc, db := setupAppTest(t)
	owner := createTestAppUser(t, svc, "member@example.test", "Mia")
	llm := createTestAppLLM(t, svc, "member-llm", 10)
	p := &models.Project{Name: "Apollo", BudgetCode: "APL-6", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	budget := 25.0
	app, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{
		ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: Mia",
		Assets:        []projects.Asset{{Type: models.ProjectAssetLLM, ID: strconv.FormatUint(uint64(llm.ID), 10)}},
		MonthlyBudget: &budget, BudgetPeriod: "weekly",
	})
	require.NoError(t, err)
	return svc, app, owner, llm
}

func TestCreateMemberApp(t *testing.T) {
	svc, app, owner, llm := memberAppFixture(t)
	assert.True(t, app.ManagedByProject)
	require.NotNil(t, app.ProjectID)
	assert.Equal(t, owner.ID, app.UserID)
	assert.Equal(t, "Apollo: Mia", app.Name)
	require.NotNil(t, app.MonthlyBudget)
	assert.Equal(t, 25.0, *app.MonthlyBudget)
	assert.Equal(t, "weekly", app.BudgetPeriod)
	require.Len(t, app.LLMs, 1)
	assert.Equal(t, llm.ID, app.LLMs[0].ID)
	assert.True(t, app.Credential.Active, "approved: the key is on")

	// No limit stays no limit (no default App budget for member Apps).
	p := &models.Project{Name: "Open", BudgetCode: "OPN-6", Status: models.ProjectStatusActive}
	require.NoError(t, svc.DB.Create(p).Error)
	open, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Open: Mia"})
	require.NoError(t, err)
	assert.Nil(t, open.MonthlyBudget)

	// The portal list leaves member Apps out.
	apps, _, _, err := svc.ListAppsByUserID(owner.ID, 10, 1, true, "", models.ExcludeMemberApps)
	require.NoError(t, err)
	assert.Empty(t, apps)
}

// pluginAssetFixture is a person about to join a project that holds an LLM and
// two instances of a plugin resource.
func pluginAssetFixture(t *testing.T) (*Service, projects.MemberAppSpec) {
	t.Helper()
	svc, db := setupAppTest(t)
	owner := createTestAppUser(t, svc, "joiner@example.test", "Mia")
	llm := createTestAppLLM(t, svc, "joined-llm", 10)
	plugin := &models.Plugin{Name: "Servers", Command: "/usr/bin/servers", HookType: models.HookTypeResourceProvider, IsActive: true}
	require.NoError(t, db.Create(plugin).Error)
	require.NoError(t, db.Create(&models.PluginResourceType{PluginID: plugin.ID, Slug: "mcp_servers", Name: "MCP Servers",
		AccessGrantedViaApp: true, IsActive: true}).Error)
	p := &models.Project{Name: "Apollo", BudgetCode: "APL-PR", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	instance := strconv.FormatUint(uint64(plugin.ID), 10) + ":mcp_servers:"
	return svc, projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: Mia", Assets: []projects.Asset{
		{Type: models.ProjectAssetLLM, ID: strconv.FormatUint(uint64(llm.ID), 10)},
		{Type: models.ProjectAssetPluginResource, ID: instance + "one"},
		{Type: models.ProjectAssetPluginResource, ID: instance + "two"},
	}}
}

// A member App gets the project's plugin resources when it is created
// (midsommar-clean-ldfr7); anyone else still cannot change them.
func TestCreateMemberApp_PluginResources(t *testing.T) {
	svc, spec := pluginAssetFixture(t)
	for name, agent := range map[string]*projects.MemberAgent{"user": nil, "agent": {}} {
		t.Run(name, func(t *testing.T) {
			spec.Agent = agent
			app, err := svc.CreateMemberApp(context.Background(), spec)
			require.NoError(t, err)
			assert.True(t, app.Credential.Active)
			held, err := svc.GetAppPluginResources(app.ID)
			require.NoError(t, err)
			require.Len(t, held, 2)
			assert.ElementsMatch(t, []string{"one", "two"}, []string{held[0].InstanceID, held[1].InstanceID})

			for _, opts := range [][]AppOption{nil, {WithSelfService()}, {WithCapabilityActor(1, true)}} {
				assert.ErrorIs(t, svc.SetAppPluginResources(app.ID, held[0].PluginResourceTypeID, []string{"other"}, opts...), projects.ErrManagedByProject)
			}
		})
	}
}

// A member App that cannot be finished leaves nothing behind, whichever write
// fails: no App, no credential and no grant.
func TestCreateMemberApp_FailedLeavesNothing(t *testing.T) {
	for name, on := range map[string]struct{ op, table string }{
		"the App":            {"create", "apps"},
		"an LLM":             {"create", "app_llms"},
		"a plugin resource":  {"create", "app_plugin_resources"},
		"switching on a key": {"update", "credentials"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, spec := pluginAssetFixture(t)
			left := func() map[string]int64 {
				got := map[string]int64{}
				for table, model := range map[string]any{"apps": &models.App{}, "credentials": &models.Credential{}, "app_plugin_resources": &models.AppPluginResource{}} {
					var n int64
					require.NoError(t, svc.DB.Model(model).Count(&n).Error)
					got[table] = n
				}
				var n int64
				require.NoError(t, svc.DB.Table("app_llms").Count(&n).Error)
				got["app_llms"] = n
				return got
			}
			before := left()
			refused, failed := errors.New("refused"), false
			const cb = "test:fail_write"
			fail := func(tx *gorm.DB) {
				if tx.Statement.Table == on.table {
					failed = true
					_ = tx.AddError(refused)
				}
			}
			if on.op == "create" {
				require.NoError(t, svc.DB.Callback().Create().Before("gorm:create").Register(cb, fail))
			} else {
				require.NoError(t, svc.DB.Callback().Update().Before("gorm:update").Register(cb, fail))
			}
			_, err := svc.CreateMemberApp(context.Background(), spec)
			if on.op == "create" {
				require.NoError(t, svc.DB.Callback().Create().Remove(cb))
			} else {
				require.NoError(t, svc.DB.Callback().Update().Remove(cb))
			}
			require.ErrorIs(t, err, refused)
			require.True(t, failed)
			assert.Equal(t, before, left())

			_, err = svc.CreateMemberApp(context.Background(), spec)
			assert.NoError(t, err, "joining again works")
		})
	}
}

// Whoever was told of a member App (system.app.created) is told when its
// clean-up removes it; an App that failed earlier was never announced. A
// clean-up that fails itself is logged with the App's ID, and says whether the
// App is still there.
func TestCreateMemberApp_CleanUpIsToldAndLogged(t *testing.T) {
	type counts struct{ created, deleted, apps int64 }
	for name, tc := range map[string]struct {
		createFails, deleteFails string // tables
		want                     counts
		logged, notLogged        string
	}{
		"not announced yet":             {createFails: "app_llms", want: counts{}},
		"announced":                     {createFails: "app_plugin_resources", want: counts{created: 1, deleted: 1}},
		"the App cannot be deleted":     {createFails: "app_plugin_resources", deleteFails: "apps", want: counts{created: 1, apps: 1}, logged: "could not be removed and is still there", notLogged: "cleaning up after"},
		"a step after the delete fails": {createFails: "app_plugin_resources", deleteFails: "access_tokens", want: counts{created: 1, deleted: 1}, logged: "cleaning up after the removed", notLogged: "still there"},
	} {
		t.Run(name, func(t *testing.T) {
			svc, spec := pluginAssetFixture(t)
			prev := logger.Log.Logger()
			t.Cleanup(func() { logger.Use(prev) })
			logs := &lockedBuffer{}
			logger.Use(zerolog.New(logs).Level(zerolog.ErrorLevel))
			bus := eventbridge.NewBus()
			svc.SystemEvents = NewSystemEventEmitter(bus, "test")
			var created, deleted, appID atomic.Int64
			bus.Subscribe(TopicAppCreated, func(eventbridge.Event) { created.Add(1) })
			bus.Subscribe(TopicAppDeleted, func(eventbridge.Event) { deleted.Add(1) })

			refused, stuck := errors.New("refused"), errors.New("stuck")
			require.NoError(t, svc.DB.Callback().Create().After("gorm:create").Register("test:app_id", func(tx *gorm.DB) {
				if app, ok := tx.Statement.Dest.(*models.App); ok && tx.Statement.Table == "apps" {
					appID.Store(int64(app.ID))
				}
			}))
			require.NoError(t, svc.DB.Callback().Create().Before("gorm:create").Register("test:fail_create", func(tx *gorm.DB) {
				if tx.Statement.Table == tc.createFails {
					_ = tx.AddError(refused)
				}
			}))
			require.NoError(t, svc.DB.Callback().Delete().Before("gorm:delete").Register("test:fail_delete", func(tx *gorm.DB) {
				if tc.deleteFails != "" && tx.Statement.Table == tc.deleteFails {
					_ = tx.AddError(stuck)
				}
			}))
			_, err := svc.CreateMemberApp(context.Background(), spec)
			require.ErrorIs(t, err, refused)

			got := func() counts {
				c := counts{created: created.Load(), deleted: deleted.Load()}
				assert.NoError(t, svc.DB.Model(&models.App{}).Count(&c.apps).Error)
				return c
			}
			assert.Eventually(t, func() bool { return got() == tc.want }, 2*time.Second, 5*time.Millisecond)
			time.Sleep(50 * time.Millisecond) // nothing more is sent
			assert.Equal(t, tc.want, got())
			if tc.deleteFails == "" {
				assert.Empty(t, logs.String())
				return
			}
			require.ErrorIs(t, err, stuck)
			assert.Contains(t, logs.String(), tc.logged)
			assert.NotContains(t, logs.String(), tc.notLogged)
			assert.NotContains(t, err.Error(), tc.notLogged)
			assert.Regexp(t, `member App `+strconv.FormatInt(appID.Load(), 10)+`\b`, logs.String())
		})
	}
}

// A project sign-in rests on the member App. Suspending the member, or rotating
// their key, ends all its sign-ins at once, on the edges too, and a reactivated
// member has the same key and signs in again (d5wx.450).
func TestMemberAppEndsSignIns(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		do      func(*Service, uint) error
		sameKey bool
	}{
		"suspended, then reactivated": {func(svc *Service, appID uint) error {
			if err := svc.SetMemberAppActive(ctx, appID, false, models.CredentialSuspendedMembership); err != nil {
				return err
			}
			return svc.SetMemberAppActive(ctx, appID, true, "")
		}, true},
		"key rotated": {func(svc *Service, appID uint) error {
			_, err := svc.RotateMemberAppKey(ctx, appID)
			return err
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			svc, app, owner, _ := memberAppFixture(t)
			require.NoError(t, models.EnsureSignInClients(svc.DB))
			require.NoError(t, svc.DB.Create(&models.ProjectMember{ProjectID: *app.ProjectID, Kind: models.ProjectMemberKindUser,
				UserID: owner.ID, AppID: &app.ID, Status: models.ProjectMemberActive}).Error)
			tokens := NewOAuthTokenService(svc.DB, time.Hour, time.Hour)
			signIn := func() *IssuedTokens {
				row, code, err := NewAuthCodeService(svc.DB).CreateAuthCode(CreateAuthCodeArgs{
					ClientID: models.SignInClientID(models.AgentTypeClaudeCode), UserID: owner.ID, RedirectURI: "http://127.0.0.1/callback",
					Scope: models.SignInScope, ExpiresIn: time.Minute, CodeChallenge: "c", CodeChallengeMethod: "S256",
					AppID: &app.ID, ProjectID: app.ProjectID,
				})
				require.NoError(t, err)
				issued, err := tokens.RedeemAuthCode(code, row)
				require.NoError(t, err)
				return issued
			}
			signIns := []*IssuedTokens{signIn(), signIn()}
			bus := eventbridge.NewBus()
			events := make(chan eventbridge.Event, 4)
			bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) { events <- ev })
			svc.EventBus = bus

			require.NoError(t, c.do(svc, app.ID))

			select {
			case ev := <-events:
				revoked, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
				require.NoError(t, err)
				require.Len(t, revoked.Hashes, len(signIns), "the edges drop the access tokens")
			case <-time.After(5 * time.Second):
				t.Fatal("no oauth.tokens.revoked event for the edges")
			}
			for _, issued := range signIns {
				_, err := svc.GetValidAccessTokenByToken(issued.AccessToken)
				require.Error(t, err)
				rt, err := tokens.FindRefreshToken(issued.RefreshToken)
				require.NoError(t, err)
				_, err = tokens.Refresh(issued.RefreshToken, rt)
				require.ErrorIs(t, err, ErrRefreshTokenRevoked)
			}
			key, err := svc.GetCredentialByID(app.CredentialID)
			require.NoError(t, err)
			require.True(t, key.Active)
			require.Equal(t, c.sameKey, key.Secret == app.Credential.Secret)
			_, err = svc.GetValidAccessTokenByToken(signIn().AccessToken)
			require.NoError(t, err, "the user can sign in again")
		})
	}
}

func TestMemberAppGuard(t *testing.T) {
	svc, app, owner, llm := memberAppFixture(t)
	other := createTestAppUser(t, svc, "other@example.test", "Olaf")
	tool := createTestAppToolWithPrivacy(t, svc, "member-tool", 5)
	ds := createTestAppDatasource(t, svc, "member-ds", 5)
	llms := []uint{llm.ID}
	b := *app.MonthlyBudget

	refused := func(t *testing.T, err error) {
		t.Helper()
		require.Error(t, err)
		pe, ok := projects.AsError(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, projects.CodeManagedByProject, pe.Code)
	}
	update := func(name string, user uint, llmIDs, toolIDs []uint, budget *float64, opts ...AppOption) error {
		_, err := svc.UpdateApp(app.ID, name, "", user, nil, llmIDs, toolIDs, budget, app.BudgetStartDate, nil, opts...)
		return err
	}
	other100 := 100.0
	refused(t, update("renamed", owner.ID, llms, nil, &b))
	refused(t, update(app.Name, other.ID, llms, nil, &b))
	refused(t, update(app.Name, owner.ID, nil, nil, &b))
	refused(t, update(app.Name, owner.ID, llms, []uint{tool.ID}, &b))
	refused(t, update(app.Name, owner.ID, llms, nil, &other100))
	refused(t, update(app.Name, owner.ID, llms, nil, &b, WithAppBudgetPeriod("daily")))
	refused(t, update(app.Name, owner.ID, llms, nil, &b, WithModelRouters([]uint{1})))
	// The same values with a new description pass.
	_, err := svc.UpdateApp(app.ID, app.Name, "for finance", owner.ID, nil, llms, nil, &b, app.BudgetStartDate, nil)
	require.NoError(t, err)

	refused(t, svc.AddDatasourceToApp(app.ID, ds.ID))
	refused(t, svc.RemoveLLMFromApp(app.ID, llm.ID))
	refused(t, svc.AddLLMToApp(app.ID, llm.ID))
	_, err = svc.AddToolToApp(app.ID, tool.ID)
	refused(t, err)
	refused(t, svc.RemoveToolFromApp(app.ID, tool.ID))
	mcp := &models.MCPServer{Name: "member-mcp"}
	require.NoError(t, svc.DB.Create(mcp).Error)
	_, err = svc.SetAppMCPServers(app.ID, []uint{mcp.ID})
	refused(t, err)
	_, err = svc.SetAppMCPServers(app.ID, nil)
	assert.NoError(t, err, "the same (empty) set is no change")
	refused(t, svc.SetAppPluginResources(app.ID, 1, []string{"inst-1"}))
	refused(t, svc.CheckMemberAppResources(app.ID, &[]uint{mcp.ID}, nil))
	refused(t, svc.DeleteApp(app.ID))
	refused(t, svc.ActivateAppCredential(app.ID))
	refused(t, svc.DeactivateAppCredential(app.ID))
	refused(t, svc.ActivateCredential(app.CredentialID))
	refused(t, svc.DeactivateCredential(app.CredentialID))
	refused(t, svc.DeleteCredential(app.CredentialID))
	_, err = svc.SetAppActive(app.ID, false, 0)
	refused(t, err)
	_, err = svc.SetAppActive(app.ID, true, 0)
	assert.NoError(t, err, "no change is no refusal")

	// The projects service may change it.
	require.NoError(t, svc.SetMemberAppBudget(context.Background(), app.ID, &other100, "daily"))
	reloaded, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, 100.0, *reloaded.MonthlyBudget)
	assert.Equal(t, "daily", reloaded.BudgetPeriod)
	assert.Equal(t, "for finance", reloaded.Description)

	require.NoError(t, svc.SetMemberAppActive(context.Background(), app.ID, false, models.CredentialSuspendedMembership))
	cred, err := svc.GetCredentialByID(reloaded.CredentialID)
	require.NoError(t, err)
	assert.False(t, cred.Active)
	assert.Equal(t, models.CredentialSuspendedMembership, cred.SuspendedReason)
	require.NoError(t, svc.SetMemberAppActive(context.Background(), app.ID, true, ""))
	cred, err = svc.GetCredentialByID(reloaded.CredentialID)
	require.NoError(t, err)
	assert.True(t, cred.Active)
	assert.Empty(t, cred.SuspendedReason)

	rotated, err := svc.RotateMemberAppKey(context.Background(), app.ID)
	require.NoError(t, err)
	assert.NotEqual(t, cred.Secret, rotated.Secret)
	assert.Equal(t, cred.KeyID, rotated.KeyID)

	// Sync replaces the assets.
	require.NoError(t, svc.SyncMemberApp(context.Background(), app.ID, projects.MemberAppSpec{
		ProjectID: *app.ProjectID, OwnerID: owner.ID, Name: "Apollo 2: Mia",
		Assets: []projects.Asset{
			{Type: models.ProjectAssetLLM, ID: strconv.FormatUint(uint64(llm.ID), 10)},
			{Type: models.ProjectAssetTool, ID: strconv.FormatUint(uint64(tool.ID), 10)},
		},
	}))
	reloaded, err = svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, "Apollo 2: Mia", reloaded.Name)
	require.Len(t, reloaded.Tools, 1)
	assert.Nil(t, reloaded.MonthlyBudget)

	// Ordinary Apps are untouched by the guard.
	plain, err := svc.CreateApp("plain", "", owner.ID, nil, llms, nil, nil, nil, nil)
	require.NoError(t, err)
	_, err = svc.UpdateApp(plain.ID, "plain renamed", "", other.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, svc.DeleteApp(plain.ID))
}

// znqr.117: suspending, reactivating and revoking an agent member emit
// system.app.updated, which recomputes the snapshot's agent registry and
// marks edges pending (as SetAgentStatus does for other agent Apps).
func TestAgentMemberStatusEmitsAppUpdated(t *testing.T) {
	svc, db := setupAppTest(t)
	bus := eventbridge.NewBus()
	svc.SetEventBus(bus)
	svc.SystemEvents = NewSystemEventEmitter(bus, "test")
	// The bus calls subscribers on the publisher's goroutine, so every
	// event of a call has been delivered when the call returns: counting
	// starts once the App is created, and the creation's events are not
	// counted.
	var mu sync.Mutex
	var appID uint
	updated := 0
	bus.Subscribe(TopicAppUpdated, func(ev eventbridge.Event) {
		var payload ObjectEventPayload
		_ = json.Unmarshal(ev.Payload, &payload)
		mu.Lock()
		defer mu.Unlock()
		if appID != 0 && payload.ObjectID == appID {
			updated++
		}
	})
	count := func() int {
		mu.Lock()
		defer mu.Unlock()
		return updated
	}

	owner := createTestAppUser(t, svc, "agent-lead@example.test", "Lead")
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-117", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	ctx := context.Background()
	app, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{
		ProjectID: p.ID, OwnerID: owner.ID, Name: "Fleet: bot",
		Agent: &projects.MemberAgent{AgentType: "coding"},
	})
	require.NoError(t, err)
	mu.Lock()
	appID = app.ID
	mu.Unlock()

	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
	assert.Equal(t, 1, count(), "suspend")
	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, true, ""))
	assert.Equal(t, 2, count(), "reactivate")
	require.NoError(t, svc.RevokeMemberAgent(ctx, app.ID))
	assert.Equal(t, 3, count(), "revoke")
}

// Reactivating an agent member emits system.app.approved (its key is
// switched back on) with the App's new agent status, not the suspended
// one it was loaded with.
func TestAgentMemberReactivationEventCarriesActiveStatus(t *testing.T) {
	svc, db := setupAppTest(t)
	bus := eventbridge.NewBus()
	svc.SetEventBus(bus)
	svc.SystemEvents = NewSystemEventEmitter(bus, "test")
	// The bus calls subscribers on the publisher's goroutine, so every
	// event of a call has been delivered when the call returns: recording
	// starts once the App is created, and a creation approval is not
	// recorded. The subscriber only records; the test goroutine asserts.
	var mu sync.Mutex
	var appID uint
	var statuses []string
	var decodeErrs []error
	bus.Subscribe(TopicAppApproved, func(ev eventbridge.Event) {
		var payload struct {
			ObjectID uint `json:"object_id"`
			Object   struct {
				AgentStatus string `json:"agent_status"`
			} `json:"object"`
		}
		err := json.Unmarshal(ev.Payload, &payload)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			decodeErrs = append(decodeErrs, err)
			return
		}
		if appID != 0 && payload.ObjectID == appID {
			statuses = append(statuses, payload.Object.AgentStatus)
		}
	})
	seen := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), statuses...)
	}

	owner := createTestAppUser(t, svc, "agent-lead2@example.test", "Lead")
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-N1", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	ctx := context.Background()
	app, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{
		ProjectID: p.ID, OwnerID: owner.ID, Name: "Fleet: bot",
		Agent: &projects.MemberAgent{AgentType: "coding"},
	})
	require.NoError(t, err)
	mu.Lock()
	appID = app.ID
	mu.Unlock()

	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
	assert.Empty(t, seen(), "no approval on suspend")
	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, true, ""))
	assert.Equal(t, []string{models.AgentStatusActive}, seen(), "one approval on reactivation, with the active status")
	mu.Lock()
	assert.Empty(t, decodeErrs)
	mu.Unlock()
}

// A revoked agent's key keeps its final reason when a suspend reaches it.
func TestRevokedAgentMemberKeepsItsKeyReason(t *testing.T) {
	svc, db := setupAppTest(t)
	owner := createTestAppUser(t, svc, "agent-lead3@example.test", "Lead")
	p := &models.Project{Name: "Fleet", BudgetCode: "FLT-RV", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(p).Error)
	ctx := context.Background()
	app, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{
		ProjectID: p.ID, OwnerID: owner.ID, Name: "Fleet: bot",
		Agent: &projects.MemberAgent{AgentType: "coding"},
	})
	require.NoError(t, err)

	require.NoError(t, svc.RevokeMemberAgent(ctx, app.ID))
	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
	got, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusRevoked, got.AgentStatus)
	assert.False(t, got.Credential.Active)
	assert.Equal(t, models.CredentialSuspendedMembershipRemoved, got.Credential.SuspendedReason)
}

// agentMemberApp is an agent member's App in a new project.
func agentMemberApp(t *testing.T, svc *Service, email, code string) *models.App {
	t.Helper()
	owner := createTestAppUser(t, svc, email, "Lead")
	p := &models.Project{Name: "Fleet " + code, BudgetCode: code, Status: models.ProjectStatusActive}
	require.NoError(t, svc.DB.Create(p).Error)
	app, err := svc.CreateMemberApp(context.Background(), projects.MemberAppSpec{
		ProjectID: p.ID, OwnerID: owner.ID, Name: "Fleet: bot",
		Agent: &projects.MemberAgent{AgentType: "coding", MinAssurance: "attested"},
	})
	require.NoError(t, err)
	return app
}

// A member agent's type and minimum assurance are the project's: an App
// update outside the projects service cannot change them.
func TestMemberAgentFieldsAreTheProjects(t *testing.T) {
	svc, _ := setupAppTest(t)
	app := agentMemberApp(t, svc, "agent-lead4@example.test", "FLT-AF")
	app, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	update := func(spec AgentSpec) error {
		_, err := svc.UpdateApp(app.ID, app.Name, "described", app.UserID, nil, nil, nil, app.MonthlyBudget, app.BudgetStartDate, nil, WithAgent(spec))
		return err
	}
	none, other := "", "support"
	assert.ErrorIs(t, update(AgentSpec{MinAssurance: &none}), projects.ErrManagedByProject)
	assert.ErrorIs(t, update(AgentSpec{AgentType: &other}), projects.ErrManagedByProject)
	same, sameType := app.MinAssurance, app.AgentType
	assert.NoError(t, update(AgentSpec{MinAssurance: &same, AgentType: &sameType}), "unchanged values pass")

	got, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, "attested", got.MinAssurance)
	assert.Equal(t, "coding", got.AgentType)
}

// A reactivation whose key switch fails leaves the agent suspended (fail
// closed: edges resolve an agent's bindings by its status).
func TestAgentMemberReactivationFailureStaysSuspended(t *testing.T) {
	svc, db := setupAppTest(t)
	app := agentMemberApp(t, svc, "agent-lead5@example.test", "FLT-RF")
	ctx := context.Background()
	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))

	boom := errors.New("credential write refused")
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:refuse_credentials", func(tx *gorm.DB) {
		if tx.Statement.Table == "credentials" {
			_ = tx.AddError(boom)
		}
	}))
	err := svc.SetMemberAppActive(ctx, app.ID, true, "")
	require.NoError(t, db.Callback().Update().Remove("test:refuse_credentials"))
	require.ErrorIs(t, err, boom)

	got, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusSuspended, got.AgentStatus, "not active while its key is off")
	assert.False(t, got.Credential.Active)

	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, true, ""), "a retry succeeds")
	got, err = svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusActive, got.AgentStatus)
	assert.True(t, got.Credential.Active)
}

// TestAgentMemberReactivationStatusFailureSwitchesKeyOff: the key is
// switched on first; if the agent status write then fails, the key goes
// back off with its reason, so a suspended agent never has a live key.
func TestAgentMemberReactivationStatusFailureSwitchesKeyOff(t *testing.T) {
	svc, db := setupAppTest(t)
	app := agentMemberApp(t, svc, "agent-lead6@example.test", "FLT-SF")
	ctx := context.Background()
	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))

	boom := errors.New("agent status write refused")
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:refuse_agent_status", func(tx *gorm.DB) {
		if m, ok := tx.Statement.Dest.(map[string]interface{}); ok && tx.Statement.Table == "apps" {
			if st, ok := m["agent_status"]; ok && st == models.AgentStatusActive {
				_ = tx.AddError(boom)
			}
		}
	}))
	err := svc.SetMemberAppActive(ctx, app.ID, true, "")
	require.NoError(t, db.Callback().Update().Remove("test:refuse_agent_status"))
	require.ErrorIs(t, err, boom)

	got, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusSuspended, got.AgentStatus)
	assert.False(t, got.Credential.Active, "the key is switched back off")
	assert.Equal(t, models.CredentialSuspendedMembership, got.Credential.SuspendedReason, "with its reason")

	require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, true, ""), "a retry succeeds")
	got, err = svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusActive, got.AgentStatus)
	assert.True(t, got.Credential.Active)
}

// A member App's key is off for as long as the member's account is:
// disabling or deleting the account switches it off, and nothing switches it
// on again before the account is enabled, whatever the membership says.
func TestMemberKeyStaysOffWithTheAccount(t *testing.T) {
	keyOn := func(t *testing.T, svc *Service, appID uint) bool {
		t.Helper()
		app, err := svc.GetAppByID(appID)
		require.NoError(t, err)
		return app.Credential.Active
	}
	ctx := context.Background()

	t.Run("disabled", func(t *testing.T) {
		svc, app, owner, _ := memberAppFixture(t)
		_, err := svc.SetUserDisabled(owner.ID+1000, owner.ID, true)
		require.NoError(t, err)
		require.False(t, keyOn(t, svc, app.ID))

		err = svc.SetMemberAppActive(ctx, app.ID, true, "")
		require.ErrorIs(t, err, projects.ErrConflict)
		assert.ErrorContains(t, err, "the account of Mia (user "+strconv.FormatUint(uint64(owner.ID), 10)+") is disabled")
		assert.ErrorContains(t, err, "remove them from the project or enable the account")
		assert.False(t, keyOn(t, svc, app.ID))
		var made atomic.Int32
		const inserts = "test:apps_inserted"
		require.NoError(t, svc.DB.Callback().Create().Before("gorm:create").Register(inserts, func(tx *gorm.DB) {
			if tx.Statement.Table == "apps" {
				made.Add(1)
			}
		}))
		_, err = svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: *app.ProjectID, OwnerID: owner.ID, Name: "Late"})
		require.NoError(t, svc.DB.Callback().Create().Remove(inserts))
		require.ErrorIs(t, err, projects.ErrConflict, "an accept that overlaps the disabling")
		assert.Zero(t, made.Load(), "refused before an App exists")

		_, err = svc.SetUserDisabled(owner.ID+1000, owner.ID, false)
		require.NoError(t, err)
		assert.False(t, keyOn(t, svc, app.ID), "enabling the account does not switch the key on by itself")
		require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, true, ""))
		assert.True(t, keyOn(t, svc, app.ID))
	})

	t.Run("deleted", func(t *testing.T) {
		svc, app, owner, _ := memberAppFixture(t)
		require.NoError(t, svc.DeleteUser(owner))
		require.False(t, keyOn(t, svc, app.ID))
		err := svc.SetMemberAppActive(ctx, app.ID, true, "")
		require.ErrorIs(t, err, projects.ErrConflict)
		assert.ErrorContains(t, err, "is deleted")
		assert.ErrorContains(t, err, "remove them from the project")
		assert.False(t, keyOn(t, svc, app.ID))
	})

	t.Run("disabled while the key is switched on", func(t *testing.T) {
		svc, app, owner, _ := memberAppFixture(t)
		require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
		// The account goes off between the check and the key switch.
		var once sync.Once
		const name = "test:disable_first"
		require.NoError(t, svc.DB.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table != "credentials" {
				return
			}
			once.Do(func() {
				assert.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE users SET disabled = ? WHERE id = ?", true, owner.ID).Error)
			})
		}))
		err := svc.SetMemberAppActive(ctx, app.ID, true, "")
		require.NoError(t, svc.DB.Callback().Update().Remove(name))
		require.ErrorIs(t, err, projects.ErrConflict)
		assert.False(t, keyOn(t, svc, app.ID))
		got, err := svc.GetAppByID(app.ID)
		require.NoError(t, err)
		assert.Equal(t, models.CredentialSuspendedMembership, got.Credential.SuspendedReason, "with the reason it had")
	})
	t.Run("disabled while the App is created", func(t *testing.T) {
		svc, app, owner, _ := memberAppFixture(t)
		var once sync.Once
		const name = "test:disable_during_create"
		require.NoError(t, svc.DB.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement.Table != "apps" {
				return
			}
			once.Do(func() {
				assert.NoError(t, tx.Session(&gorm.Session{NewDB: true}).Exec("UPDATE users SET disabled = ? WHERE id = ?", true, owner.ID).Error)
			})
		}))
		_, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: *app.ProjectID, OwnerID: owner.ID, Name: "Overlap"})
		require.NoError(t, svc.DB.Callback().Create().Remove(name))
		require.ErrorIs(t, err, projects.ErrConflict)
		var n int64
		require.NoError(t, svc.DB.Model(&models.App{}).Where("name = ?", "Overlap").Count(&n).Error)
		assert.Zero(t, n, "the App is removed again")
	})
	t.Run("an agent's key does not follow its owner's account", func(t *testing.T) {
		svc, _ := setupAppTest(t)
		app := agentMemberApp(t, svc, "agent-lead9@example.test", "FLT-9")
		require.NoError(t, svc.DB.Model(&models.User{}).Where("id = ?", app.UserID).UpdateColumn("disabled", true).Error)
		require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
		require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, true, ""))
		assert.True(t, keyOn(t, svc, app.ID))
	})
}

// A member App created while its owner's account is being disabled or
// deleted: the new App may come after that has listed the user's Apps, so
// the last check waits for the outcome.
func TestMemberKeyWaitsForTheAccountChange_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 10)
	svc := NewService(db)
	ctx := context.Background()
	for name, end := range map[string]func(*models.User) error{
		"disabled": func(u *models.User) error { _, err := svc.SetUserDisabled(u.ID+1000, u.ID, true); return err },
		"deleted":  svc.DeleteUser,
	} {
		t.Run(name, func(t *testing.T) {
			owner := createTestAppUser(t, svc, name+"@example.test", "Mia")
			p := &models.Project{Name: "Apollo " + name, BudgetCode: "APL-" + name, Status: models.ProjectStatusActive}
			require.NoError(t, db.Create(p).Error)

			created := make(chan error, 1)
			var listed atomic.Bool // not sync.Once: the member App lists Apps too
			const hook = "test:apps_listed"
			require.NoError(t, db.Callback().Query().After("gorm:query").Register(hook, func(tx *gorm.DB) {
				if tx.Statement.Table != "apps" || !listed.CompareAndSwap(false, true) {
					return
				}
				go func() {
					_, err := svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: Mia"})
					created <- err
				}()
				select {
				case err := <-created:
					t.Errorf("the member App did not wait for the account: %v", err)
					created <- err
				case <-time.After(2 * time.Second):
				}
			}))
			require.NoError(t, end(owner))
			var err error
			select {
			case err = <-created:
			case <-time.After(30 * time.Second):
				t.Fatal("the member App still waits after the account's change")
			}
			// Only now: the member App's queries read the callbacks.
			require.NoError(t, db.Callback().Query().Remove(hook))
			require.ErrorIs(t, err, projects.ErrConflict)
			assert.ErrorContains(t, err, "is "+name)
			var on int64
			require.NoError(t, db.Table("credentials").
				Joins("JOIN apps ON apps.credential_id = credentials.id").
				Where("apps.user_id = ? AND credentials.active", owner.ID).Count(&on).Error)
			assert.Zero(t, on)
		})
	}
}

// An administrator's suspension of an agent member holds it: only a change
// made as an administrator, for that status, resumes it. What follows from
// something else (the project archived, a change undone) neither places nor
// lifts a hold, and a removal revokes a held agent.
func TestAgentMemberAdminHold_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, testAgentMemberAdminHold)
}

func testAgentMemberAdminHold(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
	const membership = models.CredentialSuspendedMembership
	bg := context.Background()
	asAdmin := func(status string) context.Context { return WithAgentStatusByAdmin(bg, status) }
	suspend, resume := asAdmin(models.AgentStatusSuspended), asAdmin(models.AgentStatusActive)
	on := agentKeyState{Status: models.AgentStatusActive, Active: true}
	off := agentKeyState{Status: models.AgentStatusSuspended, Reason: membership}
	held := agentKeyState{Status: models.AgentStatusSuspended, Held: true, Reason: membership}

	svc := NewService(db)
	app := agentMemberApp(t, svc, "agent-lead10@example.test", "FLT-10")
	set := func(ctx context.Context, active bool, want error, state agentKeyState) {
		t.Helper()
		err := svc.SetMemberAppActive(ctx, app.ID, active, membership)
		if want == nil {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, want)
		}
		require.Equal(t, state, readAgentKeyState(t, svc, app.ID))
	}

	// The Lead's suspension: the Lead resumes, and so does an administrator.
	set(bg, false, nil, off)
	set(bg, true, nil, on)
	set(bg, false, nil, off)
	set(resume, true, nil, on)

	// The administrator's: only the administrator resumes.
	set(suspend, false, nil, held)
	set(bg, true, ErrAgentAdminHold, held)
	set(suspend, true, ErrAgentAdminHold, held)
	set(bg, false, nil, held)
	set(resume, true, nil, on)

	// Switching the key off again in an administrator's resume is no hold.
	set(resume, false, nil, off)

	// Suspended already: held from then on.
	require.NoError(t, svc.HoldAgentMember(bg, app.ID))
	require.Equal(t, held, readAgentKeyState(t, svc, app.ID))
	require.NoError(t, svc.HoldAgentMember(bg, app.ID), "again")
	set(bg, true, ErrAgentAdminHold, held)
	set(resume, true, nil, on)
	require.ErrorIs(t, svc.HoldAgentMember(bg, app.ID), projects.ErrConflict)
	require.Equal(t, on, readAgentKeyState(t, svc, app.ID))

	set(suspend, false, nil, held)
	require.NoError(t, svc.RevokeMemberAgent(bg, app.ID))
	revoked := agentKeyState{Status: models.AgentStatusRevoked, Reason: models.CredentialSuspendedMembershipRemoved}
	assert.Equal(t, revoked, readAgentKeyState(t, svc, app.ID))
	stored, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.NotContains(t, stored.Metadata, AppGovernanceFlagsKey)
	set(resume, true, models.ErrAgentRevoked, revoked)
	require.ErrorIs(t, svc.HoldAgentMember(bg, app.ID), projects.ErrConflict)
}

// The Lead resumes a suspended agent while an administrator suspends it:
// whichever comes first, the agent ends suspended and held.
func TestAgentMemberAdminHold_Concurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		svc := NewService(db)
		app := agentMemberApp(t, svc, "agent-lead11@example.test", "FLT-11")
		ctx := context.Background()
		for round := range 20 {
			require.NoError(t, svc.SetMemberAppActive(WithAgentStatusByAdmin(ctx, models.AgentStatusActive), app.ID, true, ""))
			require.NoError(t, svc.SetMemberAppActive(ctx, app.ID, false, models.CredentialSuspendedMembership))
			start, resumed, suspended := make(chan struct{}), make(chan error, 1), make(chan error, 1)
			go func() {
				<-start
				resumed <- svc.SetMemberAppActive(ctx, app.ID, true, "")
			}()
			go func() {
				<-start
				suspended <- svc.SetMemberAppActive(WithAgentStatusByAdmin(ctx, models.AgentStatusSuspended), app.ID, false, models.CredentialSuspendedMembership)
			}()
			close(start)
			if err := <-resumed; err != nil {
				require.ErrorIs(t, err, ErrAgentAdminHold, "round %d", round)
			}
			require.NoError(t, <-suspended, "round %d", round)
			require.Equal(t, agentKeyState{Status: models.AgentStatusSuspended, Held: true, Reason: models.CredentialSuspendedMembership},
				readAgentKeyState(t, svc, app.ID), "round %d", round)
		}
	})
}
