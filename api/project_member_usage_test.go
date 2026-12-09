package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// usageProjectSpy answers MyProject with the membership of mp, or err.
type usageProjectSpy struct {
	myProjectSpy
	err error
}

func (s *usageProjectSpy) MyProject(context.Context, *models.User, uint) (*projects.MyProject, error) {
	if s.err != nil {
		return nil, s.err
	}
	mp := s.mp
	return &mp, nil
}

// fakeProjectSpend stands in for the Enterprise budget service's project
// spend.
type fakeProjectSpend struct {
	budget.Service
	byCurrency map[string]float64
	asked      uint
}

func (f *fakeProjectSpend) ProjectPeriodSpend(projectID uint, _ time.Time) (float64, map[string]float64, error) {
	f.asked = projectID
	var all float64
	for _, v := range f.byCurrency {
		all += v
	}
	return all, f.byCurrency, nil
}

func getMyUsage(t *testing.T, a *API, user *models.User) (int, MyProjectUsage) {
	t.Helper()
	w := portalGet(t, a.getMyProjectUsage, user, gin.Param{Key: "id", Value: "42"})
	var body MyProjectUsageBody
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	}
	return w.Code, body.Data
}

// GET /common/projects/:id/usage reads only the caller's own member App of
// that project, and the project's ceiling as a percentage: never another
// member's figures.
func TestMyProjectUsage(t *testing.T) {
	a, db, service := setupTestAPIForCommonTests(t)
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}))
	user := createTestUser(t, service)
	other := createTestUserWithSettings(t, service, "colleague@example.com", "Colleague", false, true, true, true, false)
	llm := createTestLLM(t, service, "LLM")

	allocation := 20.0
	start := time.Now().AddDate(0, 0, -3)
	mine, err := service.CreateApp("Apollo: Test User", "", user.ID, nil, []uint{llm.ID}, nil, &allocation, &start, nil)
	require.NoError(t, err)
	theirs, err := service.CreateApp("Apollo: Colleague", "", other.ID, nil, []uint{llm.ID}, nil, &allocation, &start, nil)
	require.NoError(t, err)
	elsewhere, err := service.CreateApp("Other project", "", user.ID, nil, []uint{llm.ID}, nil, nil, nil, nil)
	require.NoError(t, err)
	pid, otherPID := uint(42), uint(43)
	for app, p := range map[uint]uint{mine.ID: pid, theirs.ID: pid, elsewhere.ID: otherPID} {
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", app).UpdateColumn("project_id", p).Error)
	}
	now := time.Now()
	for _, r := range []models.LLMChatRecord{
		{AppID: mine.ID, LLMID: llm.ID, TimeStamp: now.Add(-time.Hour), TotalTokens: 10, Cost: 50000},
		{AppID: theirs.ID, LLMID: llm.ID, TimeStamp: now.Add(-time.Hour), TotalTokens: 10, Cost: 90000},
	} {
		r := r
		require.NoError(t, db.Create(&r).Error)
	}

	ceiling := 100.0
	project := models.Project{Name: "Apollo", BudgetCode: "APL-1", Status: models.ProjectStatusActive, MonthlyBudget: &ceiling}
	project.ID = pid
	spy := &usageProjectSpy{myProjectSpy: myProjectSpy{mp: projects.MyProject{
		Project: project, Status: models.ProjectMemberActive, AppID: &mine.ID,
	}}}
	a.service.Projects = spy
	spend := &fakeProjectSpend{Service: a.service.Budget, byCurrency: map[string]float64{"USD": 25}}
	a.service.Budget = spend

	t.Run("own figures", func(t *testing.T) {
		code, got := getMyUsage(t, a, user)
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, pid, got.ProjectID)
		require.NotNil(t, got.Usage)
		assert.Equal(t, idOf(mine.ID), got.Usage.AppID)
		require.NotNil(t, got.Usage.MonthlyBudget)
		assert.Equal(t, 20.0, *got.Usage.MonthlyBudget)
		assert.Equal(t, int64(1), got.Usage.Requests30d, "only the caller's own requests")
		if budget.IsEnterpriseAvailable() {
			assert.True(t, got.SpendTracked)
			assert.InDelta(t, 5.0, got.Usage.CurrentSpend, 0.0001, "the colleague's $9 is not the caller's")
			require.NotNil(t, got.CeilingPercentage)
			assert.InDelta(t, 25.0, *got.CeilingPercentage, 0.0001)
			assert.Equal(t, pid, spend.asked)
		} else {
			assert.False(t, got.SpendTracked)
			assert.Nil(t, got.CeilingPercentage)
		}
	})

	t.Run("mixed currency has no percentage", func(t *testing.T) {
		if !budget.IsEnterpriseAvailable() {
			t.Skip("spend is not tracked in Community Edition")
		}
		spend.byCurrency = map[string]float64{"USD": 5, "EUR": 5}
		defer func() { spend.byCurrency = map[string]float64{"USD": 25} }()
		code, got := getMyUsage(t, a, user)
		require.Equal(t, http.StatusOK, code)
		assert.Nil(t, got.CeilingPercentage)
		assert.True(t, got.CeilingMixedCurrency)
	})

	t.Run("no ceiling", func(t *testing.T) {
		spy.mp.Project.MonthlyBudget = nil
		defer func() { spy.mp.Project.MonthlyBudget = &ceiling }()
		code, got := getMyUsage(t, a, user)
		require.Equal(t, http.StatusOK, code)
		assert.Nil(t, got.CeilingPercentage)
	})

	// The membership's App id is only trusted when the App is the caller's
	// own and charges this project.
	for name, appID := range map[string]uint{"another member's App": theirs.ID, "another project's App": elsewhere.ID} {
		t.Run(name, func(t *testing.T) {
			id := appID
			spy.mp.AppID = &id
			defer func() { spy.mp.AppID = &mine.ID }()
			code, got := getMyUsage(t, a, user)
			require.Equal(t, http.StatusOK, code)
			assert.Nil(t, got.Usage)
		})
	}

	t.Run("not a member", func(t *testing.T) {
		spy.err = projects.ErrNotFound
		defer func() { spy.err = nil }()
		code, _ := getMyUsage(t, a, user)
		assert.Equal(t, http.StatusNotFound, code)
	})
}
