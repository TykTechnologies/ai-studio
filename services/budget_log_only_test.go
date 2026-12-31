package services

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func logOnlyEvent(t *testing.T, scope models.BudgetScope, id uint, hits int64, at time.Time) *models.ComplianceEvent {
	t.Helper()
	meta, err := json.Marshal(budget.LogOnlyHits{Scope: scope, ScopeID: id, Hits: hits})
	require.NoError(t, err)
	return &models.ComplianceEvent{EventType: budget.LogOnlyEvent, FilterScope: budget.LogOnlyEventScope, Metadata: string(meta), TimeStamp: at}
}

// Hits are counted once per budget and period, whichever replica stores them.
func TestCountLogOnlyBudgetHits_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		one, two, ctx := NewService(db), NewService(db), context.Background()
		cred := &models.Credential{KeyID: "k", Secret: "s"}
		require.NoError(t, db.Create(cred).Error)
		app := &models.App{Name: "A", BudgetPeriod: "daily", CredentialID: cred.ID}
		llm := &models.LLM{Name: "L", Vendor: models.OPENAI}
		member := &models.App{Name: "M", ManagedByProject: true, CredentialID: cred.ID}
		for _, o := range []any{app, llm, member} {
			require.NoError(t, db.Create(o).Error)
		}
		pm := &models.ProjectMember{ProjectID: 1, UserID: 2, AppID: &member.ID}
		require.NoError(t, db.Create(pm).Error)
		ib := &models.IdentityBudget{Scope: models.IdentityBudgetAgentType, Key: "codex", BudgetPeriod: "weekly"}
		require.NoError(t, db.Create(ib).Error)
		now := time.Now()
		for scope, id := range map[models.BudgetScope]uint{
			models.BudgetScopeApp: app.ID, models.BudgetScopeLLM: llm.ID, models.BudgetScopeProjectMember: pm.ID, models.BudgetScopeIdentity: ib.ID,
		} {
			none, err := one.LogOnlyBudgetHits(ctx, scope, id)
			require.NoError(t, err)
			assert.Nil(t, none, scope)

			var wg sync.WaitGroup
			for i, s := range []*Service{one, two, one, two} {
				wg.Add(1)
				go func() {
					defer wg.Done()
					s.CountLogOnlyBudgetHits([]*models.ComplianceEvent{logOnlyEvent(t, scope, id, int64(i+1), now)})
				}()
			}
			wg.Wait()
			// An earlier period is another count. A clock ahead counts now.
			one.CountLogOnlyBudgetHits([]*models.ComplianceEvent{
				logOnlyEvent(t, scope, id, 5, now.AddDate(0, -2, 0)), nil,
				logOnlyEvent(t, scope, id, 1, now.AddDate(1, 0, 0)),
			})
			got, err := two.LogOnlyBudgetHits(ctx, scope, id)
			require.NoError(t, err)
			require.NotNil(t, got, scope)
			assert.EqualValues(t, 11, got.Count, scope)
			assert.WithinDuration(t, now, got.FirstSeenAt, time.Second)
			assert.False(t, got.LastSeenAt.Before(got.FirstSeenAt))
			assert.WithinDuration(t, now, got.LastSeenAt, time.Minute)
			var periods int64
			require.NoError(t, db.Model(&models.BudgetLogOnlyHit{}).Where("scope = ? AND scope_id = ?", scope, id).Count(&periods).Error)
			assert.EqualValues(t, 2, periods, scope)
		}
	})
}

// What does not come from a log-only budget is not counted.
func TestCountLogOnlyBudgetHits_Others(t *testing.T) {
	db := setupTestDB(t)
	s := NewService(db)
	app := &models.App{Name: "A"}
	require.NoError(t, db.Create(app).Error)
	now := time.Now()
	filter := logOnlyEvent(t, models.BudgetScopeApp, app.ID, 1, now)
	filter.FilterScope = "proxy_request"
	other := logOnlyEvent(t, models.BudgetScopeApp, app.ID, 1, now)
	other.EventType = "guardrail.pii"
	broken := logOnlyEvent(t, models.BudgetScopeApp, app.ID, 1, now)
	broken.Metadata = "{"
	s.CountLogOnlyBudgetHits([]*models.ComplianceEvent{
		filter, other, broken,
		logOnlyEvent(t, models.BudgetScopeApp, app.ID, 0, now),
		logOnlyEvent(t, models.BudgetScopeApp, app.ID, -3, now),
		logOnlyEvent(t, models.BudgetScopeApp, app.ID+100, 1, now),
		logOnlyEvent(t, models.BudgetScopeTeam, 1, 1, now),
		logOnlyEvent(t, "", app.ID, 1, now),
	})
	var n int64
	require.NoError(t, db.Model(&models.BudgetLogOnlyHit{}).Count(&n).Error)
	assert.Zero(t, n)
}

// Edges have a budget in their configuration only while it is enforced, so a
// change of mode tells the hub to compute it again.
func TestBudgetModeChange_TellsEdges(t *testing.T) {
	db := setupTestDB(t)
	s := NewService(db)
	bus := eventbridge.NewBus()
	s.SystemEvents = NewSystemEventEmitter(bus, "test")
	app, member, llm := &models.App{Name: "A"}, &models.App{Name: "M", ManagedByProject: true}, &models.LLM{Name: "L", Vendor: models.OPENAI}
	for _, o := range []any{app, member, llm} {
		require.NoError(t, db.Create(o).Error)
	}
	pm := &models.ProjectMember{ProjectID: 1, UserID: 2, AppID: &member.ID}
	require.NoError(t, db.Create(pm).Error)
	got := make(chan string, 20)
	for _, topic := range []string{TopicAppUpdated, TopicLLMUpdated} {
		sub := bus.Subscribe(topic, func(ev eventbridge.Event) {
			var p ObjectEventPayload
			_ = json.Unmarshal(ev.Payload, &p)
			got <- p.ObjectType + "/" + uintStrings([]uint{p.ObjectID})[0]
		})
		t.Cleanup(func() { bus.Unsubscribe(sub) })
	}
	set := func(scope models.BudgetScope, id uint, change func(*models.BudgetBehaviour)) {
		t.Helper()
		_, err := s.UpdateBudgetBehaviour(context.Background(), scope, id, change)
		require.NoError(t, err)
	}
	mode := func(m string) func(*models.BudgetBehaviour) {
		return func(b *models.BudgetBehaviour) { b.Mode = m }
	}
	for _, c := range []struct {
		scope models.BudgetScope
		id    uint
		want  string
	}{
		{models.BudgetScopeApp, app.ID, "app/" + uintStrings([]uint{app.ID})[0]},
		{models.BudgetScopeProjectMember, pm.ID, "app/" + uintStrings([]uint{member.ID})[0]},
		{models.BudgetScopeLLM, llm.ID, "llm/" + uintStrings([]uint{llm.ID})[0]},
	} {
		for _, m := range []string{models.BudgetModeLogOnly, models.BudgetModeEnforce} {
			set(c.scope, c.id, mode(m))
			select {
			case ev := <-got:
				assert.Equal(t, c.want, ev, "%s %s", c.scope, m)
			case <-time.After(5 * time.Second):
				t.Fatalf("no event for %s %s", c.scope, m)
			}
		}
		set(c.scope, c.id, mode("")) // enforce, as before
		set(c.scope, c.id, func(b *models.BudgetBehaviour) { b.Thresholds = []int{50} })
	}
	time.Sleep(50 * time.Millisecond)
	assert.Empty(t, got)
}
