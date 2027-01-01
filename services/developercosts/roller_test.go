package developercosts

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var testNow = time.Date(2026, 12, 7, 14, 30, 0, 0, time.UTC)

type leader struct{ leads atomic.Bool }

func (l *leader) IsLeader() bool                 { return l.leads.Load() }
func (*leader) OnLeading(func()) (remove func()) { return func() {} }

func testRoller(t testing.TB, db *gorm.DB) *roller {
	t.Helper()
	require.NoError(t, db.AutoMigrate(append(models.AnalyticsModels(), &models.AgentSpendDay{}, &models.AgentSpendState{}, &models.UsageDaily{}, &models.UsageDailyState{})...))
	l := &leader{}
	l.leads.Store(true)
	r := newRoller(db, l)
	r.now = func() time.Time { return testNow }
	r.rest = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	return r
}

// call is an agent's call at a time, with another change to its record.
func call(at time.Time, user uint, cost float64, change func(*models.LLMChatRecord)) models.LLMChatRecord {
	c := models.LLMChatRecord{TimeStamp: at, UserID: user, Cost: cost, Currency: "USD"}
	c.AgentTypeID = "claude-code"
	if change != nil {
		change(&c)
	}
	return c
}

type spent struct {
	Day      string
	User     uint
	Currency string
	Requests int64
	Cost     float64
}

func stored(t testing.TB, db *gorm.DB) []spent {
	t.Helper()
	var rows []models.AgentSpendDay
	require.NoError(t, db.Order("day, user_id, currency").Find(&rows).Error)
	out := []spent{}
	for _, r := range rows {
		out = append(out, spent{r.Day.UTC().Format(time.DateOnly), r.UserID, r.Currency, r.Requests, r.Cost})
	}
	return out
}

func state(t testing.TB, db *gorm.DB) models.AgentSpendState {
	t.Helper()
	var st models.AgentSpendState
	require.NoError(t, db.First(&st, models.AgentSpendStateID).Error)
	return st
}

func TestRoller_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		r := testRoller(t, db)
		ctx := context.Background()
		today, before := testNow.Add(-time.Hour), testNow.AddDate(0, 0, -3)
		identity := uint(7)
		require.NoError(t, db.Create([]models.LLMChatRecord{
			call(today, 1, 10, nil),
			call(today, 1, 5, func(c *models.LLMChatRecord) { c.Currency = "" }), // is USD
			call(today, 1, 3, func(c *models.LLMChatRecord) { c.Currency = "EUR" }),
			call(today, 1, 4, func(c *models.LLMChatRecord) { c.IdentityUserID = &identity }), // not the owner's
			call(today, 0, 2, nil),
			call(today, 1, 100, func(c *models.LLMChatRecord) { c.AgentTypeID = "" }),
			call(today, 1, 100, func(c *models.LLMChatRecord) { c.InteractionType = models.GuardrailJudgeInteraction }),
			call(before, 1, 1, nil),
			// In UTC it is the day after.
			call(time.Date(2026, 12, 4, 23, 30, 0, 0, time.FixedZone("", -3600)), 2, 6, nil),
			call(testNow.AddDate(0, 0, -RetentionDays), 1, 100, nil),
		}).Error)
		require.NoError(t, r.cycle(ctx, 0))
		want := []spent{
			{"2026-12-04", 1, "USD", 1, 1},
			{"2026-12-05", 2, "USD", 1, 6},
			{"2026-12-07", 0, "USD", 1, 2},
			{"2026-12-07", 1, "EUR", 1, 3},
			{"2026-12-07", 1, "USD", 2, 15},
			{"2026-12-07", 7, "USD", 1, 4},
		}
		assert.Equal(t, want, stored(t, db))
		st := state(t, db)
		assert.Equal(t, r.oldest(), models.UTCDay(*st.CountedFrom))
		require.NotNil(t, st.FilledAt)
		assert.WithinDuration(t, testNow, *st.CountedAt, time.Second)

		require.NoError(t, r.cycle(ctx, 0))
		assert.Equal(t, want, stored(t, db), "counting again changes nothing")

		// A late call.
		require.NoError(t, db.Create(ptr(call(before, 1, 2, nil))).Error)
		require.NoError(t, r.cycle(ctx, 0))
		assert.Equal(t, spent{"2026-12-04", 1, "USD", 2, 3}, stored(t, db)[0])

		// Costs that a price recalculation changed.
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("user_id = ?", 2).Update("cost", 60).Error)
		require.NoError(t, r.cycle(ctx, 0))
		assert.EqualValues(t, 6, stored(t, db)[1].Cost)
		r.repriced.Store(true)
		require.NoError(t, r.cycle(ctx, 0))
		assert.EqualValues(t, 60, stored(t, db)[1].Cost)
	})
}

// A day whose chat records are deleted is counted from its summary, with the same
// result. A price change has it counted again.
func TestRoller_SealedDay_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		r := testRoller(t, db)
		require.NoError(t, db.AutoMigrate(&models.ModelPrice{}))
		ctx := context.Background()
		day := models.UTCDay(testNow).AddDate(0, 0, -3)
		at := day.Add(12 * time.Hour)
		identity := uint(7)
		require.NoError(t, db.Create([]models.LLMChatRecord{
			call(at, 1, 1, nil),
			call(at, 1, 2, nil),
			call(at, 1, 5, func(c *models.LLMChatRecord) { c.Currency = "" }), // is USD
			call(at, 1, 3, func(c *models.LLMChatRecord) { c.Currency = "EUR" }),
			call(at, 1, 4, func(c *models.LLMChatRecord) { c.IdentityUserID = &identity }),
			call(at, 1, 100, func(c *models.LLMChatRecord) { c.AgentTypeID = "" }),
			call(at, 1, 100, func(c *models.LLMChatRecord) { c.InteractionType = models.GuardrailJudgeInteraction }),
		}).Error)
		require.NoError(t, r.cycle(ctx, 0))
		want := []spent{
			{"2026-12-04", 1, "EUR", 1, 3},
			{"2026-12-04", 1, "USD", 3, 8},
			{"2026-12-04", 7, "USD", 1, 4},
		}
		assert.Equal(t, want, stored(t, db))

		summary, err := analytics.SummariseUsage(db.Session(&gorm.Session{}))
		require.NoError(t, err)
		require.NoError(t, db.Create(&summary).Error)
		require.NoError(t, db.Create(&models.UsageDailyState{Day: day, ThroughID: 7, SealedAt: testNow, Records: 7, Purged: 7}).Error)
		require.NoError(t, db.Unscoped().Where("1 = 1").Delete(&models.LLMChatRecord{}).Error)
		require.NoError(t, db.Where("1 = 1").Delete(&models.AgentSpendDay{}).Error)
		r.repriced.Store(true)
		require.NoError(t, r.cycle(ctx, 0))
		assert.Equal(t, want, stored(t, db))
	})
}

// A record can be visible after one with a higher id. The cursor waits for it.
func TestRoller_CursorSettles_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		r := testRoller(t, db)
		ctx := context.Background()
		require.NoError(t, r.cycle(ctx, 0))
		at := testNow.AddDate(0, 0, -1)
		require.NoError(t, db.Create(ptr(call(at, 1, 1, func(c *models.LLMChatRecord) { c.ID = 20 }))).Error)
		require.NoError(t, r.cycle(ctx, 0))
		require.NoError(t, db.Create(ptr(call(at.AddDate(0, 0, -1), 1, 1, func(c *models.LLMChatRecord) { c.ID = 10 }))).Error)
		require.NoError(t, r.cycle(ctx, 0))
		assert.Len(t, stored(t, db), 2)
		assert.Zero(t, state(t, db).CursorID)
		for range settleCycles {
			require.NoError(t, r.cycle(ctx, 0))
		}
		assert.EqualValues(t, 20, state(t, db).CursorID)
	})
}

// A call without a time that can be read belongs to no day, and must not keep the
// calls after it from being counted.
func TestRoller_NoTime_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		r := testRoller(t, db)
		require.NoError(t, r.cycle(context.Background(), 0))
		times := []any{nil}
		if db.Dialector.Name() != "postgres" {
			times = append(times, "yesterday")
		}
		want := []spent{}
		for i, at := range times {
			none, next := call(testNow, 1, 5, nil), call(testNow, uint(10+i), 7, nil)
			require.NoError(t, db.Create(&none).Error)
			require.NoError(t, db.Model(&none).UpdateColumn("time_stamp", at).Error)
			require.NoError(t, db.Create(&next).Error)
			require.NoError(t, r.cycle(context.Background(), 0), "%v", at)
			want = append(want, spent{"2026-12-07", uint(10 + i), "USD", 1, 7})
			assert.Equal(t, want, stored(t, db), "%v", at)
		}
	})
}

// The first fill goes on where it was, with a rest after each day.
func TestRoller_FirstFill(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	r := testRoller(t, db)
	require.NoError(t, db.Create(ptr(call(testNow.AddDate(0, 0, -10), 1, 1, nil))).Error)
	days, ctx := 0, context.Background()
	stopped, stop := context.WithCancel(ctx)
	r.rest = func(ctx context.Context, d time.Duration) error {
		assert.LessOrEqual(t, d, maxRest)
		if days++; days == 5 {
			stop()
		}
		return ctx.Err()
	}
	require.ErrorIs(t, r.cycle(stopped, 0), context.Canceled)
	st := state(t, db)
	assert.Equal(t, "2026-12-03", st.CountedFrom.UTC().Format(time.DateOnly), "today and the four days before")
	assert.Nil(t, st.FilledAt)
	assert.NotNil(t, st.CountedAt, "new calls come first")
	assert.Empty(t, stored(t, db))

	require.NoError(t, r.cycle(ctx, time.Nanosecond))
	assert.Equal(t, 5, days, "no time is left")
	require.NoError(t, r.cycle(ctx, 0))
	assert.Equal(t, RetentionDays, days)
	assert.Len(t, stored(t, db), 1)
	assert.NotNil(t, state(t, db).FilledAt)
}

func TestRoller_OnlyTheLeaderCounts(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	r := testRoller(t, db)
	r.leader.(*leader).leads.Store(false)
	require.NoError(t, r.cycle(context.Background(), 0))
	var n int64
	require.NoError(t, db.Model(&models.AgentSpendState{}).Count(&n).Error)
	assert.Zero(t, n)
	assert.ErrorIs(t, r.count(context.Background(), models.UTCDay(testNow)), errNotLeading)
}

func TestRoller_DeletesOldDays(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	r := testRoller(t, db)
	for _, days := range []int{RetentionDays, RetentionDays - 1} {
		require.NoError(t, db.Create(&models.AgentSpendDay{Day: models.UTCDay(testNow).AddDate(0, 0, -days), UserID: 1, Currency: "USD"}).Error)
	}
	st := models.AgentSpendState{ID: models.AgentSpendStateID, CountedFrom: ptr(r.oldest())}
	require.NoError(t, db.Create(&st).Error)
	require.NoError(t, r.cycle(context.Background(), 0))
	assert.Len(t, stored(t, db), 1)
}

func ptr[T any](v T) *T { return &v }
