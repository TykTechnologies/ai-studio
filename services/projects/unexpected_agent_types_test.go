package projects

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The search for unexpected calls reads the index on them, not every call of
// the window.
func TestUnexpectedCalls_UseTheirIndex_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, engine pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))
		now := time.Now().UTC()
		var calls []models.LLMChatRecord
		for i := range 3000 {
			project, flag := uint(i%50+1), models.AgentTypeMismatch("")
			if i%500 == 0 {
				flag = models.AgentTypeMismatchUnexpected
			}
			calls = append(calls, models.LLMChatRecord{ProjectID: &project, TimeStamp: now.Add(-time.Duration(i) * time.Second), InteractionType: models.ProxyInteraction,
				AnalyticsIdentity: models.AnalyticsIdentity{AgentTypeID: "codex"}, AgentCall: models.AgentCall{AgentTypeMismatch: flag}})
		}
		require.NoError(t, db.CreateInBatches(calls, 100).Error)
		require.NoError(t, db.Exec("ANALYZE llm_chat_records").Error)

		// With the parameters bound, as the job runs it.
		var ids []uint
		query := unexpectedCalls(db.Session(&gorm.Session{DryRun: true}), now.Add(-24*time.Hour), now.Add(time.Second)).
			Where("project_id IN ?", []uint{1, 2, 3}).Distinct().Pluck("project_id", &ids).Statement
		assert.Contains(t, query.SQL.String(), models.UnexpectedAgentTypeSQL, "a plan Postgres reuses for all parameters can't use the index otherwise")
		explain := "EXPLAIN "
		if engine != pgtest.Postgres {
			explain = "EXPLAIN QUERY PLAN "
		}
		conn, err := db.DB()
		require.NoError(t, err)
		rows, err := conn.Query(explain+query.SQL.String(), query.Vars...)
		require.NoError(t, err)
		defer rows.Close()
		columns, err := rows.Columns()
		require.NoError(t, err)
		var plan []string
		for rows.Next() {
			line := make([]any, len(columns))
			for i := range line {
				line[i] = new(string)
			}
			require.NoError(t, rows.Scan(line...))
			plan = append(plan, *line[len(line)-1].(*string))
		}
		require.NoError(t, rows.Err())
		assert.Contains(t, strings.Join(plan, "\n"), models.ChatRecordUnexpectedAgentTypeIndex)
	})
}
