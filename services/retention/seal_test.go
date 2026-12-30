package retention

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// sealDay is the day the tests seal.
var sealDay = time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// sealService is a Service that doesn't wait.
func sealService(db *gorm.DB) *Service {
	s := New(db, performance(35))
	keep(db, models.RetentionChatRecords, ptr(36))
	s.wait = func(context.Context, time.Duration) error { return nil }
	s.lateAfter = 0
	return s
}

// keep stores a period, whatever the minimum is; nil keeps everything.
func keep(db *gorm.DB, dataset models.RetentionDataset, days *int) {
	row := models.RetentionSetting{Dataset: dataset, RetentionDays: days, ConfirmedAt: ptr(time.Now())}
	if err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&row).Error; err != nil {
		panic(err)
	}
}

// seal settles, and seals the given days.
func seal(t *testing.T, s *Service, days ...time.Time) {
	t.Helper()
	through, err := s.Settle(context.Background())
	require.NoError(t, err)
	for _, day := range days {
		require.NoError(t, s.Seal(context.Background(), day, through))
	}
}

// deleteSealed does what the purge does after Seal.
func deleteSealed(t *testing.T, db *gorm.DB) {
	t.Helper()
	var states []models.UsageDailyState
	require.NoError(t, db.Find(&states).Error)
	for _, s := range states {
		require.NoError(t, db.Unscoped().Where(models.TimeRange(db, "time_stamp", s.Day, s.Day.AddDate(0, 0, 1))).
			Where("id <= ?", s.ThroughID).Delete(&models.LLMChatRecord{}).Error)
	}
}

func record(at time.Time) models.LLMChatRecord {
	return models.LLMChatRecord{
		AppID: 7, LLMID: 3, UserID: 5, Vendor: "openai", Name: "gpt-4o", Currency: "USD", InteractionType: models.ProxyInteraction,
		PromptTokens: 100, ResponseTokens: 50, TotalTokens: 150, Cost: 30, TimeStamp: at,
	}
}

// inRepository makes a record that of a coding agent in a repository.
func inRepository(t *testing.T, db *gorm.DB, id uint, r models.LLMChatRecord) models.LLMChatRecord {
	t.Helper()
	require.NoError(t, db.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.VCSRepository{ID: id, Type: "git", URL: fmt.Sprint("https://github.com/acme/shop", id)}).Error)
	r.SessionID, r.VCSRepositoryID = "s", &id
	return r
}

// repositoryRequests are the calls per repository, around sealDay.
func repositoryRequests(t *testing.T, db *gorm.DB) map[string]int64 {
	t.Helper()
	rows, err := models.RepositoryUsages(db, sealDay.AddDate(0, 0, -5), sealDay.AddDate(0, 0, 5), 100)
	require.NoError(t, err)
	out := map[string]int64{}
	for _, r := range rows {
		assert.Equal(t, r.Requests*150, r.TotalTokens, r.URL)
		out[strings.TrimPrefix(r.URL, "https://github.com/acme/")] = r.Requests
	}
	return out
}

func store(t *testing.T, db *gorm.DB, records ...models.LLMChatRecord) {
	t.Helper()
	require.NoError(t, db.Create(&records).Error)
}

func count(t *testing.T, db *gorm.DB, model any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Unscoped().Model(model).Count(&n).Error)
	return n
}

// usage is a line of a report by UTC day, model and user.
type usage struct {
	Date             string
	Name             *string
	UserID           *uint
	TeamID           *uint
	Requests, Tokens int64
	Cost             float64
}

// report reads the usage of all time as a report does.
func report(t *testing.T, db *gorm.DB) map[string]usage {
	t.Helper()
	return reportOf(t, db, time.Time{}, time.Time{})
}

func reportOf(t *testing.T, db *gorm.DB, from, to time.Time) map[string]usage {
	t.Helper()
	src, err := models.ReadUsage(db, from, to)
	require.NoError(t, err)
	group := models.UTCDaySQL(db) + ", name, user_id, team_id"
	var rows []usage
	require.NoError(t, src.Query.Select(models.UTCDaySQL(db)+" AS date, name, user_id, team_id, "+src.Requests()+" AS requests, "+
		"COALESCE(SUM(total_tokens), 0) AS tokens, COALESCE(SUM(cost), 0) AS cost").Group(group).Find(&rows).Error)
	text := func(v any) string {
		switch p := v.(type) {
		case *string:
			if p != nil {
				return *p
			}
		case *uint:
			if p != nil {
				return fmt.Sprint(*p)
			}
		}
		return "NULL"
	}
	out := map[string]usage{}
	for _, r := range rows {
		out[r.Date[:10]+" "+text(r.Name)+" "+text(r.UserID)+" "+text(r.TeamID)] = usage{Requests: r.Requests, Tokens: r.Tokens, Cost: math.Round(r.Cost*1e6) / 1e6}
	}
	return out
}

func summaries(t *testing.T, db *gorm.DB) []models.UsageDaily {
	t.Helper()
	var rows []models.UsageDaily
	require.NoError(t, db.Order("day, dimension_hash").Find(&rows).Error)
	return rows
}

// fixture is two days with every kind of record: NULL and empty dimensions,
// several currencies, a batch price, an alias, a judge call, decisions.
func fixture(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.Create(&[]models.ModelPrice{
		{ModelName: "gpt-4o", Vendor: "openai", CPT: 4e-5, CPIT: 1e-5, CacheReadPT: 5e-6, Currency: "USD"},
		{ModelName: "gpt-5.5", Vendor: "openai", CPT: 8e-5, CPIT: 2e-5, Currency: "USD"},
	}).Error)
	noon := sealDay.Add(12 * time.Hour)
	with := func(at time.Time, change func(*models.LLMChatRecord)) models.LLMChatRecord {
		r := record(at)
		change(&r)
		return r
	}
	for _, day := range []time.Time{sealDay, sealDay.AddDate(0, 0, 1)} {
		noon := noon.Add(day.Sub(sealDay))
		store(t, db,
			record(day), record(noon), record(day.Add(24*time.Hour-time.Millisecond)),
			with(noon, func(r *models.LLMChatRecord) {
				r.UserID, r.TeamID, r.ProjectID, r.BudgetCode = 6, ptr(uint(2)), ptr(uint(4)), "R&D"
			}),
			with(noon, func(r *models.LLMChatRecord) { r.Currency, r.Cost = "EUR", 0.1 }),
			with(noon, func(r *models.LLMChatRecord) { r.ServiceTier, r.Cost, r.PriceMultiplier = "batch", 15, ptr(0.5) }),
			with(noon, func(r *models.LLMChatRecord) { r.Name, r.RequestedModel, r.Cost = "gpt-5.5-2026-04-23", "gpt-5.5", 60 }),
			with(noon, func(r *models.LLMChatRecord) { r.InteractionType = models.GuardrailJudgeInteraction; r.AppID = 0 }),
			with(noon, func(r *models.LLMChatRecord) {
				r.CacheWritePromptTokens, r.CacheWrite1hPromptTokens, r.CacheReadPromptTokens, r.Cost = 20, 5, 30, 33.5
			}),
			with(noon, func(r *models.LLMChatRecord) {
				r.RequestKind, r.DecisionQuestions, r.Choices = models.DecisionRequest, 3, 2
				r.DecisionRefusals = 1
			}),
			with(noon, func(r *models.LLMChatRecord) { r.RequestKind, r.DecisionQuestions = models.DecisionRequest, 4 }), // failed
			with(noon, func(r *models.LLMChatRecord) { r.UserID, r.Name = 99, "" }),
		)
	}
	// As older versions left them.
	require.NoError(t, db.Exec(`UPDATE llm_chat_records SET name = NULL, budget_code = NULL, service_tier = NULL, currency = NULL, cost = NULL,
		cache_read_prompt_tokens = NULL, cache_write_1h_prompt_tokens = NULL, choices = NULL, interaction_type = NULL
		WHERE user_id = 99 AND time_stamp < ?`, sealDay.AddDate(0, 0, 1)).Error)
}

// addUp sums the chat records in [from, to) by hand, for every column of
// models.UsageSums but the parts of the cost.
func addUp(t *testing.T, db *gorm.DB, from, to time.Time) map[string]float64 {
	t.Helper()
	var records []models.LLMChatRecord
	require.NoError(t, db.Find(&records).Error)
	sums := map[string]float64{}
	for _, r := range records {
		if r.TimeStamp.Before(from) || !r.TimeStamp.Before(to) {
			continue
		}
		sums["requests"]++
		sums["prompt_tokens"] += float64(r.PromptTokens)
		sums["response_tokens"] += float64(r.ResponseTokens)
		sums["total_tokens"] += float64(r.TotalTokens)
		sums["cache_write_prompt_tokens"] += float64(r.CacheWritePromptTokens)
		sums["cache_write_1h_prompt_tokens"] += float64(r.CacheWrite1hPromptTokens)
		sums["cache_read_prompt_tokens"] += float64(r.CacheReadPromptTokens)
		sums["cost"] += r.Cost
		sums["choices"] += float64(r.Choices)
		sums["decision_questions"] += float64(r.DecisionQuestions)
		sums["decision_refusals"] += float64(r.DecisionRefusals)
		if r.Choices+r.DecisionRefusals > 0 {
			sums["answered_requests"]++
			sums["answered_questions"] += float64(r.DecisionQuestions)
		}
	}
	return sums
}

// assertSums compares what q's rows add up to with addUp's.
func assertSums(t *testing.T, want map[string]float64, q *gorm.DB, what string) {
	t.Helper()
	columns := 0
	for _, sum := range models.UsageSums {
		if sum.Record == "" {
			continue
		}
		columns++
		require.NotZero(t, want[sum.Column], "the fixture has no %s", sum.Column)
		var got float64
		require.NoError(t, q.Session(&gorm.Session{}).Select("SUM("+sum.Column+")").Scan(&got).Error)
		assert.InEpsilon(t, want[sum.Column], got, 1e-9, "%s: %s", what, sum.Column)
	}
	assert.Len(t, want, columns)
}

// Reports give the same totals from the records, from the summary, and once
// the records are deleted.
func TestSeal_SameTotals_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		fixture(t, db)
		end := sealDay.AddDate(0, 0, 1)
		before := report(t, db)
		require.Len(t, before, 8)
		breakdown, err := analytics.GetTotalCostPerVendorAndModel(db, sealDay, end, nil, nil)
		require.NoError(t, err)
		decisions, err := analytics.GetDecisionUsage(db, sealDay, end, nil, nil)
		require.NoError(t, err)
		dayOne, bothDays := addUp(t, db, sealDay, end), addUp(t, db, sealDay, end.AddDate(0, 0, 1))
		checkSums := func(what string) {
			t.Helper()
			assertSums(t, dayOne, db.Model(&models.UsageDaily{}), what)
			src, err := models.ReadUsage(db, sealDay, end.AddDate(0, 0, 1))
			require.NoError(t, err)
			require.True(t, src.Sealed)
			assertSums(t, bothDays, src.Query, what+", with the day after")
		}

		seal(t, sealService(db), sealDay)
		assert.Equal(t, before, report(t, db), "sealed")
		checkSums("sealed")
		deleteSealed(t, db)
		checkSums("deleted")
		assert.EqualValues(t, 12, count(t, db, &models.LLMChatRecord{}), "the records of the next day")
		assert.Equal(t, before, report(t, db), "deleted")

		// What only the summary has.
		type parts struct{ prompt, response, write, read float64 }
		want, got := map[string]parts{}, map[string]parts{}
		for _, b := range breakdown {
			want[b.Model] = parts{b.PromptCost, b.ResponseCost, b.CacheWriteCost, b.CacheReadCost}
		}
		var requests, answered, questions, choices, refusals int64
		for _, s := range summaries(t, db) {
			if s.Name != nil && *s.Name != "" {
				p := got[*s.Name]
				got[*s.Name] = parts{p.prompt + s.PromptCost/10000, p.response + s.ResponseCost/10000, p.write + s.CacheWriteCost/10000, p.read + s.CacheReadCost/10000}
			}
			if s.RequestKind != nil && *s.RequestKind == string(models.DecisionRequest) {
				requests += s.Requests
				answered += s.AnsweredRequests
				questions += s.AnsweredQuestions
				choices += s.Choices
				refusals += s.DecisionRefusals
			}
			assert.False(t, s.FirstAt.Before(sealDay))
			assert.False(t, s.LastAt.Before(s.FirstAt))
			assert.True(t, s.LastAt.Before(end))
		}
		require.Len(t, want, 2)
		for model, w := range want {
			g := got[model]
			assert.NotZero(t, w.prompt, model)
			same := func(want, got float64, part string) {
				t.Helper()
				if want == 0 { // there is no relative error to it
					assert.Zero(t, got, "%s: %s", model, part)
					return
				}
				assert.InEpsilon(t, want, got, 1e-9, "%s: %s", model, part)
			}
			same(w.prompt, g.prompt, "prompt")
			same(w.response, g.response, "response")
			same(w.write, g.write, "cache write")
			same(w.read, g.read, "cache read")
		}
		totals := decisions.Totals
		assert.Equal(t, []int64{totals.Requests + totals.Failed, totals.Requests, totals.Questions, totals.Answered, totals.Refusals},
			[]int64{requests, answered, questions, choices, refusals})
	})
}

func TestSeal_Twice_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		fixture(t, db)
		s := sealService(db)
		seal(t, s, sealDay)
		before, first := report(t, db), summaries(t, db)
		require.NotEmpty(t, first)

		seal(t, s, sealDay)
		assert.Equal(t, first, summaries(t, db))
		deleteSealed(t, db)
		seal(t, s, sealDay)
		assert.Equal(t, first, summaries(t, db), "with the records deleted")
		assert.Equal(t, before, report(t, db))

		// Two at the same time.
		next := sealDay.AddDate(0, 0, 1)
		through, err := s.Settle(context.Background())
		require.NoError(t, err)
		for _, err := range pgtest.Concurrently(4, func(int) error { return s.Seal(context.Background(), next, through) }) {
			assert.NoError(t, err)
		}
		assert.Equal(t, before, report(t, db))
	})
}

var errCrash = errors.New("crash")

// crashAt makes the nth moment of a database's work fail: there is one before
// and one after every statement. It returns how many there were since.
func crashAt(t *testing.T, db *gorm.DB) (at func(n int), moments func() int) {
	t.Helper()
	crash, seen := 0, 0
	moment := func(tx *gorm.DB) {
		if seen++; seen == crash && tx.Error == nil {
			_ = tx.AddError(errCrash)
		}
	}
	c := db.Callback()
	require.NoError(t, c.Create().Before("*").Register("test:before", moment))
	require.NoError(t, c.Create().After("*").Register("test:after", moment))
	require.NoError(t, c.Query().Before("*").Register("test:before", moment))
	require.NoError(t, c.Query().After("*").Register("test:after", moment))
	require.NoError(t, c.Delete().Before("*").Register("test:before", moment))
	require.NoError(t, c.Delete().After("*").Register("test:after", moment))
	require.NoError(t, c.Update().Before("*").Register("test:before", moment))
	require.NoError(t, c.Update().After("*").Register("test:after", moment))
	require.NoError(t, c.Raw().Before("*").Register("test:before", moment))
	require.NoError(t, c.Raw().After("*").Register("test:after", moment))
	// Its rows are read after the callbacks: the next moment is the one after.
	require.NoError(t, c.Row().Before("*").Register("test:before", moment))
	return func(n int) { crash, seen = n, 0 }, func() int { return seen }
}

// Wherever the work stops, nothing of the step remains, and doing it again
// gives the same summary.
func TestSeal_CrashBetweenSteps_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		fixture(t, db)
		call := record(sealDay.Add(2 * time.Hour))
		store(t, db, inRepository(t, db, 1, call), inRepository(t, db, 1, call), inRepository(t, db, 2, call))
		repositories := map[string]int64{"shop1": 2, "shop2": 1}
		require.Equal(t, repositories, repositoryRequests(t, db))
		ctx := context.Background()
		s := sealService(db)
		at, moments := crashAt(t, db)
		before := report(t, db)

		through, err := s.Settle(ctx)
		require.NoError(t, err)
		crashes := 0
		for n := 1; ; n++ {
			at(n)
			err := s.Seal(ctx, sealDay, through)
			done := moments() < n
			at(0)
			if done {
				require.NoError(t, err)
				break
			}
			crashes++
			require.ErrorIs(t, err, errCrash, "moment %d", n)
			require.Zero(t, count(t, db, &models.UsageDaily{}), "moment %d", n)
			require.Zero(t, count(t, db, &models.RepositoryUsageDaily{}), "moment %d", n)
			require.Zero(t, count(t, db, &models.UsageDailyState{}), "moment %d", n)
		}
		assert.Greater(t, crashes, 6)
		assert.Equal(t, before, report(t, db))
		assert.EqualValues(t, 2, count(t, db, &models.RepositoryUsageDaily{}))
		assert.Equal(t, repositories, repositoryRequests(t, db))

		// Stopped after the seal, or halfway through the deletion.
		sealed := summaries(t, db)
		require.NoError(t, db.Unscoped().Where("id <= 3").Delete(&models.LLMChatRecord{}).Error)
		seal(t, s, sealDay)
		assert.Equal(t, sealed, summaries(t, db))
		deleteSealed(t, db)

		assert.Equal(t, repositories, repositoryRequests(t, db))

		late := record(sealDay.Add(time.Hour))
		store(t, db, inRepository(t, db, 1, late), inRepository(t, db, 3, late))
		records := count(t, db, &models.LLMChatRecord{})
		crashes = 0
		for n := 1; ; n++ {
			at(n)
			moved, err := s.AddLate(ctx)
			done := moments() < n
			at(0)
			if done {
				require.NoError(t, err)
				assert.EqualValues(t, 2, moved)
				break
			}
			crashes++
			require.ErrorIs(t, err, errCrash, "moment %d", n)
			require.Zero(t, moved)
			require.Equal(t, sealed, summaries(t, db), "moment %d", n)
			require.Equal(t, repositories, repositoryRequests(t, db), "moment %d", n)
			require.Equal(t, records, count(t, db, &models.LLMChatRecord{}), "moment %d", n)
		}
		assert.Greater(t, crashes, 6)
		key := "2026-10-02 gpt-4o 5 NULL"
		want := before[key]
		want.Requests, want.Tokens, want.Cost = want.Requests+2, want.Tokens+300, want.Cost+60
		before[key] = want
		assert.Equal(t, before, report(t, db))
		assert.Equal(t, map[string]int64{"shop1": 3, "shop2": 1, "shop3": 1}, repositoryRequests(t, db))
	})
}

func TestSeal_LateRowCountedOnce_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		moved, err := s.AddLate(ctx)
		require.NoError(t, err)
		assert.Zero(t, moved, "nothing sealed")

		// A day, one without records, and two more; the last stays unsealed.
		at := func(day int) time.Time { return sealDay.AddDate(0, 0, day).Add(12 * time.Hour) }
		store(t, db, record(at(0)), record(at(2)), record(at(3)))
		seal(t, s, sealDay, sealDay.AddDate(0, 0, 2))
		through := count(t, db, &models.LLMChatRecord{})

		// More than a batch, in the summary's dimensions and in new ones, on
		// both sealed days and the one between.
		var late []models.LLMChatRecord
		for i := range lateBatch + 200 {
			r := record(at(i % 3).Add(time.Duration(i) * time.Second))
			if i%2 == 1 {
				r.TeamID = ptr(uint(8))
			}
			late = append(late, r)
		}
		require.NoError(t, db.CreateInBatches(&late, 200).Error)
		store(t, db, record(at(3)))

		// While the sealed records are still there, and by several at once.
		moves := make([]int64, 4)
		for _, err := range pgtest.Concurrently(len(moves), func(i int) (err error) {
			moves[i], err = s.AddLate(ctx)
			return err
		}) {
			require.NoError(t, err)
		}
		assert.EqualValues(t, len(late), moves[0]+moves[1]+moves[2]+moves[3])
		assert.EqualValues(t, through+1, count(t, db, &models.LLMChatRecord{}), "the sealed records and the unsealed day stay")
		want := map[string]usage{"2026-10-05 gpt-4o 5 NULL": {Requests: 2, Tokens: 300, Cost: 60}}
		for day, sealed := range []int64{1, 0, 1} {
			for _, team := range []string{"NULL", "8"} {
				n := int64(200)
				if team == "NULL" {
					n += sealed
				}
				want[fmt.Sprintf("2026-10-0%d gpt-4o 5 %s", 2+day, team)] = usage{Requests: n, Tokens: 150 * n, Cost: 30 * float64(n)}
			}
		}
		assert.Equal(t, want, report(t, db))
		deleteSealed(t, db)
		moved, err = s.AddLate(ctx)
		require.NoError(t, err)
		assert.Zero(t, moved)
		assert.Equal(t, want, report(t, db))

		var day models.UsageDaily
		require.NoError(t, db.Where("day = ? AND team_id IS NULL", sealDay).First(&day).Error)
		assert.True(t, day.FirstAt.Equal(at(0)), day.FirstAt)
		assert.True(t, day.LastAt.Equal(at(0).Add(1194*time.Second)), day.LastAt)
	})
}

// AddLate searches once, however many records there are. Another replica that
// moves some of them before their batch doesn't make them count twice.
func TestSeal_LateRowsMovedAfterSearch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		noon := sealDay.Add(12 * time.Hour)
		store(t, db, record(noon))
		seal(t, s, sealDay)
		deleteSealed(t, db)
		const records, other = 2*lateBatch + 200, lateBatch + 100
		late := make([]models.LLMChatRecord, records)
		for i := range late {
			late[i] = record(noon)
		}
		require.NoError(t, db.CreateInBatches(&late, 200).Error)

		searches := 0
		require.NoError(t, db.Callback().Query().After("*").Register("test:other", func(tx *gorm.DB) {
			if sql := tx.Statement.SQL.String(); !strings.Contains(sql, "NOT EXISTS") || strings.Contains(sql, "id IN") {
				return
			}
			if searches++; searches > 1 {
				return
			}
			found := *tx.Statement.Dest.(*[]uint)
			if !assert.Len(t, found, records) {
				return
			}
			// All of the first batch, and a part of the second.
			for batch := range slices.Chunk(found[:other], lateBatch) {
				moved, err := s.addLateBatch(ctx, batch, nil)
				assert.NoError(t, err)
				assert.EqualValues(t, len(batch), moved)
			}
		}))
		moved, err := s.AddLate(ctx)
		require.NoError(t, err)
		assert.EqualValues(t, records-other, moved)
		assert.Equal(t, 1, searches)
		assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
		assert.EqualValues(t, records+1, report(t, db)["2026-10-02 gpt-4o 5 NULL"].Requests)
	})
}

// A day that is sealed while AddLate runs gives a second AddLate another state
// row to lock, so it doesn't wait there. It must not add the records again.
func TestSeal_LateRowCountedOnceWithSealBetween_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	ctx := context.Background()
	s := sealService(db)
	noon, next := sealDay.Add(12*time.Hour), sealDay.AddDate(0, 0, 1)
	store(t, db, record(noon), record(noon.AddDate(0, 0, 1)))
	seal(t, s, sealDay)
	deleteSealed(t, db)
	store(t, db, record(noon)) // late
	through, err := s.Settle(ctx)
	require.NoError(t, err)

	// The first one stops just before it deletes.
	reached, release := make(chan struct{}), make(chan struct{})
	var hold, let sync.Once
	letGo := func() { let.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	require.NoError(t, db.Callback().Delete().Before("*").Register("test:hold", func(*gorm.DB) {
		hold.Do(func() {
			close(reached)
			<-release
		})
	}))
	type result struct {
		moved int64
		err   error
	}
	addLate := func() chan result {
		done := make(chan result, 1)
		go func() {
			moved, err := s.AddLate(ctx)
			done <- result{moved, err}
		}()
		return done
	}
	first := addLate()
	<-reached
	require.NoError(t, s.Seal(ctx, next, through))
	second := addLate()
	require.Eventually(t, func() bool {
		var waiting int64
		err := db.Raw(`SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()
			AND query LIKE 'INSERT INTO "usage_daily"%'`).Scan(&waiting).Error
		return err == nil && waiting > 0
	}, 30*time.Second, 10*time.Millisecond, "the second one has read the record and waits to add it")
	letGo()

	assert.Equal(t, result{moved: 1}, <-first)
	got := <-second
	assert.ErrorContains(t, got.err, "deleted 0 of 1")
	assert.Zero(t, got.moved)
	assert.EqualValues(t, 2, report(t, db)["2026-10-02 gpt-4o 5 NULL"].Requests)
	assert.EqualValues(t, 1, count(t, db, &models.LLMChatRecord{}), "the sealed record of the day after")
}

// Two replicas seal at once. The one with the later day started when a record
// of the earlier day wasn't committed yet, so it passes that day over. The other
// one must then not seal it: AddLate, between their commits, would take the
// record for late, and it would count twice.
func TestSeal_EarlierDayWhileLaterIsSealed_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 6)
	ctx := context.Background()
	s := sealService(db)
	previous, next := sealDay.AddDate(0, 0, -1), sealDay.AddDate(0, 0, 1)
	seal(t, s, previous)
	writer := db.Begin()
	t.Cleanup(func() { writer.Rollback() })
	early := record(sealDay.Add(time.Hour))
	require.NoError(t, writer.Create(&early).Error)
	later := record(next.Add(time.Hour))
	store(t, db, later)
	require.NoError(t, db.Unscoped().Model(&models.LLMChatRecord{}).Select("MAX(id)").Scan(&later.ID).Error)
	require.Greater(t, later.ID, early.ID)
	ids, err := readIDs(db)
	require.NoError(t, err)
	settled := Settled{ThroughID: later.ID, server: ids.Server}

	// The first one stops when its checks are done.
	reached, release := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	var let sync.Once
	letGo := func() { let.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	require.NoError(t, db.Callback().Create().Before("*").Register("test:hold", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.([]models.UsageDaily); ok && held.CompareAndSwap(false, true) {
			close(reached)
			<-release
		}
	}))
	start := func(day time.Time) chan error {
		done := make(chan error, 1)
		go func() { done <- s.Seal(ctx, day, settled) }()
		return done
	}
	first := start(next)
	select {
	case <-reached:
	case err := <-first:
		t.Fatalf("not held: %v", err)
	}
	// AddLate, which locks the last sealed day, doesn't wait for a Seal.
	store(t, db, record(previous.Add(time.Hour)))
	soon, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	moved, err := s.AddLate(soon)
	require.NoError(t, err)
	assert.EqualValues(t, 1, moved)

	require.NoError(t, writer.Commit().Error)
	second := start(sealDay)
	assert.Eventually(t, func() bool {
		var waiting int64
		err := db.Raw(`SELECT COUNT(*) FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND datname = current_database()
			AND query LIKE 'LOCK TABLE usage_daily_state%'`).Scan(&waiting).Error
		return err == nil && waiting > 0
	}, 10*time.Second, 10*time.Millisecond, "the second one waits for the first")
	letGo()
	require.NoError(t, <-first)
	require.ErrorIs(t, <-second, ErrOutOfOrder)

	moved, err = s.AddLate(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 1, moved)
	for _, day := range []string{"2026-10-01", "2026-10-02", "2026-10-03"} {
		assert.EqualValues(t, 1, report(t, db)[day+" gpt-4o 5 NULL"].Requests, day)
	}
}

// A record that is stored between Settle and Seal is late: the summary leaves
// it out, as its id is above the recorded one.
func TestSeal_RecordAfterSettle_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		noon := sealDay.Add(12 * time.Hour)
		call := inRepository(t, db, 1, record(noon))
		store(t, db, call, call)
		through, err := s.Settle(ctx)
		require.NoError(t, err)
		store(t, db, call)
		require.NoError(t, s.Seal(ctx, sealDay, through))
		requests := func() int64 { return report(t, db)["2026-10-02 gpt-4o 5 NULL"].Requests }
		assert.EqualValues(t, 2, requests())
		assert.Equal(t, map[string]int64{"shop1": 2}, repositoryRequests(t, db))

		deleteSealed(t, db)
		assert.EqualValues(t, 1, count(t, db, &models.LLMChatRecord{}))
		moved, err := s.AddLate(ctx)
		require.NoError(t, err)
		assert.EqualValues(t, 1, moved)
		assert.EqualValues(t, 3, requests())
		assert.Equal(t, map[string]int64{"shop1": 3}, repositoryRequests(t, db))
		assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
	})
}

func TestSeal_PriceChangeLeavesSealedDays_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		fixture(t, db)
		seal(t, sealService(db), sealDay)
		sealed := summaries(t, db)
		before := report(t, db)

		// The sealed records are still there, and are repriced.
		var price models.ModelPrice
		require.NoError(t, db.Where("model_name = ?", "gpt-4o").First(&price).Error)
		_, err := (&services.Service{DB: db}).UpdateModelPriceAndRecalculate(price.ID, "gpt-4o", "openai", 8e-5, 2e-5, 0, 0, "USD")
		require.NoError(t, err)
		var cost float64
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Select("cost").Where("id = 1").Scan(&cost).Error)
		require.InDelta(t, 60, cost, 1e-9)

		assert.Equal(t, sealed, summaries(t, db))
		after := report(t, db)
		const key = " gpt-4o 5 NULL"
		assert.Equal(t, before["2026-10-02"+key], after["2026-10-02"+key])
		assert.NotEqual(t, before["2026-10-03"+key], after["2026-10-03"+key], "days that are not sealed follow the price")
	})
}

func TestSeal_InFlightTransaction_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 5)
	ctx := context.Background()
	s := sealService(db)
	noon := sealDay.Add(12 * time.Hour)
	insert := func(tx *gorm.DB) uint {
		r := record(noon)
		require.NoError(t, tx.Create(&r).Error)
		return r.ID
	}
	open := func() *gorm.DB {
		tx := db.Begin()
		require.NoError(t, tx.Error)
		t.Cleanup(func() { tx.Rollback() })
		return tx
	}

	// Its record has a lower id than one that is there, and is committed
	// during the wait.
	tx := open()
	low := insert(tx)
	high := insert(db)
	require.Less(t, low, high)

	// One that is still open afterwards could commit such a record later.
	_, err := s.Settle(ctx)
	require.ErrorIs(t, err, ErrWriting)

	var later *gorm.DB
	s.wait = func(_ context.Context, d time.Duration) error {
		assert.Equal(t, 2*time.Minute, d)
		later = open()
		insert(later) // began after the wait did: its id is higher
		return tx.Commit().Error
	}
	through, err := s.Settle(ctx)
	require.NoError(t, err)
	assert.Equal(t, high, through.ThroughID)
	require.NoError(t, s.Seal(ctx, sealDay, through))
	key := "2026-10-02 gpt-4o 5 NULL"
	assert.EqualValues(t, 2, report(t, db)[key].Requests)

	require.NoError(t, later.Commit().Error)
	deleteSealed(t, db)
	assert.EqualValues(t, 1, count(t, db, &models.LLMChatRecord{}))
	moved, err := s.AddLate(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 1, moved)
	assert.EqualValues(t, 3, report(t, db)[key].Requests)
}

// Rows written in other zones are sealed on their UTC day.
func TestSeal_SQLiteZones(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	ctx := context.Background()
	s := sealService(db)
	east, west := time.FixedZone("", 13*3600), time.FixedZone("", -10*3600)
	for _, h := range []int{-25, -23, -1, 1, 6, 23, 25} {
		for user, zone := range []*time.Location{east, west} {
			r := record(sealDay.Add(time.Duration(h) * time.Hour).In(zone))
			r.UserID = uint(user)
			store(t, db, r)
		}
	}
	line := func(n int64) usage { return usage{Requests: n, Tokens: 150 * n, Cost: 30 * float64(n)} }
	want := map[string]usage{}
	for i, n := range []int64{1, 2, 3, 1} {
		day := sealDay.AddDate(0, 0, i-2).Format(time.DateOnly)
		want[day+" gpt-4o 0 NULL"], want[day+" gpt-4o 1 NULL"] = line(n), line(n)
	}
	require.Equal(t, want, report(t, db))

	cutoff := sealDay.AddDate(0, 0, 1)
	through, err := s.Settle(ctx)
	require.NoError(t, err)
	for i := range 3 {
		day, ok, err := s.NextUnsealed(ctx, cutoff)
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, sealDay.AddDate(0, 0, i-2), day)
		require.NoError(t, s.Seal(ctx, day, through))
	}
	day, ok, err := s.NextUnsealed(ctx, cutoff)
	require.NoError(t, err)
	assert.False(t, ok, day)
	assert.Equal(t, want, report(t, db))
	deleteSealed(t, db)
	assert.EqualValues(t, 2, count(t, db, &models.LLMChatRecord{}))
	assert.Equal(t, want, report(t, db))

	// Late ones too.
	store(t, db, record(sealDay.Add(30*time.Minute).In(west)), record(sealDay.Add(-30*time.Minute).In(east)))
	moved, err := s.AddLate(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 2, moved)
	want["2026-10-02 gpt-4o 5 NULL"], want["2026-10-01 gpt-4o 5 NULL"] = line(1), line(1)
	assert.Equal(t, want, report(t, db))
}

// The first and last time of a summary are the earliest and latest moment, not
// the first and last text on SQLite: +13 puts 05:00 UTC at 18:00, -10 puts 12:00
// at 02:00.
func TestSeal_FirstAndLastAcrossZones_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		at := func(hour, offset int) time.Time {
			return sealDay.Add(time.Duration(hour) * time.Hour).In(time.FixedZone("", offset*3600))
		}
		check := func(what string, requests int64, first, last int) {
			t.Helper()
			rows := summaries(t, db)
			require.Len(t, rows, 1, what)
			assert.Equal(t, requests, rows[0].Requests, what)
			assert.True(t, rows[0].FirstAt.Equal(at(first, 0)), "%s: first %s", what, rows[0].FirstAt)
			assert.True(t, rows[0].LastAt.Equal(at(last, 0)), "%s: last %s", what, rows[0].LastAt)
		}
		late := func(times ...time.Time) {
			t.Helper()
			for _, at := range times {
				store(t, db, record(at))
			}
			moved, err := s.AddLate(ctx)
			require.NoError(t, err)
			require.EqualValues(t, len(times), moved)
		}
		store(t, db, record(at(5, 13)), record(at(12, -10)))
		seal(t, s, sealDay)
		check("sealed", 2, 5, 12)
		late(at(20, -10))
		check("a later one", 3, 5, 20)
		late(at(3, 13))
		check("an earlier one", 4, 3, 20)
		late(at(6, 13), at(11, -10))
		check("two between", 6, 3, 20)

		// A range that cuts the day has it when it has its last record.
		rest := reportOf(t, db, at(18, 0), at(24, 0))
		assert.EqualValues(t, 6, rest["2026-10-02 gpt-4o 5 NULL"].Requests)
		assert.Empty(t, reportOf(t, db, at(0, 0), at(18, 0)))
	})
}

// SQLite has one writer at a time. The reads that take long must not keep the
// others waiting: the sum of a day, its count, and the searches for records of
// days that are passed over and for late ones.
func TestSeal_WritersGoOn(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s := sealService(db)
	store(t, db, record(sealDay.Add(time.Hour)))
	reads := []string{"utc_day", "vcs_repository_id IS NOT NULL", "SELECT count(*) FROM `llm_chat_records`", "time_stamp IS NOT NULL", "NOT EXISTS"}
	var during []string
	require.NoError(t, db.Callback().Query().After("*").Register("test:write", func(tx *gorm.DB) {
		for _, read := range reads {
			if strings.Contains(tx.Statement.SQL.String(), read) && !slices.Contains(during, read) {
				during = append(during, read)
				// The connection waits 10 s for the write lock, then fails.
				r := record(sealDay.AddDate(0, 0, 1))
				assert.NoError(t, db.Create(&r).Error, read)
			}
		}
	}))
	seal(t, s, sealDay)
	store(t, db, record(sealDay.Add(time.Hour)))
	moved, err := s.AddLate(context.Background())
	require.NoError(t, err)
	assert.EqualValues(t, 1, moved)
	assert.Equal(t, reads, during)
}

func TestSeal_OldestFirst_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		cutoff := sealDay.AddDate(0, 0, 1)
		_, ok, err := s.NextUnsealed(ctx, cutoff)
		require.NoError(t, err)
		assert.False(t, ok, "no records")

		// The last moment of the day before, no time at all, and NULL.
		store(t, db, record(sealDay.Add(-time.Microsecond)), record(sealDay.Add(time.Hour)), record(time.Time{}), record(sealDay))
		require.NoError(t, db.Exec("UPDATE llm_chat_records SET time_stamp = NULL WHERE id = 4").Error)
		before := reportOf(t, db, time.Time{}, cutoff)
		days := []time.Time{{}, sealDay.AddDate(0, 0, -1), sealDay}
		require.Len(t, before, len(days))

		through, err := s.Settle(ctx)
		require.NoError(t, err)
		require.ErrorIs(t, s.Seal(ctx, sealDay, through), ErrOutOfOrder)
		assert.Zero(t, count(t, db, &models.UsageDailyState{}))

		_, ok, err = s.NextUnsealed(ctx, time.Time{}.Add(23*time.Hour))
		require.NoError(t, err)
		assert.False(t, ok, "a day that has not ended by the cutoff")
		var sealed []time.Time
		for {
			day, ok, err := s.NextUnsealed(ctx, cutoff)
			require.NoError(t, err)
			if !ok {
				break
			}
			require.NoError(t, s.Seal(ctx, day, through))
			sealed = append(sealed, day)
			require.LessOrEqual(t, len(sealed), 3)
		}
		assert.Equal(t, days, sealed)
		assert.Equal(t, before, reportOf(t, db, time.Time{}, cutoff))
		deleteSealed(t, db)
		assert.EqualValues(t, 1, count(t, db, &models.LLMChatRecord{}), "the one without a time")
		assert.Equal(t, before, reportOf(t, db, time.Time{}, cutoff))
		require.ErrorIs(t, s.Seal(ctx, sealDay.AddDate(0, 0, -3), through), ErrOutOfOrder)
	})
}

// The days are dates, which the time zone of a Postgres session must not shift.
func TestSeal_SessionTimeZone_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 2)
	// One connection, so that every query runs in the zone set on it.
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	require.NoError(t, db.Exec("SET TIME ZONE 'Pacific/Auckland'").Error)
	ctx := context.Background()
	s := sealService(db)
	fixture(t, db)
	next, end := sealDay.AddDate(0, 0, 1), sealDay.AddDate(0, 0, 2)
	ranges := [][2]time.Time{{sealDay, next}, {next, end}, {sealDay, end}, {}}
	reports := func() (out []map[string]usage) {
		for _, r := range ranges {
			out = append(out, reportOf(t, db, r[0], r[1]))
		}
		return out
	}
	before := reports()

	through, err := s.Settle(ctx)
	require.NoError(t, err)
	require.ErrorIs(t, s.Seal(ctx, next, through), ErrOutOfOrder)
	require.NoError(t, s.Seal(ctx, sealDay, through))
	assert.Equal(t, before, reports(), "one day sealed")
	require.NoError(t, s.Seal(ctx, next, through))
	deleteSealed(t, db)
	assert.Zero(t, count(t, db, &models.LLMChatRecord{}))
	assert.Equal(t, before, reports(), "both sealed, records deleted")

	store(t, db, record(sealDay.Add(time.Hour)), record(next.Add(23*time.Hour)))
	moved, err := s.AddLate(ctx)
	require.NoError(t, err)
	assert.EqualValues(t, 2, moved)
	var days []string
	require.NoError(t, db.Model(&models.UsageDaily{}).Distinct("day::text").Order("1").Pluck("day::text", &days).Error)
	assert.Equal(t, []string{"2026-10-02", "2026-10-03"}, days)
}

// Settle stops when its context ends.
func TestSettle_Cancelled(t *testing.T) {
	s := New(pgtest.OpenSQLite(t), performance(35))
	s.wait = func(ctx context.Context, d time.Duration) error {
		ctx, cancel := context.WithCancel(ctx)
		cancel()
		return sleep(ctx, d)
	}
	_, err := s.Settle(context.Background())
	require.ErrorIs(t, err, context.Canceled)
}

// After a failover to a standby that missed the last commits, Postgres gives
// their ids out again. A record of an unsealed day that gets the id of one that
// AddLate has found is not late: it stays, and its day can be sealed.
func TestSeal_LateIDGivenOutAgain_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		next := sealDay.AddDate(0, 0, 1)
		store(t, db, record(sealDay.Add(time.Hour)))
		seal(t, s, sealDay)
		deleteSealed(t, db)
		lost, late, recent := inRepository(t, db, 1, record(sealDay.Add(2*time.Hour))), inRepository(t, db, 2, record(sealDay.Add(3*time.Hour))), inRepository(t, db, 3, record(next.Add(time.Hour)))
		require.NoError(t, db.Create(&lost).Error)
		require.NoError(t, db.Create(&late).Error)

		var failover sync.Once
		require.NoError(t, db.Callback().Query().After("*").Register("test:failover", func(tx *gorm.DB) {
			if !strings.Contains(tx.Statement.SQL.String(), "NOT EXISTS") {
				return
			}
			failover.Do(func() {
				assert.Len(t, *tx.Statement.Dest.(*[]uint), 2)
				assert.NoError(t, db.Unscoped().Delete(&lost).Error)
				recent.ID = lost.ID
				assert.NoError(t, db.Create(&recent).Error)
			})
		}))
		moved, err := s.AddLate(ctx)
		require.NoError(t, err)
		assert.EqualValues(t, 1, moved)
		var left []uint
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Pluck("id", &left).Error)
		assert.Equal(t, []uint{recent.ID}, left)
		want := map[string]usage{
			"2026-10-02 gpt-4o 5 NULL": {Requests: 2, Tokens: 300, Cost: 60},
			"2026-10-03 gpt-4o 5 NULL": {Requests: 1, Tokens: 150, Cost: 30},
		}
		assert.Equal(t, want, report(t, db))
		repositories := map[string]int64{"shop2": 1, "shop3": 1}
		assert.Equal(t, repositories, repositoryRequests(t, db))
		seal(t, s, next)
		assert.Equal(t, want, report(t, db))
		assert.Equal(t, repositories, repositoryRequests(t, db))
	})
}
