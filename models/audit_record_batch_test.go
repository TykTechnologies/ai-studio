package models

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func forEachAuditDB(t *testing.T, test func(t *testing.T, db *gorm.DB)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := gorm.Open(sqlite.Open(t.TempDir()+"/audit.db"), &gorm.Config{})
		require.NoError(t, err)
		require.NoError(t, db.AutoMigrate(&AuditRecord{}))
		test(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		db, _ := setupIsolatedPostgres(t)
		test(t, db)
	})
}

func storedAuditIDs(t *testing.T, db *gorm.DB) []string {
	t.Helper()
	var ids []string
	require.NoError(t, db.Model(&AuditRecord{}).Order("id").Pluck("request_id", &ids).Error)
	return ids
}

// Every text of a record is cut to its column, whichever it is, so an
// overlong one costs neither its own record nor the others in the batch.
func TestAuditRecords_OverlongTexts(t *testing.T) {
	forEachAuditDB(t, func(t *testing.T, db *gorm.DB) {
		bad := AuditRecord{Status: 403}
		v := reflect.ValueOf(&bad).Elem()
		texts := 0
		long := strings.Repeat("\u00e9", 4000) // two bytes each
		for i := range v.NumField() {
			if v.Field(i).Kind() == reflect.String {
				v.Field(i).SetString("bad\x00\xff" + long)
				texts++
			}
		}
		require.Len(t, auditTextColumns(), texts)
		rs := AuditRecords{{RequestID: "before"}, bad, {RequestID: "after"}}
		require.NoError(t, rs.CreateBatch(db, 100))

		var got []AuditRecord
		require.NoError(t, db.Order("id").Find(&got).Error)
		require.Len(t, got, 3)
		assert.Equal(t, []string{"before", "after"}, []string{got[0].RequestID, got[2].RequestID})
		clean := "bad" + long
		assert.Equal(t, clean[:255], got[1].UserName)
		assert.Equal(t, clean[:15], got[1].ActorVerification, "16 bytes, less half a character")
		assert.Equal(t, clean, string(got[1].Diff), "a column without a limit is not cut")
	})
}

// A batch the database refuses is written row by row: only the row it
// refuses is lost, and the error says so.
func TestAuditRecords_RefusedRowCostsNoOther(t *testing.T) {
	forEachAuditDB(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, AuditRecords{{ID: 500, RequestID: "stored"}}.CreateBatch(db, 100))
		var rs AuditRecords
		for i := range 5 {
			rs = append(rs, AuditRecord{RequestID: fmt.Sprint(i)})
		}
		rs[1].ID = 500 // taken
		err := rs.CreateBatch(db, 3)
		require.ErrorContains(t, err, "1 of 5 audit records not stored")
		assert.ElementsMatch(t, []string{"stored", "0", "2", "3", "4"}, storedAuditIDs(t, db))

		// Also inside a caller's transaction, which goes on.
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			err := AuditRecords{{RequestID: "5"}, {ID: 500, RequestID: "taken"}}.CreateBatch(tx, 100)
			assert.ErrorContains(t, err, "1 of 2 audit records not stored")
			return nil
		}))
		assert.ElementsMatch(t, []string{"stored", "0", "2", "3", "4", "5"}, storedAuditIDs(t, db))
	})
}

// A row from before the columns does not say how its actor was established.
func TestAuditRecords_RowsFromBeforeVerification(t *testing.T) {
	forEachAuditDB(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, AuditRecords{{RequestID: "old", UserEmail: "admin@example.com"}}.CreateBatch(db, 100))
		require.NoError(t, db.Exec("UPDATE audit_records SET actor_verification = NULL, subject_verification = NULL").Error)
		var got AuditRecord
		require.NoError(t, db.First(&got).Error)
		b, err := json.Marshal(got)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "verification")
	})
}
