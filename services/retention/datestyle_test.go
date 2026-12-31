package retention

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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

// A chat record with a time of -infinity, which only an import can store, has no
// day. It stays, and the others are deleted.
func TestPurge_DayWithoutTime_Postgres(t *testing.T) {
	db := pgtest.OpenPostgres(t, 4)
	s, _ := purger(t, db, nil)
	old(t, db, ago(50), 3)
	seal(t, s, ago(50))
	sealedAgo(t, db, time.Hour)
	old(t, db, ago(60), 1)
	require.NoError(t, db.Exec("UPDATE llm_chat_records SET time_stamp = '-infinity' WHERE id = 4").Error)
	runs := results(purge(t, s))
	require.NotEmpty(t, runs) // adding late records still fails on it
	assert.Equal(t, result{chats, models.RetentionBatch, 3, models.RetentionDone}, runs[0])
	assert.EqualValues(t, 1, count(t, db, &models.LLMChatRecord{}))
}
