package grpc

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// identityRecord is an LLM call of userID (verification) as agentType
// (source) through an App; cost is in the stored unit (1/10000 dollar).
func identityRecord(appID, userID uint, verification, agentType, source string, cost float64, at time.Time) models.LLMChatRecord {
	r := models.LLMChatRecord{AppID: appID, LLMID: 1, Cost: cost, TimeStamp: at}
	if userID != 0 {
		r.IdentityUserID = &userID
	}
	r.SubjectVerification, r.AgentTypeID, r.AgentTypeSource = verification, agentType, source
	return r
}

type identitySyncTest struct {
	t        *testing.T
	db       *gorm.DB
	svc      *BudgetSyncService
	payloads chan BudgetSyncPayload
	now      time.Time
}

func newIdentitySyncTest(t *testing.T) *identitySyncTest {
	s := &identitySyncTest{t: t, db: setupBudgetSyncTestDB(t), payloads: make(chan BudgetSyncPayload, 16),
		now: time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)}
	bus := eventbridge.NewBus()
	bus.Subscribe(BudgetSyncTopic, func(e eventbridge.Event) {
		var p BudgetSyncPayload
		if json.Unmarshal(e.Payload, &p) == nil {
			s.payloads <- p
		}
	})
	s.svc = NewBudgetSyncService(s.db, bus)
	s.svc.now = func() time.Time { return s.now }
	s.svc.SetEdgeBudgetSource(&fakeEdgeBudget{blocks: map[uint]string{}})
	return s
}

func (s *identitySyncTest) set(scope, key string, amount float64, period budget.PeriodKind) {
	s.t.Helper()
	require.NoError(s.t, models.SaveIdentityBudget(s.db, &models.IdentityBudget{Scope: scope, Key: key, Amount: amount, BudgetPeriod: string(period)}))
}

func (s *identitySyncTest) add(r models.LLMChatRecord) {
	s.t.Helper()
	require.NoError(s.t, s.db.Create(&r).Error)
}

func (s *identitySyncTest) sync() (BudgetSyncPayload, map[string]budget.IdentityBudgetData) {
	s.t.Helper()
	s.svc.aggregateAndPublish()
	select {
	case p := <-s.payloads:
		byKey := map[string]budget.IdentityBudgetData{}
		for _, d := range p.IdentityBudgets {
			byKey[d.Scope+":"+d.Key] = d
		}
		return p, byKey
	case <-time.After(2 * time.Second):
		s.t.Fatal("no budget sync published")
		return BudgetSyncPayload{}, nil
	}
}

// A user's spend adds up over every App, and only requests with a verified
// user or agent type count.
func TestBudgetSyncService_IdentityBudgets(t *testing.T) {
	s := newIdentitySyncTest(t)
	at := s.now.Add(-time.Hour)
	s.set(models.IdentityBudgetUser, "5", 3, "")
	s.set(models.IdentityBudgetUser, "6", 3, "")
	s.set(models.IdentityBudgetUser, "7", 0, "")
	s.set(models.IdentityBudgetAgentType, "codex", 1, budget.PeriodWeekly)
	s.set(models.IdentityBudgetAgentType, "claude_code", 1, "")

	s.add(identityRecord(1, 5, "verified", "codex", "token", 10000, at))
	s.add(identityRecord(2, 5, "verified", "", "", 20000, at))
	s.add(identityRecord(1, 6, "asserted", "claude_code", "declared", 90000, at))
	s.add(identityRecord(1, 6, "declared", "claude_code", "detected", 90000, at))
	s.add(identityRecord(1, 6, "verified", "claude_code", "registry", 5000, at))
	s.add(identityRecord(1, 0, "", "", "", 90000, at)) // an App key

	p, got := s.sync()
	assert.True(t, p.IdentityIncluded)
	require.Len(t, got, 5)
	assert.InDelta(t, 3, got["user:5"].Usage, 1e-9, "across Apps")
	assert.Equal(t, "user monthly budget exceeded", got["user:5"].Block)
	assert.InDelta(t, 0.5, got["user:6"].Usage, 1e-9, "asserted and declared subjects do not count")
	assert.Empty(t, got["user:6"].Block, "another user is not affected")
	assert.Equal(t, "user monthly budget exceeded (budget is 0)", got["user:7"].Block)
	assert.InDelta(t, 1, got["agent_type:codex"].Usage, 1e-9)
	assert.Equal(t, "agent type weekly budget exceeded", got["agent_type:codex"].Block)
	assert.InDelta(t, 0.5, got["agent_type:claude_code"].Usage, 1e-9, "declared and detected types do not count")
	assert.Empty(t, got["agent_type:claude_code"].Block)

	// Raising the budget lifts the block; deleting it leaves the set, which
	// is still sent when it is empty.
	s.set(models.IdentityBudgetUser, "5", 10, "")
	_, got = s.sync()
	assert.Empty(t, got["user:5"].Block)
	assert.InDelta(t, 3, got["user:5"].Usage, 1e-9)
	require.NoError(t, s.db.Where("1 = 1").Delete(&models.IdentityBudget{}).Error)
	p, got = s.sync()
	assert.True(t, p.IdentityIncluded)
	assert.Empty(t, got)
}

// A guardrail's judge call has the judged request's identity but counts
// towards the judge LLM only. A row with no interaction type is not one.
func TestBudgetSyncService_IdentityBudgetsLeaveOutJudgeCalls(t *testing.T) {
	s := newIdentitySyncTest(t)
	at := s.now.Add(-time.Hour)
	s.set(models.IdentityBudgetUser, "5", 1, "")
	s.set(models.IdentityBudgetAgentType, "codex", 1, "")
	add := func(cost float64) {
		untyped := identityRecord(1, 5, "verified", "codex", "token", cost, at)
		require.NoError(t, s.db.Create(&untyped).Error)
		require.NoError(t, s.db.Model(&untyped).Update("interaction_type", nil).Error)
		request := identityRecord(1, 5, "verified", "codex", "token", cost, at)
		request.InteractionType = models.ProxyInteraction
		s.add(request)
		for _, own := range []models.InteractionType{models.GuardrailJudgeInteraction, models.ContextClassifierInteraction} {
			call := identityRecord(0, 5, "verified", "codex", "token", 90000, at)
			call.InteractionType = own
			s.add(call)
		}
	}
	add(2000)
	want := 0.4
	for cycle := 0; cycle <= budgetSettleCycles+1; cycle++ {
		if cycle == 1 { // summed as recent rows first, then settled
			add(500)
			want = 0.5
		}
		_, got := s.sync()
		for _, k := range []string{"user:5", "agent_type:codex"} {
			assert.InDelta(t, want, got[k].Usage, 1e-9, "%s, cycle %d", k, cycle)
			assert.Empty(t, got[k].Block, "%s, cycle %d", k, cycle)
		}
	}
}

// A new period starts from nothing.
func TestBudgetSyncService_IdentityBudgetPeriodRollover(t *testing.T) {
	s := newIdentitySyncTest(t)
	s.set(models.IdentityBudgetUser, "5", 1, budget.PeriodDaily)
	s.add(identityRecord(1, 5, "verified", "", "", 20000, s.now.Add(-time.Hour)))
	_, got := s.sync()
	assert.NotEmpty(t, got["user:5"].Block)

	s.now = s.now.Add(24 * time.Hour)
	s.add(identityRecord(1, 5, "verified", "", "", 2500, s.now.Add(-time.Hour)))
	_, got = s.sync()
	assert.Empty(t, got["user:5"].Block)
	assert.InDelta(t, 0.25, got["user:5"].Usage, 1e-9)
}

// Spend in two currencies cannot be compared with the budget: refused.
func TestBudgetSyncService_IdentityBudgetMixedCurrency(t *testing.T) {
	s := newIdentitySyncTest(t)
	s.set(models.IdentityBudgetUser, "5", 100, "")
	for _, cur := range []string{"USD", "EUR"} {
		r := identityRecord(1, 5, "verified", "", "", 10000, s.now.Add(-time.Hour))
		r.Currency = cur
		s.add(r)
	}
	_, got := s.sync()
	assert.Contains(t, got["user:5"].Block, "EUR, USD")
}

// After a price recalculation the spend is summed afresh.
func TestBudgetSyncService_IdentityBudgetRecalculation(t *testing.T) {
	s := newIdentitySyncTest(t)
	s.set(models.IdentityBudgetUser, "5", 10, "")
	s.set(models.IdentityBudgetAgentType, "codex", 10, "")
	s.add(identityRecord(1, 5, "verified", "codex", "token", 200000, s.now.Add(-time.Hour)))
	for i := 0; i <= budgetSettleCycles; i++ {
		s.sync()
	}
	require.NoError(t, s.db.Model(&models.LLMChatRecord{}).Where("1 = 1").Update("cost", 10000).Error)
	s.svc.recalculated.Store(true)
	p, got := s.sync()
	assert.True(t, p.SpendRecalculated)
	for _, k := range []string{"user:5", "agent_type:codex"} {
		assert.InDelta(t, 1, got[k].Usage, 1e-9, k)
		assert.Empty(t, got[k].Block, k)
	}
}

// When the budgets cannot be read, the sync says nothing about them, and
// edges keep their last set.
func TestBudgetSyncService_IdentityBudgetFailureKeepsEdgeSet(t *testing.T) {
	s := newIdentitySyncTest(t)
	require.NoError(t, s.db.Migrator().DropTable(&models.IdentityBudget{}))
	p, _ := s.sync()
	assert.False(t, p.IdentityIncluded)
	assert.True(t, p.LLMIncluded)
}

// identityTrackerMatchesFullSum checks the trackers' figures against a full
// sum on every cycle, while rows keep arriving.
func identityTrackerMatchesFullSum(t *testing.T, db *gorm.DB) {
	now := time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC)
	custom := time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC)
	users := []budgetOwner[uint]{{ID: 5}, {ID: 6, BudgetStartDate: &custom}}
	types := []budgetOwner[string]{{ID: "codex"}, {ID: "claude_code", BudgetPeriod: budget.PeriodWeekly}}
	add := func(cost float64, at time.Time) {
		for _, r := range []models.LLMChatRecord{
			identityRecord(1, 5, "verified", "codex", "token", cost, at),
			identityRecord(2, 6, "verified", "claude_code", "registry", 2*cost, at),
			identityRecord(1, 5, "asserted", "codex", "declared", 1000*cost, at),
		} {
			require.NoError(t, db.Create(&r).Error)
		}
	}
	full := func(scope, key string, kind budget.PeriodKind, ref *time.Time) float64 {
		start, end := calculateBudgetPeriod(kind, ref, now)
		column, where := models.IdentityBudgetRecords(scope)
		var total float64
		q := db.Model(&models.LLMChatRecord{}).Select("COALESCE(SUM(cost), 0)").Where(where).
			Where("time_stamp >= ? AND time_stamp < ?", start, end.Add(time.Second))
		if scope == models.IdentityBudgetUser {
			id, err := strconv.Atoi(key)
			require.NoError(t, err)
			q = q.Where(column+" = ?", id)
		} else {
			q = q.Where(column+" = ?", key)
		}
		require.NoError(t, q.Scan(&total).Error)
		return total
	}
	add(100, time.Date(2026, 9, 1, 1, 0, 0, 0, time.UTC))
	add(200, time.Date(2026, 9, 15, 1, 0, 0, 0, time.UTC))
	add(400, time.Date(2026, 8, 31, 1, 0, 0, 0, time.UTC))

	ut := newIdentitySpendTracker[uint](models.IdentityBudgetUser)
	at := newIdentitySpendTracker[string](models.IdentityBudgetAgentType)
	for cycle := 0; cycle < 8; cycle++ {
		add(float64(10*(cycle+1)), now.Add(-time.Duration(cycle)*time.Minute))
		gotUsers, err := ut.usageOf(db, users, now)
		require.NoError(t, err)
		for _, u := range users {
			key := strconv.FormatUint(uint64(u.ID), 10)
			assert.InDelta(t, full(models.IdentityBudgetUser, key, u.BudgetPeriod, u.BudgetStartDate), gotUsers[u.ID].cost, 1e-9, "cycle %d user %s", cycle, key)
		}
		gotTypes, err := at.usageOf(db, types, now)
		require.NoError(t, err)
		for _, ty := range types {
			assert.InDelta(t, full(models.IdentityBudgetAgentType, ty.ID, ty.BudgetPeriod, ty.BudgetStartDate), gotTypes[ty.ID].cost, 1e-9, "cycle %d type %s", cycle, ty.ID)
		}
	}
}

func TestIdentitySpendTracker_MatchesFullSum(t *testing.T) {
	identityTrackerMatchesFullSum(t, setupBudgetSyncTestDB(t))
}

// TestIdentitySpendTracker_Postgres is the same on Postgres; like
// TestBudgetUsageTracker_Postgres it needs a scratch database.
func TestIdentitySpendTracker_Postgres(t *testing.T) {
	dsn := os.Getenv("BUDGET_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("BUDGET_TEST_POSTGRES_DSN not set")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger:                                   logger.Default.LogMode(logger.Silent),
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	require.NoError(t, err)
	require.NoError(t, db.Migrator().DropTable(&models.LLMChatRecord{}))
	require.NoError(t, db.AutoMigrate(&models.LLMChatRecord{}))
	t.Cleanup(func() { db.Exec("DELETE FROM llm_chat_records") })
	identityTrackerMatchesFullSum(t, db)
}
