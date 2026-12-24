package services

import (
	"context"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func identityBudgetUserFixture(t *testing.T, db *gorm.DB, email string) (*models.User, string) {
	t.Helper()
	u := &models.User{Name: "U " + email, Email: email, Password: "x"}
	require.NoError(t, db.Create(u).Error)
	return u, strconv.FormatUint(uint64(u.ID), 10)
}

// checkIdentityBudgetList checks names, spend and block of the list against
// records that do and do not count.
func checkIdentityBudgetList(t *testing.T, db *gorm.DB) {
	ctx := context.Background()
	svc := NewService(db)
	alice, aliceKey := identityBudgetUserFixture(t, db, "alice@example.com")
	_, bobKey := identityBudgetUserFixture(t, db, "bob@example.com")

	set := func(scope, key string, amount float64) {
		_, err := svc.SetIdentityBudget(ctx, scope, key, IdentityBudgetInput{Amount: amount})
		require.NoError(t, err)
	}
	set(models.IdentityBudgetUser, aliceKey, 2)
	set(models.IdentityBudgetUser, bobKey, 0)
	set(models.IdentityBudgetAgentType, "team/reviewer", 4)

	add := func(app uint, verification, source string, cost float64, currency string, at time.Time) {
		r := models.LLMChatRecord{AppID: app, LLMID: 1, Cost: cost, TimeStamp: at, Currency: currency}
		r.IdentityUserID, r.SubjectVerification = &alice.ID, verification
		r.AgentTypeID, r.AgentTypeSource = "team/reviewer", source
		require.NoError(t, db.Create(&r).Error)
	}
	now := time.Now()
	add(1, "verified", "registry", 10000, "", now)
	add(2, "verified", "declared", 10000, "USD", now)
	add(1, "asserted", "token", 5000, "USD", now)
	add(1, "verified", "registry", 70000, "USD", now.AddDate(0, -2, 0)) // an earlier period

	for _, own := range []models.InteractionType{models.GuardrailJudgeInteraction, models.ContextClassifierInteraction} {
		call := models.LLMChatRecord{LLMID: 1, Cost: 50000, TimeStamp: now, InteractionType: own}
		call.IdentityUserID, call.SubjectVerification = &alice.ID, "verified"
		call.AgentTypeID, call.AgentTypeSource = "team/reviewer", "registry"
		require.NoError(t, db.Create(&call).Error) // counts towards the called LLM only
	}

	list := func() map[string]IdentityBudgetView {
		views, err := svc.ListIdentityBudgets(ctx)
		require.NoError(t, err)
		out := map[string]IdentityBudgetView{}
		for _, v := range views {
			out[v.Scope+":"+v.Key] = v
		}
		return out
	}
	got := list()
	require.Len(t, got, 3)
	a := got["user:"+aliceKey]
	assert.Equal(t, "U alice@example.com", a.Name)
	assert.InDelta(t, 2, a.CurrentUsage, 1e-9, "verified calls through every App")
	require.NotNil(t, a.Percentage)
	assert.InDelta(t, 100, *a.Percentage, 1e-9)
	assert.True(t, a.Blocked)
	assert.Equal(t, "monthly", a.BudgetPeriod)
	assert.True(t, !a.PeriodStart.After(now) && a.PeriodEnd.After(now))
	b := got["user:"+bobKey]
	assert.Zero(t, b.CurrentUsage)
	assert.Nil(t, b.Percentage)
	assert.True(t, b.Blocked, "a budget of 0")
	ty := got["agent_type:team/reviewer"]
	assert.InDelta(t, 1.5, ty.CurrentUsage, 1e-9, "registry and token types")
	assert.False(t, ty.Blocked)

	add(1, "verified", "declared", 10000, "EUR", now)
	a = list()["user:"+aliceKey]
	assert.Zero(t, a.CurrentUsage)
	assert.Len(t, a.MixedCurrencySpend, 2)
	assert.Nil(t, a.Percentage)
	assert.True(t, a.Blocked, "currencies cannot be compared")

	// Deleting the user deletes the budget.
	require.NoError(t, svc.DeleteUser(alice))
	assert.NotContains(t, list(), "user:"+aliceKey)
	require.NoError(t, svc.DeleteIdentityBudget(ctx, models.IdentityBudgetAgentType, "team/reviewer"))
	assert.Len(t, list(), 1)
}

// On SQLite and Postgres (CI: the studio suite).
func TestIdentityBudgets_List_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) { checkIdentityBudgetList(t, db) })
}

func TestSetIdentityBudget(t *testing.T) {
	ctx := context.Background()
	db := setupTestDBForCredentials(t)
	svc := NewService(db)
	_, key := identityBudgetUserFixture(t, db, "u@example.com")

	for name, tc := range map[string]struct {
		scope, key string
		in         IdentityBudgetInput
		want       error
	}{
		"unknown scope":        {"app", "1", IdentityBudgetInput{}, ErrInvalidIdentityBudget},
		"not a user id":        {"user", "alice", IdentityBudgetInput{}, ErrInvalidIdentityBudget},
		"user 0":               {"user", "0", IdentityBudgetInput{}, ErrInvalidIdentityBudget},
		"no such user":         {"user", "9999", IdentityBudgetInput{}, ErrIdentityBudgetNotFound},
		"no agent type":        {"agent_type", "", IdentityBudgetInput{}, ErrInvalidIdentityBudget},
		"spaces around a type": {"agent_type", " codex", IdentityBudgetInput{}, ErrInvalidIdentityBudget},
		"too long a type":      {"agent_type", strings.Repeat("x", 65), IdentityBudgetInput{}, ErrInvalidIdentityBudget},
		"negative":             {"user", key, IdentityBudgetInput{Amount: -1}, ErrInvalidIdentityBudget},
		"infinite":             {"user", key, IdentityBudgetInput{Amount: math.Inf(1)}, ErrInvalidIdentityBudget},
		"unknown period":       {"user", key, IdentityBudgetInput{BudgetPeriod: "yearly"}, ErrInvalidIdentityBudget},
	} {
		_, err := svc.SetIdentityBudget(ctx, tc.scope, tc.key, tc.in)
		assert.ErrorIs(t, err, tc.want, name)
	}
	rows, err := models.ListIdentityBudgets(db)
	require.NoError(t, err)
	assert.Empty(t, rows)

	// A second set replaces the first, also under another spelling of the id.
	anchor := time.Date(2026, 1, 7, 0, 0, 0, 0, time.UTC)
	_, err = svc.SetIdentityBudget(ctx, "user", key, IdentityBudgetInput{Amount: 5})
	require.NoError(t, err)
	v, err := svc.SetIdentityBudget(ctx, "user", "00"+key, IdentityBudgetInput{Amount: 7, BudgetPeriod: "weekly", BudgetStartDate: &anchor})
	require.NoError(t, err)
	assert.Equal(t, key, v.Key)
	assert.Equal(t, 7.0, v.Amount)
	assert.Equal(t, "weekly", v.BudgetPeriod)
	assert.Equal(t, 7*24*time.Hour, v.PeriodEnd.Sub(v.PeriodStart))
	assert.Equal(t, time.Wednesday, v.PeriodStart.Weekday())
	rows, err = models.ListIdentityBudgets(db)
	require.NoError(t, err)
	assert.Len(t, rows, 1)

	require.NoError(t, svc.DeleteIdentityBudget(ctx, "user", key))
	assert.ErrorIs(t, svc.DeleteIdentityBudget(ctx, "user", key), ErrIdentityBudgetNotFound)
}
