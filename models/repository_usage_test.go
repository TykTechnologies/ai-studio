package models_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What a session used in two repositories, with the sub-agent it started, adds
// up to the session's own total, however it is looked up.
func TestUsageOfRevision_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeRepositories(t, db, 1, 3, sessionT0)
		priced := func(r *models.LLMChatRecord, cost float64, currency string) *models.LLMChatRecord {
			r.Cost, r.Currency, r.CacheReadPromptTokens, r.CacheWritePromptTokens = cost, currency, 3, 4
			reasoning := 2
			r.ReasoningTokens = &reasoning
			return r
		}
		child := priced(vcsCall(2, "child", 1, "a", 2), 300, "USD")
		child.ParentSessionID = "main"
		judge := vcsCall(2, "main", 1, "a", 3)
		judge.InteractionType = models.GuardrailJudgeInteraction
		erased := vcsCall(2, "main", 1, "a", 4)
		erased.DeletedAt = gorm.DeletedAt{Time: sessionT0, Valid: true}
		storeCalls(t, db, priced(vcsCall(2, "main", 1, "a", 0), 100, "USD"), priced(vcsCall(2, "main", 2, "b", 1), 200, "EUR"), child, judge, erased,
			vcsCall(2, "other", 1, "b", 5), vcsCall(2, "other", 1, "", 6), vcsCall(3, "none", 0, "", 7))
		require.NoError(t, db.Create(vcsCall(0, "", 1, "c", 8)).Error, "a call without a session")
		main, other := sessionUnit(t, db, 1, 2, "main").ID, sessionUnit(t, db, 1, 2, "other").ID
		sub := sessionUnit(t, db, 1, 2, "child").ID

		revision := func(s string) *string { return &s }
		of := func(repository uint, rev *string) models.RevisionUsage {
			t.Helper()
			u, err := models.UsageOfRevision(db, fmt.Sprint(shop, repository), rev, 100)
			require.NoError(t, err)
			return u
		}
		session, err := models.SessionUsages(db, []uint{main})
		require.NoError(t, err)
		require.Len(t, session, 2)
		first, second := of(1, revision("a")), of(2, nil)
		assert.ElementsMatch(t, []uint{main, sub}, first.Sessions)
		assert.Equal(t, []uint{main}, second.Sessions)
		require.Len(t, first.Usage, 1)
		require.Len(t, second.Usage, 1)
		parts := []models.SessionUsage{second.Usage[0], first.Usage[0]} // EUR, USD
		for i := range parts {
			parts[i].WorkUnitID = main
		}
		assert.Equal(t, session, parts)
		assert.EqualValues(t, 2, first.Usage[0].Calls)
		assert.InDelta(t, 400, first.Usage[0].Cost, 1e-9)

		assert.Equal(t, []uint{other}, of(1, revision("b")).Sessions)
		assert.Equal(t, []uint{other}, of(1, revision("")).Sessions, "named none")
		noSession := of(1, revision("c"))
		assert.Empty(t, noSession.Sessions)
		assert.EqualValues(t, 1, noSession.Usage[0].Calls)
		assert.EqualValues(t, 5, of(1, nil).Usage[0].Calls)
		for _, u := range []models.RevisionUsage{of(1, revision("x")), of(3, nil), of(99, nil)} {
			assert.Empty(t, u.Usage)
			assert.Empty(t, u.Sessions)
			assert.False(t, u.Purged)
		}
		limited, err := models.UsageOfRevision(db, shop+"1", nil, 1)
		require.NoError(t, err)
		assert.Len(t, limited.Sessions, 1)
		assert.True(t, limited.MoreSessions)
		assert.False(t, of(1, nil).MoreSessions)

		require.NoError(t, db.Create(&models.RepositoryUsageDaily{Day: sessionT0.AddDate(0, 0, -9), RepositoryID: 2, Currency: "USD"}).Error)
		assert.True(t, of(2, nil).Purged)
		assert.False(t, of(1, nil).Purged)
		assert.False(t, of(99, nil).Purged)

		// Any could be in the sum of others, also one that is not stored any more.
		require.NoError(t, db.Create(&models.RepositoryUsageDaily{Day: sessionT0.AddDate(0, 0, -9), RepositoryID: models.OtherRepositories, Currency: "USD"}).Error)
		assert.True(t, of(1, nil).Purged)
		assert.True(t, of(99, nil).Purged)
	})
}

// A sub-agent's session that named its parent late can be older than it.
func TestSessionsStartedAt_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeCalls(t, db, sessionCall(1, 2, "main", "", 0))
		storeCalls(t, db, sessionCall(1, 2, "child", "", -7200))
		storeCalls(t, db, sessionCall(1, 2, "child", "main", 60))
		storeCalls(t, db, sessionCall(1, 2, "unrelated", "", -9000))
		main := sessionUnit(t, db, 1, 2, "main")
		require.True(t, main.StartedAt.After(sessionT0.Add(-7200*time.Second)), "else this shows nothing")
		at, err := models.SessionsStartedAt(db, []uint{main.ID})
		require.NoError(t, err)
		assert.True(t, sessionT0.Add(-7200*time.Second).Equal(at), at)
		// SQLite stores the zone of the writer, and the text of this one is later.
		early := sessionT0.Add(-3 * time.Hour).In(time.FixedZone("", 14*3600))
		require.NoError(t, db.Exec("UPDATE work_units SET started_at = ? WHERE id = ?", early, main.ID).Error)
		at, err = models.SessionsStartedAt(db, []uint{main.ID})
		require.NoError(t, err)
		assert.True(t, early.Equal(at), at)
		at, err = models.SessionsStartedAt(db, []uint{99})
		require.NoError(t, err)
		assert.True(t, at.IsZero())
	})
}

func usageSum(t *testing.T, db *gorm.DB) (requests int64, cost float64) {
	t.Helper()
	var sum struct {
		Requests int64
		Cost     float64
	}
	require.NoError(t, db.Model(&models.RepositoryUsageDaily{}).Select("SUM(requests) AS requests, SUM(cost) AS cost").Scan(&sum).Error)
	return sum.Requests, sum.Cost
}

// A day keeps a limited number of repositories apart, those that cost most, and
// adds up the others, so that totals stay right. One that is kept stays kept.
func TestAddRepositoryUsage_Limit_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		const most, gone = uint(models.MaxDailyRepositories), 4_000_000
		storeRepositories(t, db, 1, most+3, sessionT0)
		day := time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
		var rows []models.RepositoryUsageDaily
		row := func(day time.Time, id uint, currency string, cost float64) models.RepositoryUsageDaily {
			return models.RepositoryUsageDaily{Day: day, RepositoryID: id, Currency: currency, Requests: 1, PromptTokens: 2, Cost: cost}
		}
		add := func(rows ...models.RepositoryUsageDaily) {
			t.Helper()
			require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
				require.NoError(t, tx.Exec("UPDATE vcs_repositories SET type = 'git' WHERE id = 1").Error) // a write first, on SQLite
				return models.AddRepositoryUsage(tx, rows)
			}))
		}
		get := func(day time.Time, id uint) (out []models.RepositoryUsageDaily) {
			t.Helper()
			require.NoError(t, db.Where("day = ? AND repository_id = ?", day, id).Order("currency").Find(&out).Error)
			for i := range out {
				out[i].Day = out[i].Day.UTC()
			}
			return out
		}
		for id := uint(1); id <= most+2; id++ {
			rows = append(rows, row(day, id, "USD", float64(id)))
		}
		rows = append(rows, row(day, most, "EUR", 5), row(day, gone, "USD", 1e6), row(day.AddDate(0, 0, 1), 1, "USD", 1))
		add(rows...)
		other := func(requests int64, cost float64) []models.RepositoryUsageDaily {
			return []models.RepositoryUsageDaily{{Day: day, RepositoryID: models.OtherRepositories, Currency: "USD", Requests: requests, PromptTokens: 2 * requests, Cost: cost}}
		}
		assert.Equal(t, other(3, 1e6+1+2), get(day, models.OtherRepositories), "the two cheapest, and one that is not stored any more")
		assert.Empty(t, get(day, 2))
		assert.Len(t, get(day, 3), 1)
		assert.Len(t, get(day, most), 2, "each currency")
		assert.Len(t, get(day.AddDate(0, 0, 1), 1), 1, "another day")

		// Late calls: a new repository costs more, but the stored ones stay.
		add(row(day, 3, "USD", 10), row(day, most+3, "USD", 1e7), row(day, most+3, "EUR", 7))
		assert.Equal(t, 13.0, get(day, 3)[0].Cost)
		assert.Empty(t, get(day, most+3))
		assert.Equal(t, append([]models.RepositoryUsageDaily{{Day: day, Currency: "EUR", Requests: 1, PromptTokens: 2, Cost: 7}}, other(4, 1e7+1e6+3)...), get(day, 0))

		requests, cost := usageSum(t, db)
		assert.EqualValues(t, most+2+3+3, requests)
		n := float64(most + 2)
		assert.InDelta(t, n*(n+1)/2+5+1e6+1+10+1e7+7, cost, 1e-3)
	})
}

// Currencies that begin alike stay apart, in the report and in the daily sums.
func TestRepositoryUsage_LongCurrency_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeRepositories(t, db, 1, 1, sessionT0)
		var want []string
		for i, currency := range []string{"company credits A", "company credits B", "кредиты", ""} {
			r := vcsCall(2, "s", 1, "a", i)
			r.Currency = currency
			require.NoError(t, db.Create(r).Error)
			want = append(want, models.ShortCurrency(currency))
		}
		day := models.UTCDay(sessionT0)
		live, err := models.RepositoryUsages(db, day, day.AddDate(0, 0, 1), 10)
		require.NoError(t, err)
		var currencies []string
		for _, r := range live {
			currencies = append(currencies, r.Currency)
		}
		assert.ElementsMatch(t, []string{"company credits A", "company credits B", "кредиты", "USD"}, currencies)

		sums, err := models.SummariseRepositories(db)
		require.NoError(t, err)
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return models.AddRepositoryUsage(tx, sums) }))
		var stored []string
		require.NoError(t, db.Model(&models.RepositoryUsageDaily{}).Pluck("currency", &stored).Error)
		assert.ElementsMatch(t, want, stored)

		// A report over both kinds of days has one row for each, with its name, as
		// long as there was a price in it.
		for _, currency := range []string{"company credits A", "company credits B", "кредиты", "EUR"} {
			price := &models.ModelPrice{ModelName: currency, Vendor: "v", Currency: currency}
			require.NoError(t, db.Create(price).Error)
			require.NoError(t, db.Delete(price).Error)
		}
		require.NoError(t, db.Create(&models.UsageDailyState{Day: day, SealedAt: day}).Error)
		next := vcsCall(2, "s", 1, "a", 24*3600)
		next.Currency = "company credits A"
		require.NoError(t, db.Create(next).Error)
		both, err := models.RepositoryUsages(db, day, day.AddDate(0, 0, 2), 10)
		require.NoError(t, err)
		requests := map[string]int64{}
		for _, r := range both {
			requests[r.Currency] += r.Requests
		}
		assert.Len(t, both, 4)
		assert.Equal(t, map[string]int64{"company credits A": 2, "company credits B": 1, "кредиты": 1, "USD": 1}, requests)
	})
}

// The report has what is deleted by now from the daily sums, and the rest from
// the calls. What is not kept apart has no address.
func TestRepositoryUsages_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		storeRepositories(t, db, 1, 2, sessionT0)
		day := models.UTCDay(sessionT0)
		require.NoError(t, db.Create(&models.UsageDailyState{Day: day.AddDate(0, 0, -1), SealedAt: day}).Error)
		for _, r := range []models.RepositoryUsageDaily{
			{Day: day.AddDate(0, 0, -1), RepositoryID: 1, Currency: "USD", Requests: 5, TotalTokens: 50, Cost: 7},
			{Day: day.AddDate(0, 0, -1), RepositoryID: models.OtherRepositories, Currency: "USD", Requests: 2, Cost: 3},
			{Day: day.AddDate(0, 0, -2), RepositoryID: 2, Currency: "USD", Requests: 1, Cost: 1},
		} {
			require.NoError(t, db.Create(&r).Error)
		}
		gone := vcsCall(2, "s", 77, "a", 1)
		judge := vcsCall(2, "s", 1, "a", 2)
		judge.InteractionType = models.GuardrailJudgeInteraction
		old := vcsCall(2, "s", 1, "a", -24*3600) // counted in the daily sum
		euro := vcsCall(2, "s", 2, "a", 3)
		euro.Currency = "EUR"
		for _, r := range []*models.LLMChatRecord{vcsCall(2, "s", 1, "a", 0), gone, judge, old, euro, vcsCall(2, "s", 0, "", 4)} {
			require.NoError(t, db.Create(r).Error)
		}
		type line struct {
			url, currency string
			requests      int64
			tokens        int64
			cost          float64
		}
		report := func(from, to time.Time, limit int) (out []line) {
			t.Helper()
			rows, err := models.RepositoryUsages(db, from, to, limit)
			require.NoError(t, err)
			for _, r := range rows {
				out = append(out, line{r.URL, r.Currency, r.Requests, r.TotalTokens, r.Cost})
			}
			return out
		}
		tomorrow := day.AddDate(0, 0, 1)
		all := []line{{shop + "1", "USD", 6, 65, 10007}, {"", "USD", 3, 15, 10003}, {shop + "2", "EUR", 1, 15, 10000}}
		assert.Equal(t, all, report(day.AddDate(0, 0, -1), tomorrow, 100))
		assert.Equal(t, all[:2], report(day.AddDate(0, 0, -1), tomorrow, 2))
		assert.Equal(t, append(all, line{shop + "2", "USD", 1, 0, 1}), report(day.AddDate(0, 0, -2), tomorrow, 100))
		assert.Equal(t, []line{{shop + "1", "USD", 5, 50, 7}, {"", "USD", 2, 0, 3}}, report(day.AddDate(0, 0, -1), day, 100))
		assert.Empty(t, report(tomorrow, tomorrow.AddDate(0, 0, 1), 100))
	})
}
