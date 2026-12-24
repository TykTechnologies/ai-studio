package ledger

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestReportClassifier_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
		today := now.Truncate(24 * time.Hour)
		f, draft := fork(t, db, "ours")
		below := func(key, parent string) TaxonomyCategory {
			return TaxonomyCategory{Key: key, Name: key, Parent: parent}
		}
		saved, err := SaveDraft(db, f.ID, draft.UpdatedAt, append(draft.Categories, below("review", "user_input"),
			below("review.security", "review"), below("praise", "answer"), below("photo", "user_input.attachment")))
		require.NoError(t, err)
		ours, err := Publish(db, f.ID, saved.UpdatedAt, 0)
		require.NoError(t, err)
		ids := byKey(ours.Categories)

		llm := func(name string, vendor models.Vendor, model string, score int, active bool, namespace string) uint {
			l := models.LLM{Name: name, Vendor: vendor, DefaultModel: model, PrivacyScore: score, Active: active, Namespace: namespace}
			require.NoError(t, db.Create(&l).Error)
			if !active {
				require.NoError(t, db.Model(&l).Update("active", false).Error)
			}
			return l.ID
		}
		open := llm("Open", models.ANTHROPIC, "m", 0, true, "")
		secret := llm("Secret", models.ANTHROPIC, "m", 90, true, "")
		low := llm("A low one", models.OPENAI, "gpt-6-luna", 50, true, "")
		high := llm("B high one", models.OPENAI, "gpt-6-luna", 100, true, "")
		llm("In a namespace", models.OPENAI, "gpt-6-luna", 100, true, "eu")
		llm("Off", models.OPENAI, "gpt-6-luna", 100, false, "")

		report := func() ClassifierReport {
			t.Helper()
			r, err := ReportClassifier(db, now)
			require.NoError(t, err)
			require.Len(t, r.LLMs, 2, "active, in no namespace, and a decision model")
			assert.Equal(t, []uint{low, high}, []uint{r.LLMs[0].ID, r.LLMs[1].ID})
			assert.Equal(t, []string{"Open"}, r.UnscoredLLMs)
			return r
		}
		r := report()
		assert.Zero(t, r.RecordedBlocks)
		assert.Nil(t, r.LLMs[0].Cost, "no price")
		assert.Empty(t, r.Usage)

		rows := func(day time.Time, llm uint, category contextledger.CategoryID, blocks, bytes int64) {
			require.NoError(t, db.Create(&models.LedgerDailyRollup{Day: day, UserID: 1, AppID: 1, LLMID: llm, Model: "m", CategoryID: category,
				Currency: "USD", LedgerAmounts: models.LedgerAmounts{Blocks: blocks, Bytes: bytes}}).Error)
		}
		rows(today, open, contextledger.CategoryUserInput, 10, 4000)
		rows(today.AddDate(0, 0, -6), secret, contextledger.CategoryUserInput, 100, 100*1_000_000)
		rows(today.AddDate(0, 0, -7), open, contextledger.CategoryUserInput, 1000, 1000) // too old
		rows(today, open, ids["review.security"].ID, 5, 2000)
		rows(today, open, contextledger.CategoryAttachment, 7, 700)
		rows(today, open, contextledger.CategoryAnswer, 7, 700)
		rows(today, open, contextledger.CategoryShell, 7, 700)
		rows(today, open, contextledger.CategoryNone, 0, 0)

		// The starter taxonomy has nothing to ask about blocks that were placed.
		r = report()
		assert.EqualValues(t, 136, r.RecordedBlocks)
		assert.Zero(t, r.LLMs[1].Blocks)

		rows(today, open, contextledger.CategoryUnclassified, 1, 400)
		rows(today, open, contextledger.CategoryNotAttempted, 2, 800)
		rows(today, secret, contextledger.CategoryPrivacy, 3, 1200)
		require.NoError(t, db.Create(&models.ModelPrice{ModelName: "gpt-6-luna", Vendor: string(models.OPENAI), CPIT: 0.000001, Currency: "EUR"}).Error)
		r = report()
		assert.EqualValues(t, []int64{142, 3, 2}, []int64{r.RecordedBlocks, r.PrivacyBlocks, r.NotAttemptedBlocks})
		assert.EqualValues(t, []int64{3, 6}, []int64{r.LLMs[0].Blocks, r.LLMs[1].Blocks}, "blocks that were not placed, by privacy score")

		sample := 0.5
		_, _, err = Save(db, true, 1, Optional{TaxonomyVersionID: &ours.ID, ClassifierLLMID: &low, ClassifierSample: &sample})
		require.NoError(t, err)
		r = report()
		assert.EqualValues(t, 3+10+5, r.LLMs[0].Blocks, "those of user input and below, not of answers and attachments")
		assert.EqualValues(t, 6+10+5+100, r.LLMs[1].Blocks)
		a, err := newAsks(db, ours.ID)
		require.NoError(t, err)
		unplaced, _ := a.about(contextledger.CategoryUnclassified)
		userInput, _ := a.about(contextledger.CategoryUserInput)
		assert.Greater(t, unplaced, userInput)
		require.NotNil(t, r.LLMs[0].Cost)
		assert.Equal(t, "EUR", r.LLMs[0].Currency)
		assert.InDelta(t, float64(3*(unplaced+100)+15*(userInput+100))/1e6, *r.LLMs[0].Cost, 1e-9)
		assert.InDelta(t, float64(6*(unplaced+100)+15*(userInput+100)+100*(userInput+1024))/1e6, *r.LLMs[1].Cost, 1e-9, "at most 4 KB of a block")

		call := func(llm uint, at time.Time, kind models.InteractionType, cost float64) {
			require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: llm, TimeStamp: at, InteractionType: kind, Cost: cost, Currency: "EUR"}).Error)
		}
		call(low, now, models.ContextClassifierInteraction, 5000)
		call(low, today.AddDate(0, 0, -6), models.ContextClassifierInteraction, 2500)
		call(low, today.AddDate(0, 0, -7), models.ContextClassifierInteraction, 10000)
		call(low, now, models.ProxyInteraction, 10000)
		call(high, now, models.ContextClassifierInteraction, 10000)
		assert.Equal(t, []ClassifierUsage{{Currency: "EUR", Calls: 2, Cost: 0.75}}, report().Usage)
	})
}
