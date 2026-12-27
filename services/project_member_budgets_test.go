package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// poolStandIn is a team budget service that checks several Apps together.
type poolStandIn struct {
	team_budget.Service
	refuse error
	tx     *gorm.DB
	apps   map[uint]models.App
	to     map[uint]*float64
}

func (p *poolStandIn) ValidateAllocations(tx *gorm.DB, apps []models.App, budgets map[uint]*float64) error {
	p.tx, p.to, p.apps = tx, budgets, map[uint]models.App{}
	for _, a := range apps {
		p.apps[a.ID] = a
	}
	return p.refuse
}

// Member App budgets are written all together or not at all.
func TestApplyMemberAppBudgets_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		svc := NewService(db)
		pool := &poolStandIn{Service: svc.TeamBudget}
		svc.TeamBudget = pool
		seq := time.Now().UnixNano()
		amount := func(v float64) *float64 { return &v }
		owner := &models.User{Email: fmt.Sprintf("alloc-%d@example.test", seq), Name: "Ann"}
		require.NoError(t, owner.Create(db))
		team := &models.Group{Name: fmt.Sprintf("team %d", seq)}
		require.NoError(t, db.Create(team).Error)
		app := func(monthly *float64, member bool) uint {
			cred, err := models.NewCredential()
			require.NoError(t, err)
			require.NoError(t, db.Create(cred).Error)
			a := &models.App{Name: "a", UserID: owner.ID, TeamID: &team.ID, MonthlyBudget: monthly, ManagedByProject: member, CredentialID: cred.ID}
			require.NoError(t, db.Create(a).Error)
			return a.ID
		}
		c, d := app(amount(50), true), app(amount(1), true)
		stored := func(id uint) *float64 {
			t.Helper()
			var got models.App
			require.NoError(t, db.First(&got, id).Error)
			return got.MonthlyBudget
		}

		// The team budget service decides, in the caller's transaction, from
		// what the Apps have and get. What it refuses writes nothing.
		both := map[uint]projects.MemberAppBudget{c: {MonthlyBudget: amount(60)}, d: {}}
		pool.refuse = team_budget.ErrAllocationExceedsPool
		_, err := svc.ApplyMemberAppBudgets(context.Background(), db, both, 0)
		require.ErrorIs(t, err, team_budget.ErrAllocationExceedsPool)
		assert.Same(t, db, pool.tx)
		require.Len(t, pool.apps, 2)
		assert.Equal(t, amount(50), pool.apps[c].MonthlyBudget)
		assert.Equal(t, team.ID, *pool.apps[c].TeamID)
		assert.Equal(t, map[uint]*float64{c: amount(60), d: nil}, pool.to)
		assert.Equal(t, amount(50), stored(c))
		assert.Equal(t, amount(1), stored(d))
		pool.refuse = nil

		// With team budgets on, a service that can't check them is refused.
		svc.TeamBudget = switchedOn{pool.Service}
		_, err = svc.ApplyMemberAppBudgets(context.Background(), db, both, 0)
		require.ErrorContains(t, err, "cannot check the budgets of several Apps together")
		assert.Equal(t, amount(50), stored(c))
		// With them off, there is nothing to check (Community Edition).
		svc.TeamBudget = switchedOff{pool.Service}
		_, err = svc.ApplyMemberAppBudgets(context.Background(), db, both, 0)
		require.NoError(t, err)
		assert.Equal(t, amount(60), stored(c))
		assert.Nil(t, stored(d))
		svc.TeamBudget = pool

		// The period and a new start date are written too; one App that is not a
		// member App refuses all.
		now := time.Now().UTC().Truncate(time.Second)
		budgets := map[uint]projects.MemberAppBudget{d: {MonthlyBudget: amount(2), Period: "daily", StartDate: &now}}
		bus := eventbridge.NewBus()
		svc.SystemEvents = NewSystemEventEmitter(bus, "control")
		by := make(chan uint, 1)
		bus.Subscribe(TopicAppUpdated, func(ev eventbridge.Event) {
			var payload ObjectEventPayload
			assert.NoError(t, json.Unmarshal(ev.Payload, &payload))
			by <- payload.UserID
		})
		editor := owner.ID + 1000
		after, err := svc.ApplyMemberAppBudgets(context.Background(), db, budgets, editor)
		require.NoError(t, err)
		after()
		select {
		case id := <-by:
			assert.Equal(t, editor, id, "the event names who made the change")
		case <-time.After(5 * time.Second):
			t.Error("no App event")
		}
		var got models.App
		require.NoError(t, db.First(&got, d).Error)
		assert.Equal(t, "daily", got.BudgetPeriod)
		require.NotNil(t, got.BudgetStartDate)
		assert.True(t, now.Equal(*got.BudgetStartDate))

		// A failure at the last App leaves the first as it was.
		last := app(amount(3), true)
		err = db.Transaction(func(tx *gorm.DB) error {
			_, err := svc.ApplyMemberAppBudgets(context.Background(), tx, map[uint]projects.MemberAppBudget{
				d: {MonthlyBudget: amount(7), Period: "daily"}, last: {Period: "fortnightly"},
			}, 0)
			return err
		})
		require.ErrorIs(t, err, projects.ErrValidation)
		require.NoError(t, db.First(&got, d).Error)
		assert.Equal(t, amount(2), got.MonthlyBudget)

		budgets[app(nil, false)] = projects.MemberAppBudget{}
		_, err = svc.ApplyMemberAppBudgets(context.Background(), db, budgets, 0)
		assert.True(t, errors.Is(err, projects.ErrConflict), "%v", err)
	})
}

// switchedOn and switchedOff are team budget services that can't check several
// Apps together: only the embedded interface's methods are promoted.
type (
	switchedOn  struct{ team_budget.Service }
	switchedOff struct{ team_budget.Service }
)

func (switchedOn) Enabled() bool  { return true }
func (switchedOff) Enabled() bool { return false }

// fullTeamBudget is a team budget with no room.
type fullTeamBudget struct{ team_budget.Service }

func (fullTeamBudget) ValidateAllocation(*models.App, *float64, *uint) error {
	return fmt.Errorf("%w: requested 5.00", team_budget.ErrAllocationExceedsPool)
}

// Moving a member App to a team without room is a 400 for the App API. The
// projects service gets the error itself.
func TestUpdateApp_MemberAppTeamWithoutRoom(t *testing.T) {
	db := setupTestDB(t)
	svc := NewService(db)
	svc.TeamBudget = fullTeamBudget{svc.TeamBudget}
	g := &models.Group{Name: "Full"}
	require.NoError(t, db.Create(g).Error)
	cred, err := models.NewCredential()
	require.NoError(t, err)
	require.NoError(t, db.Create(cred).Error)
	budget := 5.0
	app := &models.App{Name: "a", UserID: 1, MonthlyBudget: &budget, ManagedByProject: true, CredentialID: cred.ID}
	require.NoError(t, db.Create(app).Error)
	move := func(opts ...AppOption) error {
		_, err := svc.UpdateApp(app.ID, "a", "", 1, nil, nil, nil, &budget, nil, nil, append(opts, WithAppTeam(g.ID))...)
		return err
	}

	var refused helpers.ErrorResponse
	require.ErrorAs(t, move(), &refused)
	assert.Equal(t, http.StatusBadRequest, refused.StatusCode)
	require.ErrorIs(t, move(asProjectHost()), team_budget.ErrAllocationExceedsPool)
}
