package grpc

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func setBudgetMode(t *testing.T, db *gorm.DB, scope models.BudgetScope, id uint, mode string) {
	t.Helper()
	require.NoError(t, db.Where("scope = ? AND scope_id = ?", scope, id).Delete(&models.BudgetBehaviour{}).Error)
	require.NoError(t, db.Create(&models.BudgetBehaviour{Scope: scope, ScopeID: id, Mode: mode,
		BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}).Error)
}

func limitsOf(s *budget.EdgeSettings) map[budgetScopeID]budget.EdgeBudgetSettings {
	out := map[budgetScopeID]budget.EdgeBudgetSettings{}
	for _, b := range s.Budgets {
		out[budgetScopeID{b.Scope, b.ScopeID}] = b
	}
	return out
}

// What an older edge reads of a sync has no log-only budget; the settings have
// it, with its limit. The blocks of a team stay, and so does an App's own once
// the budget enforces again.
func TestBudgetSyncService_LogOnlyBudgets(t *testing.T) {
	s := newIdentitySyncTest(t)
	require.NoError(t, s.db.AutoMigrate(&models.LLM{}))
	zero, one, project := 0.0, 1.0, uint(7)
	apps := []models.App{{Name: "zero", MonthlyBudget: &zero}, {Name: "member", ManagedByProject: true, ProjectID: &project, MonthlyBudget: &one},
		{Name: "team", MonthlyBudget: &one}, {Name: "mixed", MonthlyBudget: &one}, {Name: "untouched", MonthlyBudget: &zero}}
	for i := range apps {
		require.NoError(t, s.db.Create(&apps[i]).Error)
	}
	member := models.ProjectMember{ProjectID: project, UserID: 1, AppID: &apps[1].ID}
	require.NoError(t, s.db.Create(&member).Error)
	for _, llm := range []models.LLM{{ID: 1, Name: "spent", MonthlyBudget: &one}, {ID: 2, Name: "mixed", MonthlyBudget: &one}, {ID: 3, Name: "untouched", MonthlyBudget: &one}} {
		require.NoError(t, s.db.Create(&llm).Error)
	}
	at := s.now.Add(-time.Hour)
	for _, r := range []models.LLMChatRecord{{AppID: apps[3].ID, LLMID: 2}, {AppID: apps[3].ID, LLMID: 2, Currency: "EUR"}, {AppID: 90, LLMID: 1}, {AppID: 90, LLMID: 3}} {
		r.Cost, r.TimeStamp = 10000, at
		s.add(r)
	}
	s.set(models.IdentityBudgetUser, "5", 1, "")
	s.set(models.IdentityBudgetUser, "6", 1, "")
	trial, err := models.ListIdentityBudgets(s.db)
	require.NoError(t, err)
	require.Len(t, trial, 2)

	refusal := func(scope models.BudgetScope, id uint) error {
		return &budget.Refusal{Budget: string(scope), Scope: scope, ScopeID: id, Err: errors.New("exceeded")}
	}
	s.restart(&fakeEdgeRefuser{refusals: map[uint]error{
		apps[0].ID: refusal(models.BudgetScopeApp, apps[0].ID), apps[1].ID: refusal(models.BudgetScopeProjectMember, member.ID),
		apps[2].ID: refusal(models.BudgetScopeTeam, 4), apps[4].ID: refusal(models.BudgetScopeApp, apps[4].ID),
	}})
	set := func(mode string) {
		for _, a := range []int{0, 2, 3} {
			setBudgetMode(t, s.db, models.BudgetScopeApp, apps[a].ID, mode)
		}
		setBudgetMode(t, s.db, models.BudgetScopeProjectMember, member.ID, mode)
		setBudgetMode(t, s.db, models.BudgetScopeLLM, 1, mode)
		setBudgetMode(t, s.db, models.BudgetScopeLLM, 2, mode)
		setBudgetMode(t, s.db, models.BudgetScopeIdentity, trial[0].ID, mode)
	}
	id := func(i int) uint32 { return uint32(apps[i].ID) }
	limits := map[budgetScopeID]float64{
		{models.BudgetScopeApp, apps[0].ID}: 0, {models.BudgetScopeApp, apps[2].ID}: 1, {models.BudgetScopeApp, apps[3].ID}: 1,
		{models.BudgetScopeProjectMember, member.ID}: 1, {models.BudgetScopeLLM, 1}: 1, {models.BudgetScopeLLM, 2}: 1,
	}

	set(models.BudgetModeLogOnly)
	p, identity := s.sync()
	assert.Equal(t, map[uint32]string{id(2): "exceeded", id(4): "exceeded"}, p.Blocks, "the team's, and that of a budget without a mode")
	assert.Len(t, p.BlockBudgets, 2)
	assert.Equal(t, map[uint32]string{3: "LLM monthly budget exceeded"}, p.LLMBlocks)
	assert.Zero(t, *p.LLMBudgets[1].Limit, "none, for an older edge")
	assert.Equal(t, 1.0, p.LLMBudgets[1].Usage, "the spend still counts")
	assert.Equal(t, 1.0, *p.LLMBudgets[3].Limit)
	assert.NotContains(t, identity, trial[0].Scope+":"+trial[0].Key)
	assert.Contains(t, identity, trial[1].Scope+":"+trial[1].Key)
	require.Len(t, p.LogOnlyIdentityBudgets, 1)
	assert.Equal(t, trial[0].ID, p.LogOnlyIdentityBudgets[0].ID)
	got := limitsOf(p.Settings)
	for k, limit := range limits {
		require.NotNil(t, got[k].Limit, "%v", k)
		assert.Equal(t, limit, *got[k].Limit, "%v", k)
		assert.Equal(t, models.BudgetModeLogOnly, got[k].Mode)
		mixed := k == budgetScopeID{models.BudgetScopeApp, apps[3].ID} || k == budgetScopeID{models.BudgetScopeLLM, 2}
		assert.Equal(t, mixed, got[k].Block != "", "%v: %s", k, got[k].Block)
	}

	set(models.BudgetModeEnforce)
	p, identity = s.sync()
	assert.Len(t, p.Blocks, 5)
	assert.Len(t, p.LLMBlocks, 3)
	assert.Equal(t, 1.0, *p.LLMBudgets[1].Limit)
	assert.Len(t, identity, 2)
	assert.Empty(t, p.LogOnlyIdentityBudgets)
	got = limitsOf(p.Settings)
	for k, limit := range limits {
		require.NotNil(t, got[k].Limit, "%v: an edge whose configuration still says none enforces it", k)
		assert.Equal(t, limit, *got[k].Limit)
		assert.Equal(t, models.BudgetModeEnforce, got[k].Mode)
		assert.Empty(t, got[k].Block)
	}
}

// A sync that cannot work out the blocks of a budget of 0 that enforces again
// still says so in the settings: edges refuse by them.
func TestBudgetSyncService_ZeroBudgetWithoutBlocks(t *testing.T) {
	s := newIdentitySyncTest(t)
	require.NoError(t, s.db.AutoMigrate(&models.LLM{}))
	zero := 0.0
	app := models.App{Name: "zero", MonthlyBudget: &zero}
	require.NoError(t, s.db.Create(&app).Error)
	require.NoError(t, s.db.Create(&models.LLM{ID: 1, Name: "zero", MonthlyBudget: &zero}).Error)
	src := &fakeEdgeRefuser{refusals: map[uint]error{}}
	s.restart(src)
	budgets := []budgetScopeID{{models.BudgetScopeApp, app.ID}, {models.BudgetScopeLLM, 1}}
	set := func(mode string) {
		for _, b := range budgets {
			setBudgetMode(t, s.db, b.scope, b.id, mode)
		}
	}
	set(models.BudgetModeLogOnly)
	p, _ := s.sync()
	assert.Empty(t, p.Blocks)
	assert.Empty(t, p.LLMBlocks)

	src.err = errors.New("db down")
	require.NoError(t, s.db.Callback().Query().Before("gorm:query").Register("test:fail_llm_budgets", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]models.LLM); ok {
			_ = tx.AddError(errors.New("db down"))
		}
	}))
	set(models.BudgetModeEnforce)
	p, _ = s.sync()
	assert.False(t, p.BlocksIncluded)
	assert.False(t, p.LLMIncluded)
	got := limitsOf(p.Settings)
	for _, b := range budgets {
		require.NotNil(t, got[b].Limit, "%v", b)
		assert.Zero(t, *got[b].Limit)
		assert.Equal(t, models.BudgetModeEnforce, got[b].Mode)
	}
}

// The refusal of a project keeps its text and budget when the allocation of the
// App's member, 0, is in log-only mode.
func TestBudgetSyncService_ProjectBlocksLogOnlyMember(t *testing.T) {
	s := newIdentitySyncTest(t)
	zero, project := 0.0, uint(7)
	app := models.App{Name: "member", ManagedByProject: true, ProjectID: &project, Kind: models.AppKindProjectMember, MonthlyBudget: &zero}
	require.NoError(t, s.db.Create(&app).Error)
	member := models.ProjectMember{ProjectID: project, UserID: 1, AppID: &app.ID}
	require.NoError(t, s.db.Create(&member).Error)
	setBudgetMode(t, s.db, models.BudgetScopeProjectMember, member.ID, models.BudgetModeLogOnly)
	s.restart(&fakeEdgeRefuser{refusals: map[uint]error{app.ID: &budget.Refusal{
		Budget: "project monthly budget", Scope: models.BudgetScopeProject, ScopeID: project, Err: errors.New("project monthly budget exceeded"),
	}}})
	p, _ := s.sync()
	assert.Equal(t, map[uint32]string{uint32(app.ID): "project monthly budget exceeded"}, p.Blocks)
	assert.Equal(t, "project monthly budget", p.BlockBudgets[uint32(app.ID)].Budget)
}

// The configuration of edges has a log-only budget as none, but still the
// spend, and its checksum shows that edges need the new one.
func TestSnapshot_LogOnlyBudgets(t *testing.T) {
	server, db := setupTestServer(t, nil)
	ten, project := 10.0, uint(7)
	llm := &models.LLM{Name: "Main", Vendor: models.OPENAI, APIKey: "k", Active: true, MonthlyBudget: &ten}
	require.NoError(t, llm.Create(db))
	apps := []models.App{{Name: "own", IsActive: true, MonthlyBudget: &ten}, {Name: "member", IsActive: true, ManagedByProject: true, ProjectID: &project, MonthlyBudget: &ten},
		{Name: "untouched", IsActive: true, MonthlyBudget: &ten}}
	for i := range apps {
		require.NoError(t, db.Create(&apps[i]).Error)
		require.NoError(t, db.Create(&models.LLMChatRecord{AppID: apps[i].ID, LLMID: llm.ID, Cost: 30000, TimeStamp: time.Now()}).Error)
	}
	members := []models.ProjectMember{{ProjectID: project, UserID: 1, AppID: &apps[1].ID}, {ProjectID: project, UserID: 2, AppID: &apps[1].ID}}
	for i := range members {
		require.NoError(t, db.Create(&members[i]).Error)
	}
	check := func(want float64) (checksum string) {
		t.Helper()
		snap, err := server.checksummedSnapshot("")
		require.NoError(t, err)
		require.Len(t, snap.Llms, 1)
		assert.Equal(t, want, snap.Llms[0].MonthlyBudget)
		byName := map[string]float64{}
		for _, a := range snap.Apps {
			byName[a.Name] = a.MonthlyBudget
			assert.Equal(t, 3.0, a.CurrentPeriodUsage, a.Name)
		}
		assert.Equal(t, map[string]float64{"own": want, "member": want, "untouched": 10}, byName)
		for i, w := range []float64{want, want, 10} {
			app := apps[i]
			require.NoError(t, models.ReadAppBudgetModes(db, &app))
			assert.Equal(t, w, appProto(t, server, &app).MonthlyBudget, "pull on miss: %s", app.Name)
		}
		return snap.Checksum
	}
	set := func(mode string) {
		setBudgetMode(t, db, models.BudgetScopeApp, apps[0].ID, mode)
		setBudgetMode(t, db, models.BudgetScopeProjectMember, members[1].ID, mode)
		setBudgetMode(t, db, models.BudgetScopeLLM, llm.ID, mode)
	}
	before := check(10)
	set(models.BudgetModeLogOnly)
	trial := check(0)
	assert.NotEqual(t, before, trial)
	set(models.BudgetModeEnforce)
	assert.Equal(t, before, check(10))
}

// An edge that asks for one App gets an error if the mode of its budget cannot be
// read, not a budget that may be log-only as a limit.
func TestPullOnMiss_LogOnlyModeUnreadable(t *testing.T) {
	server, db := setupTestServer(t, nil)
	cred := &models.Credential{KeyID: "key", Secret: "secret-of-app", Active: true}
	require.NoError(t, cred.Create(db))
	ten := 10.0
	app := models.App{Name: "own", CredentialID: cred.ID, IsActive: true, MonthlyBudget: &ten}
	require.NoError(t, db.Create(&app).Error)
	setBudgetMode(t, db, models.BudgetScopeApp, app.ID, models.BudgetModeLogOnly)

	pull := map[string]func() (*pb.AppConfig, error){
		"key": func() (*pb.AppConfig, error) {
			r, err := server.ValidateToken(tokenCtx(server, "edge"), &pb.TokenValidationRequest{Token: "secret-of-app", EdgeId: "edge-001", EdgeNamespace: "edge"})
			return r.GetApp(), err
		},
		"token client": func() (*pb.AppConfig, error) {
			r, err := server.readyApp(uint32(app.ID))
			return r.GetApp(), err
		},
	}
	for name, get := range pull {
		got, err := get()
		require.NoError(t, err, name)
		require.NotNil(t, got, name)
		assert.Zero(t, got.MonthlyBudget, name)
	}
	require.NoError(t, db.Migrator().RenameTable("budget_behaviours", "gone"))
	t.Cleanup(func() { _ = db.Migrator().RenameTable("gone", "budget_behaviours") })
	for name, get := range pull {
		got, err := get()
		assert.Equal(t, codes.Internal, status.Code(err), name)
		assert.Nil(t, got, name)
	}
}

// A page of the credential sync reads the modes of all its Apps at once.
func TestCredentialSync_LogOnlyBudgets(t *testing.T) {
	server, db := setupTestServer(t, nil)
	ten, project := 10.0, uint(7)
	want := map[string]float64{}
	add := func(name string, managed bool, mode string) {
		cred := &models.Credential{KeyID: "key-" + name, Secret: "secret-of-" + name, Active: true}
		require.NoError(t, cred.Create(db))
		app := models.App{Name: name, CredentialID: cred.ID, IsActive: true, MonthlyBudget: &ten, ManagedByProject: managed}
		scope := models.BudgetScopeApp
		want[name] = 10
		if managed {
			app.ProjectID = &project
		}
		require.NoError(t, db.Create(&app).Error)
		id := app.ID
		if managed {
			m := models.ProjectMember{ProjectID: project, UserID: app.ID, AppID: &app.ID}
			require.NoError(t, db.Create(&m).Error)
			scope, id = models.BudgetScopeProjectMember, m.ID
		}
		if mode != "" {
			setBudgetMode(t, db, scope, id, mode)
		}
		if mode == models.BudgetModeLogOnly {
			want[name] = 0
		}
	}
	for _, mode := range []string{"", models.BudgetModeEnforce, models.BudgetModeLogOnly} {
		add("own "+mode, false, mode)
		add("member "+mode, true, mode)
	}
	rows, err := server.CredentialSyncRows(context.Background(), 0, 100, nil)
	require.NoError(t, err)
	require.Len(t, rows, len(want))
	for _, r := range rows {
		assert.NotNil(t, r.App.BudgetLogOnly, "read with the page, so not again for %s", r.App.Name)
		assert.Equal(t, want[r.App.Name], server.AppConfig(r.App).MonthlyBudget, r.App.Name)
	}
}

func appProto(t *testing.T, server *ControlServer, app *models.App) *pb.AppConfig {
	t.Helper()
	got, err := server.convertAppToProto(app)
	require.NoError(t, err)
	return got
}

// An App whose budget has a mode that nobody read never gives a limit.
func TestAppBudgetModeNotRead(t *testing.T) {
	server, db := setupTestServer(t, nil)
	ten := 10.0
	app := models.App{Name: "trial", IsActive: true, MonthlyBudget: &ten}
	require.NoError(t, db.Create(&app).Error)
	setBudgetMode(t, db, models.BudgetScopeApp, app.ID, models.BudgetModeLogOnly)

	got, err := server.convertAppToProto(&app)
	assert.ErrorIs(t, err, errAppBudgetMode)
	assert.Nil(t, got)
	assert.Zero(t, appProto(t, server, &models.App{Name: "no budget"}).MonthlyBudget, "nothing to read")

	// The credential sync's form reads it.
	unread := app
	require.NotNil(t, server.AppConfig(&unread))
	assert.Zero(t, server.AppConfig(&unread).MonthlyBudget)
	require.NoError(t, db.Migrator().RenameTable("budget_behaviours", "gone"))
	t.Cleanup(func() { _ = db.Migrator().RenameTable("gone", "budget_behaviours") })
	unread = app
	assert.Nil(t, server.AppConfig(&unread))
}

// An older edge ignores what it does not know of the settings.
func TestEdgeBudgetSettings_LeavesOutWhatIsNotSet(t *testing.T) {
	b, err := json.Marshal(budget.EdgeBudgetSettings{Scope: models.BudgetScopeTeam, ScopeID: 1})
	require.NoError(t, err)
	assert.JSONEq(t, `{"scope":"team","scope_id":1,"action":"","model":""}`, string(b))
}
