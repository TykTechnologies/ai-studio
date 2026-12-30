package toolrules

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The next pass of the retention removes what a shorter one no longer keeps.
func TestSaveRetention_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		tables(t, db)
		now := time.Now().UTC()
		oldest, err := Oldest(db)
		require.NoError(t, err)
		assert.Nil(t, oldest)

		for _, days := range []int{-1, 0, MaxRetentionDays + 1} {
			_, _, err := SaveRetention(db, days)
			assert.ErrorIs(t, err, ErrRetention, days)
		}
		days, err := models.ToolDecisionRetentionDays(db)
		require.NoError(t, err)
		assert.Equal(t, 30, days, "nothing was saved")

		if e == pgtest.Postgres {
			// A day of a time when Studio ran already.
			day := now.Truncate(24*time.Hour).AddDate(0, 0, -5)
			require.NoError(t, db.Exec("CREATE TABLE tool_decisions_"+day.Format("p20060102")+" PARTITION OF tool_decisions FOR VALUES FROM ('"+
				day.Format(time.RFC3339)+"') TO ('"+day.AddDate(0, 0, 1).Format(time.RFC3339)+"')").Error)
		}
		old := now.AddDate(0, 0, -5)
		saved, err := models.SaveToolDecisions(db, []*models.ToolDecision{{DecisionID: "old-0000000000000", DecidedAt: old, AgentType: "codex", ToolKind: "shell"},
			{DecisionID: "new-0000000000000", DecidedAt: now, AgentType: "codex", ToolKind: "shell"}}, now)
		require.NoError(t, err)
		require.Equal(t, 2, saved.Stored)
		oldest, err = Oldest(db)
		require.NoError(t, err)
		assert.WithinDuration(t, old, *oldest, time.Millisecond)

		before, after, err := SaveRetention(db, 1)
		require.NoError(t, err)
		assert.Equal(t, 30, before.RetentionDays, "the default")
		assert.Equal(t, 1, after.RetentionDays)
		if e == pgtest.Postgres {
			tables(t, db)
		} else {
			require.NoError(t, sweep(context.Background(), db, now))
		}
		var left []string
		require.NoError(t, db.Model(&models.ToolDecision{}).Pluck("decision_id", &left).Error)
		assert.Equal(t, []string{"new-0000000000000"}, left)

		before, after, err = SaveRetention(db, MaxRetentionDays)
		require.NoError(t, err)
		assert.Equal(t, 1, before.RetentionDays)
		assert.Equal(t, MaxRetentionDays, after.RetentionDays)
		days, err = models.ToolDecisionRetentionDays(db)
		require.NoError(t, err)
		assert.Equal(t, MaxRetentionDays, days)

		require.NoError(t, db.Model(&models.ToolDecisionSettings{ID: 1}).Update("retention_days", 0).Error)
		before, _, err = SaveRetention(db, 2)
		require.NoError(t, err)
		assert.Equal(t, 30, before.RetentionDays, "what was in effect")
	})
}
