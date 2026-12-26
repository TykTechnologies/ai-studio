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

// Raised member allocations must fit the budget of each team, counting all of
// the change and everything else the team has allocated.
func TestApplyMemberAppBudgets_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		svc := NewService(db)
		seq := time.Now().UnixNano()
		require.NoError(t, models.SaveTeamBudgetSettings(db, &models.TeamBudgetSettings{Enabled: true}))
		team := func(name string, monthly *float64) uint {
			g := &models.Group{Name: fmt.Sprintf("%s %d", name, seq)}
			require.NoError(t, db.Create(g).Error)
			require.NoError(t, db.Create(&models.TeamBudget{GroupID: g.ID, MonthlyBudget: monthly}).Error)
			return g.ID
		}
		amount := func(v float64) *float64 { return &v }
		red, blue, free := team("red", amount(100)), team("blue", amount(50)), team("free", nil)
		owner := &models.User{Email: fmt.Sprintf("alloc-%d@example.test", seq), Name: "Ann"}
		require.NoError(t, owner.Create(db))
		p := &models.Project{Name: "Coding", BudgetCode: fmt.Sprintf("ALC-%d", seq), Status: models.ProjectStatusActive}
		require.NoError(t, db.Create(p).Error)
		app := func(teamID uint, monthly *float64, member bool) uint {
			cred, err := models.NewCredential()
			require.NoError(t, err)
			require.NoError(t, db.Create(cred).Error)
			a := &models.App{Name: "a", UserID: owner.ID, TeamID: &teamID, MonthlyBudget: monthly, ManagedByProject: member, CredentialID: cred.ID}
			require.NoError(t, db.Create(a).Error)
			return a.ID
		}
		app(red, amount(20), false) // an ordinary App of the same team
		a, b := app(red, amount(30), true), app(red, nil, true)
		c, d := app(blue, amount(50), true), app(free, amount(1), true)
		start := map[uint]*float64{a: amount(30), b: nil, c: amount(50), d: amount(1)}

		for name, tc := range map[string]struct {
			to      map[uint]*float64
			refused string // "" if it fits
		}{
			"all of one team counts":           {map[uint]*float64{a: amount(50), b: amount(31)}, "requested 51.00 more, 50.00 of the budget of team \"red"},
			"it just fits":                     {map[uint]*float64{a: amount(50), b: amount(30)}, ""},
			"a decrease makes room":            {map[uint]*float64{a: amount(0), b: amount(80)}, ""},
			"another team's room doesn't help": {map[uint]*float64{a: amount(1), c: amount(50.5)}, "requested 0.50 more, 0.00 of the budget of team \"blue"},
			"a team without a budget":          {map[uint]*float64{d: amount(9999)}, ""},
			"no limit takes nothing":           {map[uint]*float64{a: nil, b: nil, c: nil, d: nil}, ""},
		} {
			t.Run(name, func(t *testing.T) {
				apply := func(to map[uint]*float64) error {
					budgets := map[uint]projects.MemberAppBudget{}
					for id, v := range to {
						budgets[id] = projects.MemberAppBudget{MonthlyBudget: v, Period: "weekly"}
					}
					var after func()
					err := db.Transaction(func(tx *gorm.DB) (err error) {
						after, err = svc.ApplyMemberAppBudgets(context.Background(), tx, budgets, 0)
						return err
					})
					if err == nil {
						after()
					}
					return err
				}
				require.NoError(t, db.Model(&models.App{}).Where("id IN ?", []uint{a, b, c, d}).UpdateColumn("monthly_budget", nil).Error)
				require.NoError(t, apply(start))
				err := apply(tc.to)
				want := tc.to
				if tc.refused == "" {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, team_budget.ErrAllocationExceedsPool)
					assert.ErrorContains(t, err, tc.refused)
					want = start
				}
				for id, v := range want {
					var got models.App
					require.NoError(t, db.First(&got, id).Error)
					assert.Equal(t, v, got.MonthlyBudget, "App %d", id)
				}
			})
		}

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
		last := app(free, amount(3), true)
		err = db.Transaction(func(tx *gorm.DB) error {
			_, err := svc.ApplyMemberAppBudgets(context.Background(), tx, map[uint]projects.MemberAppBudget{
				d: {MonthlyBudget: amount(7), Period: "daily"}, last: {Period: "fortnightly"},
			}, 0)
			return err
		})
		require.ErrorIs(t, err, projects.ErrValidation)
		require.NoError(t, db.First(&got, d).Error)
		assert.Equal(t, amount(2), got.MonthlyBudget)

		budgets[app(free, nil, false)] = projects.MemberAppBudget{}
		_, err = svc.ApplyMemberAppBudgets(context.Background(), db, budgets, 0)
		assert.True(t, errors.Is(err, projects.ErrConflict), "%v", err)
	})
}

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
