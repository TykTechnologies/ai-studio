package models_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A session's calls are read from ChatRecordSessionIndex when the query
// repeats the index's own condition. With only session_id = <parameter>,
// SQLite and a generic Postgres plan cannot tell that the parameter is not
// empty, and read the whole table.
func TestChatRecordSessionIndex_NeedsItsConditionInTheQuery(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))

		const bare = "SELECT id FROM llm_chat_records WHERE session_id = $1 ORDER BY time_stamp"
		const full = "SELECT id FROM llm_chat_records WHERE session_id = $1 AND session_id <> '' ORDER BY time_stamp"
		for query, uses := range map[string]bool{bare: false, full: true} {
			var text string
			if db.Dialector.Name() == "postgres" {
				require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
					var plan []string
					for _, s := range []string{
						"SET LOCAL plan_cache_mode = force_generic_plan",
						"SET LOCAL enable_seqscan = off",
						"PREPARE session_calls (text) AS " + query,
					} {
						if err := tx.Exec(s).Error; err != nil {
							return err
						}
					}
					if err := tx.Raw("EXPLAIN EXECUTE session_calls ('s1')").Scan(&plan).Error; err != nil {
						return err
					}
					text = strings.Join(plan, "\n")
					return tx.Exec("DEALLOCATE session_calls").Error
				}))
			} else {
				var plan []struct{ Detail string }
				require.NoError(t, db.Raw("EXPLAIN QUERY PLAN "+strings.Replace(query, "$1", "?", 1), "s1").Scan(&plan).Error)
				for _, p := range plan {
					text += p.Detail + "\n"
				}
			}
			assert.Equal(t, uses, strings.Contains(text, models.ChatRecordSessionIndex), "%s\n%s", query, text)
		}
	})
}
