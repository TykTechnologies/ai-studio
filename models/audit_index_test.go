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

// A subject is looked up ignoring case from AuditOnBehalfOfIndex, newest
// first, when the query compares the indexed expression; a comparison of the
// plain column cannot use the index.
func TestAuditOnBehalfOfIndex_ServesTheCaseInsensitiveLookup(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(append(models.AnalyticsModels(), &models.AuditRecord{})...))
		require.NoError(t, models.EnsureConcurrentIndexes(context.Background(), db))

		for where, uses := range map[string]bool{
			"on_behalf_of = ?":               false,
			"LOWER(on_behalf_of) = LOWER(?)": true,
		} {
			query := "SELECT id FROM audit_records WHERE " + where + " ORDER BY timestamp DESC"
			var text string
			if db.Dialector.Name() == "postgres" {
				require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
					// The table is empty: with other plans off, the index
					// is used if it can serve the condition.
					for _, s := range []string{"seqscan", "bitmapscan"} {
						if err := tx.Exec("SET LOCAL enable_" + s + " = off").Error; err != nil {
							return err
						}
					}
					var plan []string
					err := tx.Raw("EXPLAIN "+query, "Alice@Example.com").Scan(&plan).Error
					text = strings.Join(plan, "\n")
					return err
				}))
				if uses {
					assert.NotContains(t, text, "Sort", "the index also gives the order")
				}
			} else {
				var plan []struct{ Detail string }
				require.NoError(t, db.Raw("EXPLAIN QUERY PLAN "+query, "Alice@Example.com").Scan(&plan).Error)
				for _, p := range plan {
					text += p.Detail + "\n"
				}
			}
			assert.Equal(t, uses, strings.Contains(text, models.AuditOnBehalfOfIndex), "%s\n%s", query, text)
		}
	})
}
