package retention

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

// How the database writes a date makes no difference to what is deleted.
func TestPurge_DateStyle_Postgres(t *testing.T) {
	for _, style := range []string{"German, DMY", "SQL, DMY", "Postgres, MDY"} {
		t.Run(style, func(t *testing.T) {
			db := pgtest.OpenPostgres(t, 4)
			s, _ := purger(t, db, nil)
			set(t, db, "DateStyle", style)
			set(t, db, "timezone", "Europe/Berlin")
			keep(db, logs, ptr(40))
			keep(db, compliance, ptr(40))
			for _, day := range []int{50, 48, 5} {
				old(t, db, ago(day), 3)
				for _, dataset := range []models.RetentionDataset{logs, compliance} {
					for range 3 {
						storeEvent(t, db, dataset, ago(day).Add(23*time.Hour), ago(day).Add(23*time.Hour))
					}
				}
			}
			assert.Equal(t, []result{
				{logs, models.RetentionBatch, 6, models.RetentionDone},
				{compliance, models.RetentionBatch, 6, models.RetentionDone},
				{chats, models.RetentionBatch, 6, models.RetentionDone},
			}, results(purge(t, s)))
			assert.EqualValues(t, 3, count(t, db, &models.LLMChatRecord{}))
			assert.EqualValues(t, 3, count(t, db, &models.ProxyLog{}))
			assert.EqualValues(t, 3, count(t, db, &models.ComplianceEvent{}))
		})
	}
}
