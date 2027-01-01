package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var allBudgetScopes = []models.BudgetScope{
	models.BudgetScopeApp, models.BudgetScopeLLM, models.BudgetScopeTeam,
	models.BudgetScopeProject, models.BudgetScopeProjectMember, models.BudgetScopeIdentity,
}

func TestUpdateBudgetBehaviour_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s, ctx := NewService(db), context.Background()
		for _, scope := range allBudgetScopes {
			b, err := s.GetBudgetBehaviour(ctx, scope, 7)
			require.NoError(t, err)
			assert.Zero(t, b, "a budget without settings")

			b, err = s.UpdateBudgetBehaviour(ctx, scope, 7, func(b *models.BudgetBehaviour) { b.Thresholds = []int{90, 50} })
			require.NoError(t, err)
			assert.Equal(t, []int{50, 90}, b.Thresholds)
			assert.Equal(t, models.BudgetActionBlock, b.Action)

			// A change keeps what it does not set, and stays on its budget.
			limit := 20.0
			_, err = s.UpdateBudgetBehaviour(ctx, scope, 7, func(b *models.BudgetBehaviour) {
				b.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &limit}
				b.ID, b.Scope, b.ScopeID = 999, models.BudgetScopeApp, 1000
			})
			require.NoError(t, err)
			b, err = s.UpdateBudgetBehaviour(ctx, scope, 7, func(b *models.BudgetBehaviour) { b.Thresholds = nil })
			require.NoError(t, err)
			stored, err := s.GetBudgetBehaviour(ctx, scope, 7)
			require.NoError(t, err)
			assert.Equal(t, b.ID, stored.ID)
			assert.Empty(t, stored.Thresholds)
			assert.Equal(t, models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &limit}, stored.BudgetExhaustion)
		}
		var n int64
		require.NoError(t, db.Model(&models.BudgetBehaviour{}).Count(&n).Error)
		assert.EqualValues(t, len(allBudgetScopes), n)
	})
}

func TestUpdateBudgetBehaviour_RefusesInvalid(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, ctx := NewService(db), context.Background()
	limit := func(f float64) func(*models.BudgetBehaviour) {
		return func(b *models.BudgetBehaviour) {
			b.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &f}
		}
	}
	thresholds := func(ts ...int) func(*models.BudgetBehaviour) {
		return func(b *models.BudgetBehaviour) { b.Thresholds = ts }
	}
	mode := func(m string) func(*models.BudgetBehaviour) { return func(b *models.BudgetBehaviour) { b.Mode = m } }
	app, team, project := models.BudgetScopeApp, models.BudgetScopeTeam, models.BudgetScopeProject
	cases := map[string]struct {
		scope  models.BudgetScope
		change func(*models.BudgetBehaviour)
		want   string
	}{
		"threshold 0":        {app, thresholds(0, 50), "alert threshold 0 must be a whole percentage from 1 to 100"},
		"threshold negative": {app, thresholds(-5), "alert threshold -5 must be"},
		"threshold over 100": {app, thresholds(50, 101), "alert threshold 101 must be"},
		"duplicate":          {app, thresholds(50, 90, 50), "alert threshold 50 is there twice"},
		"too many":           {app, thresholds(1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11), "11 alert thresholds, at most 10"},
		"mode":               {app, mode("off"), `mode "off" must be`},
		"mode of a team":     {team, mode(models.BudgetModeLogOnly), models.ErrBudgetModeScope.Error()},
		"mode of a project":  {project, mode(models.BudgetModeEnforce), models.ErrBudgetModeScope.Error()},
		"action":             {app, func(b *models.BudgetBehaviour) { b.Action = "compact" }, `action "compact" must be`},
		"no action":          {app, func(b *models.BudgetBehaviour) { b.Action = "" }, `action "" must be`},
		"hard limit 0":       {app, limit(0), "a hard limit above 0"},
		"hard limit below 0": {app, limit(-1), "a hard limit above 0"},
		"hard limit NaN":     {app, limit(math.NaN()), "a hard limit above 0"},
		"hard limit +Inf":    {app, limit(math.Inf(1)), "a hard limit above 0"},
		"hard limit -Inf":    {app, limit(math.Inf(-1)), "a hard limit above 0"},
		"no hard limit": {app, func(b *models.BudgetBehaviour) {
			b.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small"}
		}, "a hard limit above 0"},
		"no model": {app, func(b *models.BudgetBehaviour) {
			five := 5.0
			b.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: " ", HardLimit: &five}
		}, "needs the model to use instead"},
		"scope": {"chat", thresholds(50), `unknown kind of budget "chat"`},
	}
	refused := func(name, when string, id uint) {
		tc := cases[name]
		_, err := s.UpdateBudgetBehaviour(ctx, tc.scope, id, tc.change)
		require.ErrorIs(t, err, ErrInvalidBudgetBehaviour, "%s, %s", name, when)
		assert.Contains(t, err.Error(), tc.want, "%s, %s", name, when)
	}
	for name := range cases {
		refused(name, "first settings", 1)
	}
	var n int64
	require.NoError(t, db.Model(&models.BudgetBehaviour{}).Count(&n).Error)
	assert.Zero(t, n, "a refused change stores nothing")

	for _, scope := range []models.BudgetScope{app, team, project} {
		_, err := s.UpdateBudgetBehaviour(ctx, scope, 2, thresholds(50))
		require.NoError(t, err)
	}
	for name, tc := range cases {
		refused(name, "update", 2)
		if tc.scope != "chat" {
			b, err := s.GetBudgetBehaviour(ctx, tc.scope, 2)
			require.NoError(t, err)
			assert.Equal(t, []int{50}, b.Thresholds, name)
			assert.Empty(t, b.Mode, name)
		}
	}
	_, err := s.UpdateBudgetBehaviour(ctx, app, 0, thresholds(50))
	assert.ErrorIs(t, err, ErrInvalidBudgetBehaviour)
}

// The budget services get the settings from a cache, which a change clears.
func TestBudgetBehaviour_Cached(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, ctx := NewService(db), context.Background()
	thresholds := func(id uint) []int {
		b, err := s.BudgetBehaviour(models.BudgetScopeApp, id)
		require.NoError(t, err)
		return budget.AlertThresholds(b)
	}
	set := func(id uint, ts ...int) {
		_, err := s.UpdateBudgetBehaviour(ctx, models.BudgetScopeApp, id, func(b *models.BudgetBehaviour) { b.Thresholds = ts })
		require.NoError(t, err)
	}
	assert.Equal(t, []int{80, 100}, thresholds(1))
	set(1, 90, 50)
	assert.Equal(t, []int{50, 90}, thresholds(1))
	assert.Equal(t, []int{80, 100}, thresholds(2))
	b, err := s.BudgetBehaviour(models.BudgetScopeLLM, 1)
	require.NoError(t, err)
	assert.Zero(t, b, "another budget with the same id")

	// Changed by another replica.
	require.NoError(t, db.Save(&models.BudgetBehaviour{ID: 1, Scope: models.BudgetScopeApp, ScopeID: 1, Thresholds: []int{25}}).Error)
	assert.Equal(t, []int{50, 90}, thresholds(1))
	s.ClearBudgetBehaviours()
	assert.Equal(t, []int{25}, thresholds(1))

	// Without the database the last ones stay; a new process has none.
	require.NoError(t, db.Migrator().DropTable(&models.BudgetBehaviour{}))
	s.ClearBudgetBehaviours()
	assert.Equal(t, []int{25}, thresholds(1))
	_, err = NewService(db).BudgetBehaviour(models.BudgetScopeApp, 1)
	assert.Error(t, err)
}

// A slow load holds up no budget check, and what it read before a change is not
// kept after it.
func TestBudgetBehaviour_SlowLoad(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s := NewService(db)
	row := models.BudgetBehaviour{Scope: models.BudgetScopeApp, ScopeID: 1, Thresholds: []int{25}}
	require.NoError(t, db.Create(&row).Error)
	read := func() []int {
		b, err := s.BudgetBehaviour(models.BudgetScopeApp, 1)
		assert.NoError(t, err)
		return b.Thresholds
	}
	assert.Equal(t, []int{25}, read())

	var slow atomic.Bool
	loaded, finish := make(chan struct{}), make(chan struct{})
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:slow", func(*gorm.DB) {
		if slow.CompareAndSwap(true, false) {
			close(loaded)
			<-finish
		}
	}))
	slow.Store(true)
	s.ClearBudgetBehaviours()
	first := make(chan []int, 1)
	go func() { first <- read() }()
	<-loaded
	others := make(chan []int, 1)
	go func() { others <- read() }()
	select {
	case got := <-others:
		assert.Equal(t, []int{25}, got)
	case <-time.After(5 * time.Second):
		t.Error("waits for the load")
	}

	row.Thresholds = []int{60}
	require.NoError(t, db.Save(&row).Error)
	s.ClearBudgetBehaviours()
	close(finish)
	assert.Equal(t, []int{25}, <-first)
	assert.Equal(t, []int{60}, read())
}

// Before the settings are first read, one load runs for all who ask. If it
// fails, they all get its error, and for a while no other load runs.
func TestBudgetBehaviour_OneFirstLoad(t *testing.T) {
	for name, fails := range map[string]bool{"read": false, "database down": true} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.OpenSQLite(t)
			s := NewService(db)
			require.NoError(t, db.Create(&models.BudgetBehaviour{Scope: models.BudgetScopeApp, ScopeID: 1, Thresholds: []int{25}}).Error)
			var loads atomic.Int64
			started, finish := make(chan struct{}), make(chan struct{})
			require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:first", func(tx *gorm.DB) {
				if loads.Add(1) == 1 {
					close(started)
				}
				<-finish
				if fails {
					_ = tx.AddError(errors.New("database is down"))
				}
			}))
			read := func() error {
				b, err := s.BudgetBehaviour(models.BudgetScopeApp, 1)
				if err == nil && !slices.Equal(b.Thresholds, []int{25}) {
					err = fmt.Errorf("thresholds %v", b.Thresholds)
				}
				return err
			}
			const callers = 20
			results := make(chan error, callers)
			for range callers {
				go func() { results <- read() }()
			}
			<-started
			time.Sleep(50 * time.Millisecond) // the others ask while it runs
			assert.Empty(t, results, "none goes on without the settings")
			close(finish)
			for range callers {
				err := <-results
				if fails {
					assert.ErrorContains(t, err, "database is down")
				} else {
					assert.NoError(t, err)
				}
			}
			assert.EqualValues(t, 1, loads.Load())
			if !fails {
				return
			}
			fails = false // the database is back
			assert.Error(t, read(), "no load yet")
			assert.EqualValues(t, 1, loads.Load())
			s.behaviours.failedAt = time.Now().Add(-budgetBehaviourRetry)
			assert.NoError(t, read())
		})
	}
}

// Having no settings is known too, and does not outlast the first ones: they
// apply at once where they are set, and within budgetBehaviourTTL on a replica
// that is not told (pkg/studio tests one that is).
func TestBudgetBehaviour_FirstSettingsAfterNone_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		here, other := NewService(db), NewService(db)
		thresholds := func(s *Service) []int {
			b, err := s.BudgetBehaviour(models.BudgetScopeApp, 1)
			require.NoError(t, err)
			return b.Thresholds
		}
		assert.Empty(t, thresholds(here))
		assert.Empty(t, thresholds(other))
		_, err := here.UpdateBudgetBehaviour(context.Background(), models.BudgetScopeApp, 1, func(b *models.BudgetBehaviour) { b.Thresholds = []int{50} })
		require.NoError(t, err)
		assert.Equal(t, []int{50}, thresholds(here))
		assert.Empty(t, thresholds(other), "cached")
		other.behaviours.loadedAt = other.behaviours.loadedAt.Add(-budgetBehaviourTTL)
		assert.Equal(t, []int{50}, thresholds(other))
	})
}

// budgetWithBehaviour is a budget service that applies settings.
type budgetWithBehaviour struct {
	budget.Service
	source budget.BehaviourSource
}

func (b *budgetWithBehaviour) SetBehaviourSource(s budget.BehaviourSource) { b.source = s }

func TestInitBudgets_BehaviourAware(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	if !budget.IsEnterpriseAvailable() {
		s := NewService(db)
		for _, scope := range allBudgetScopes {
			assert.False(t, s.AppliesBudgetBehaviour(scope), scope)
		}
		b := &budgetWithBehaviour{Service: s.Budget}
		budget.RegisterEnterpriseFactory(func(*gorm.DB, budget.NotificationService) budget.Service { return b })
		t.Cleanup(func() { budget.RegisterEnterpriseFactory(nil) })
		s.InitBudgets(nil)
		assert.Same(t, s, b.source)
		assert.True(t, s.AppliesBudgetBehaviour(models.BudgetScopeApp))
		assert.False(t, s.AppliesBudgetBehaviour(models.BudgetScopeTeam), "has a service of its own")
		assert.True(t, s.AppliesBudgetBehaviour(models.BudgetScopeIdentity))
	}
}

func TestBudgetRefusal(t *testing.T) {
	inner := assert.AnError
	r := &budget.Refusal{Budget: "App weekly budget", Scope: models.BudgetScopeApp, ScopeID: 3, ResetsAt: time.Now(), Err: inner}
	assert.Equal(t, inner.Error(), r.Error(), "the text of a refusal does not change")
	assert.ErrorIs(t, r, inner)
}

// Changes at the same time, also the first ones, do not undo each other.
func TestUpdateBudgetBehaviour_Concurrent_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 8)
	s, ctx := NewService(db), context.Background()
	limit := 5.0
	changes := []func(*models.BudgetBehaviour){
		func(b *models.BudgetBehaviour) { b.Thresholds = []int{50} },
		func(b *models.BudgetBehaviour) { b.Mode = models.BudgetModeLogOnly },
		func(b *models.BudgetBehaviour) {
			b.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &limit}
		},
	}
	for id := uint(1); id <= 10; id++ {
		for _, err := range pgtest.Concurrently(len(changes), func(i int) error {
			_, err := s.UpdateBudgetBehaviour(ctx, models.BudgetScopeLLM, id, changes[i])
			return err
		}) {
			require.NoError(t, err)
		}
		b, err := s.GetBudgetBehaviour(ctx, models.BudgetScopeLLM, id)
		require.NoError(t, err)
		assert.Equal(t, []int{50}, b.Thresholds)
		assert.Equal(t, models.BudgetModeLogOnly, b.Mode)
		assert.Equal(t, "small", b.Model)
	}
}

// The hard limit of a downgrade is above the budget, of every kind.
func TestUpdateBudgetBehaviour_Downgrade_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		s, ctx := NewService(db), context.Background()
		ten := 10.0
		p := &models.Project{Name: "P", BudgetCode: "P-1", MonthlyBudget: &ten}
		require.NoError(t, db.Create(p).Error)
		owner := &models.User{Email: "o@x.io", Name: "o"}
		require.NoError(t, db.Create(owner).Error)
		cred := &models.Credential{KeyID: "k", Secret: "s"}
		require.NoError(t, db.Create(cred).Error)
		app := &models.App{Name: "a", MonthlyBudget: &ten, UserID: owner.ID, CredentialID: cred.ID}
		require.NoError(t, db.Create(app).Error)
		free := &models.App{Name: "free", UserID: owner.ID, CredentialID: cred.ID}
		require.NoError(t, db.Create(free).Error)
		member := &models.ProjectMember{ProjectID: p.ID, Kind: models.ProjectMemberKindAgent, AppID: &app.ID}
		require.NoError(t, db.Create(member).Error)
		llm := &models.LLM{Name: "l", Vendor: models.OPENAI, MonthlyBudget: &ten}
		require.NoError(t, db.Create(llm).Error)
		team := &models.TeamBudget{GroupID: 7, MonthlyBudget: &ten}
		require.NoError(t, db.Create(team).Error)
		user := &models.IdentityBudget{Scope: models.IdentityBudgetUser, Key: "5", Amount: 10}
		require.NoError(t, db.Create(user).Error)
		set := func(scope models.BudgetScope, id uint, limit float64) (models.BudgetBehaviour, error) {
			return s.UpdateBudgetBehaviour(ctx, scope, id, func(b *models.BudgetBehaviour) {
				b.BudgetExhaustion = models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: " small ", HardLimit: &limit}
			})
		}
		assert.False(t, s.AnyBudgetDowngrades())
		for scope, id := range map[models.BudgetScope]uint{
			models.BudgetScopeApp: app.ID, models.BudgetScopeLLM: llm.ID, models.BudgetScopeProject: p.ID,
			models.BudgetScopeProjectMember: member.ID, models.BudgetScopeTeam: 7, models.BudgetScopeIdentity: user.ID,
		} {
			_, err := set(scope, id, 10)
			assert.ErrorIs(t, err, ErrInvalidBudgetBehaviour, scope)
			assert.ErrorContains(t, err, "higher than the budget", scope)
			b, err := set(scope, id, 10.5)
			require.NoError(t, err, scope)
			assert.Equal(t, "small", b.Model)
		}
		_, err := set(models.BudgetScopeApp, free.ID, 1)
		require.NoError(t, err, "without an amount")
		assert.True(t, s.AnyBudgetDowngrades())

		// Other settings can change while a raised budget is over the hard limit.
		require.NoError(t, db.Model(app).Update("monthly_budget", 50).Error)
		b, err := s.UpdateBudgetBehaviour(ctx, models.BudgetScopeApp, app.ID, func(b *models.BudgetBehaviour) { b.Thresholds = []int{50} })
		require.NoError(t, err)
		assert.Equal(t, models.BudgetActionDowngrade, b.Action)

		require.NoError(t, db.Where("1 = 1").Delete(&models.BudgetBehaviour{}).Error)
		s.ClearBudgetBehaviours()
		assert.False(t, s.AnyBudgetDowngrades())
	})
}
