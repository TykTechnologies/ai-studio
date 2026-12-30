package retention

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The totals per repository are the same from the calls, from the summary, once
// the calls are deleted and with late ones, also when several replicas do it.
func TestSeal_Repositories_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := sealService(db)
		url := func(i uint) string { return fmt.Sprint("https://github.com/acme/shop", i) }
		for i := uint(1); i <= 3; i++ {
			require.NoError(t, db.Create(&models.VCSRepository{ID: i, Type: "git", URL: url(i)}).Error)
		}
		call := func(day int, repository uint, change ...func(*models.LLMChatRecord)) models.LLMChatRecord {
			r := record(sealDay.AddDate(0, 0, day).Add(23*time.Hour + 59*time.Minute))
			r.SessionID, r.CacheReadPromptTokens, r.CacheWritePromptTokens, r.CacheWrite1hPromptTokens = "s", 9, 8, 7
			if repository != 0 {
				r.VCSRepositoryID, r.VCSRevision = &repository, "a1"
			}
			for _, c := range change {
				c(&r)
			}
			return r
		}
		euro := func(r *models.LLMChatRecord) { r.Currency, r.Name, r.Cost = "EUR", "other", 50 }
		judge := func(r *models.LLMChatRecord) { r.InteractionType = models.GuardrailJudgeInteraction }
		store(t, db, call(0, 1), call(0, 1), call(0, 1, euro), call(0, 2), call(0, 1, judge), call(0, 0), call(1, 1), call(2, 3))
		report := func() []models.RepositoryUsage {
			t.Helper()
			rows, err := models.RepositoryUsages(db, sealDay, sealDay.AddDate(0, 0, 3), 100)
			require.NoError(t, err)
			return rows
		}
		revision := "a1"
		lookup := func(i uint) models.RevisionUsage {
			t.Helper()
			u, err := models.UsageOfRevision(db, url(i), &revision, 10)
			require.NoError(t, err)
			return u
		}
		before := report()
		require.Len(t, before, 4)
		assert.False(t, lookup(1).Purged)

		through, err := s.Settle(ctx)
		require.NoError(t, err)
		for day := range 2 {
			for _, err := range pgtest.Concurrently(3, func(int) error { return s.Seal(ctx, sealDay.AddDate(0, 0, day), through) }) {
				require.NoError(t, err)
			}
		}
		assert.Equal(t, before, report(), "sealed")
		assert.EqualValues(t, 4, count(t, db, &models.RepositoryUsageDaily{}), "two repositories, two currencies and two days")
		deleteSealed(t, db)
		assert.Equal(t, before, report(), "deleted")
		assert.True(t, lookup(1).Purged)
		assert.Empty(t, lookup(1).Usage)
		assert.False(t, lookup(3).Purged)

		// The summary keeps the repositories, the unsealed calls theirs.
		_, err = models.PruneVCSRepositories(db, time.Now().Add(time.Hour), nil)
		require.NoError(t, err)
		assert.EqualValues(t, 3, count(t, db, &models.VCSRepository{}))

		// Late calls: for a sum that is there, for a new one, and for none.
		store(t, db, call(0, 1), call(1, 3), call(0, 1, judge), call(1, 0))
		for _, err := range pgtest.Concurrently(3, func(int) error { _, err := s.AddLate(ctx); return err }) {
			require.NoError(t, err)
		}
		late := map[string]int64{}
		for _, r := range report() {
			late[r.URL+" "+r.Currency] = r.Requests
			assert.Equal(t, r.Requests*9, r.CacheReadPromptTokens)
			assert.Equal(t, r.Requests*8, r.CacheWritePromptTokens)
			assert.Equal(t, r.Requests*7, r.CacheWrite1hPromptTokens)
			assert.Equal(t, r.Requests*150, r.TotalTokens)
		}
		assert.Equal(t, map[string]int64{url(1) + " USD": 4, url(1) + " EUR": 1, url(2) + " USD": 1, url(3) + " USD": 2}, late)
		assert.EqualValues(t, 1, count(t, db, &models.LLMChatRecord{}))
	})
}
