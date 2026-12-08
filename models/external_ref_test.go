package models_test

import (
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The external_id tests run on SQLite and Postgres (pgtest.ForEachEngine;
// the Postgres case needs DATABASE_URL). They are in models_test because
// pgtest imports models.

var extSeq atomic.Int64

// extRefType builds a minimal valid object of one ExternalRefModels type,
// with a unique natural key.
type extRefType struct {
	table string
	new   func() interface{}
}

func extRefTypes() []extRefType {
	n := func(prefix string) string { return fmt.Sprintf("%s %d", prefix, extSeq.Add(1)) }
	return []extRefType{
		{"llms", func() interface{} { return &models.LLM{Name: n("ext llm"), Vendor: "openai"} }},
		{"apps", func() interface{} {
			k := n("ext-key")
			return &models.App{Name: n("ext app"), Credential: models.Credential{KeyID: k, Secret: k}}
		}},
		{"tools", func() interface{} { return &models.Tool{Name: n("ext tool")} }},
		{"datasources", func() interface{} { return &models.Datasource{Name: n("ext ds")} }},
		{"filters", func() interface{} { return &models.Filter{Name: n("ext filter")} }},
		{"groups", func() interface{} { return &models.Group{Name: n("ext group")} }},
		{"catalogues", func() interface{} { return &models.Catalogue{Name: n("ext cat")} }},
		{"data_catalogues", func() interface{} { return &models.DataCatalogue{Name: n("ext dcat")} }},
		{"tool_catalogues", func() interface{} { return &models.ToolCatalogue{Name: n("ext tcat")} }},
		{"model_prices", func() interface{} { return &models.ModelPrice{ModelName: n("ext-model"), Vendor: "openai"} }},
		{"secrets", func() interface{} {
			return &secrets.Secret{VarName: fmt.Sprintf("EXT_SECRET_%d", extSeq.Add(1)), Value: "v"}
		}},
		{"projects", func() interface{} {
			return &models.Project{Name: n("ext project"), BudgetCode: fmt.Sprintf("EXT-%d", extSeq.Add(1))}
		}},
	}
}

// refOf returns a pointer to obj's embedded ExternalRef.
func refOf(obj interface{}) *models.ExternalRef {
	return reflect.ValueOf(obj).Elem().FieldByName("ExternalRef").Addr().Interface().(*models.ExternalRef)
}

func withRef(obj interface{}, extID, managedBy string) interface{} {
	r := refOf(obj)
	r.ExternalID, r.ManagedBy = extID, managedBy
	return obj
}

func idOf(obj interface{}) uint {
	return uint(reflect.ValueOf(obj).Elem().FieldByName("ID").Uint())
}

// storedRef reads the stored external_id and managed_by of a row.
func storedRef(t *testing.T, db *gorm.DB, table string, id uint) models.ExternalRef {
	t.Helper()
	var r models.ExternalRef
	require.NoError(t, db.Table(table).Select("external_id", "managed_by").Where("id = ?", id).Take(&r).Error)
	return r
}

func TestExternalRefModelsCoverPhaseOneTables(t *testing.T) {
	var tables []string
	for _, ty := range extRefTypes() {
		tables = append(tables, ty.table)
	}
	db := pgtest.OpenSQLite(t)
	var got []string
	for _, m := range models.ExternalRefModels() {
		stmt := &gorm.Statement{DB: db}
		require.NoError(t, stmt.Parse(m))
		got = append(got, stmt.Schema.Table)
	}
	assert.ElementsMatch(t, tables, got)
}

// D2: the partial unique index allows one live row per external_id, any
// number without one, and a new live row after a soft delete.
func TestExternalIDUniqueIndex_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		for _, ty := range extRefTypes() {
			t.Run(ty.table, func(t *testing.T) {
				extID := fmt.Sprintf("team-a/%s-%d", ty.table, extSeq.Add(1))

				// Many rows without an external_id.
				for i := 0; i < 3; i++ {
					require.NoError(t, db.Create(ty.new()).Error)
				}

				first := withRef(ty.new(), extID, "tyk-operator")
				require.NoError(t, db.Create(first).Error)
				assert.Equal(t, int64(1), pgtest.LiveRows(t, db, ty.table, extID, true))

				// A second live row with the same external_id fails on the index.
				dup := withRef(ty.new(), extID, "tyk-operator")
				err := db.Transaction(func(tx *gorm.DB) error { return tx.Create(dup).Error })
				require.Error(t, err, "duplicate live external_id")
				assert.Equal(t, int64(1), pgtest.LiveRows(t, db, ty.table, extID, true))

				// Soft-delete the first: a new live row with it succeeds,
				// and the deleted row is still there.
				require.NoError(t, db.Delete(first).Error)
				again := withRef(ty.new(), extID, "tyk-operator")
				require.NoError(t, db.Create(again).Error)
				assert.NotEqual(t, idOf(first), idOf(again))
				assert.Equal(t, int64(1), pgtest.LiveRows(t, db, ty.table, extID, true))
				var all int64
				require.NoError(t, db.Table(ty.table).Where("external_id = ?", extID).Count(&all).Error)
				assert.Equal(t, int64(2), all)

				// The same external_id on another type is independent
				// (uniqueness is per table): covered by every type using the
				// shared prefix "team-a/".
			})
		}
	})
}

func TestExternalIDInvalidOnCreate_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		for _, ty := range extRefTypes() {
			err := db.Create(withRef(ty.new(), "Not Valid", "")).Error
			assert.ErrorIs(t, err, models.ErrInvalidExternalID, ty.table)
		}
	})
}

// The immutability guard: once set, an update cannot change or clear the
// external_id; it can be set once while empty (adoption); an update that
// does not name it (a struct rebuilt without it) keeps it, and keeps
// managed_by.
func TestExternalIDImmutable_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		for _, ty := range extRefTypes() {
			t.Run(ty.table, func(t *testing.T) {
				extID := fmt.Sprintf("imm-%d", extSeq.Add(1))
				obj := withRef(ty.new(), extID, "terraform")
				require.NoError(t, db.Create(obj).Error)
				id := idOf(obj)

				// Save with a different external_id.
				refOf(obj).ExternalID = "other-id"
				assert.ErrorIs(t, db.Save(obj).Error, models.ErrExternalIDImmutable)
				assert.Equal(t, extID, storedRef(t, db, ty.table, id).ExternalID)

				// Clearing it by name.
				err := db.Model(obj).Updates(map[string]interface{}{"external_id": ""}).Error
				assert.ErrorIs(t, err, models.ErrExternalIDImmutable)
				err = db.Model(obj).Update("external_id", "changed").Error
				assert.ErrorIs(t, err, models.ErrExternalIDImmutable)

				// Save of the object with neither field set (a struct
				// rebuilt from a request) keeps both.
				refOf(obj).ExternalID, refOf(obj).ManagedBy = "", ""
				require.NoError(t, db.Save(obj).Error)
				assert.Equal(t, models.ExternalRef{ExternalID: extID, ManagedBy: "terraform"}, storedRef(t, db, ty.table, id))

				// Saving the same value is fine; managed_by may change.
				withRef(obj, extID, "tyk-operator")
				require.NoError(t, db.Save(obj).Error)
				assert.Equal(t, models.ExternalRef{ExternalID: extID, ManagedBy: "tyk-operator"}, storedRef(t, db, ty.table, id))

				// Adoption: a row without one can be given one, once.
				plain := ty.new()
				require.NoError(t, db.Create(plain).Error)
				adopted := fmt.Sprintf("adopt-%d", extSeq.Add(1))
				require.NoError(t, db.Model(plain).Update("external_id", adopted).Error)
				assert.Equal(t, adopted, storedRef(t, db, ty.table, idOf(plain)).ExternalID)
				err = db.Model(plain).Update("external_id", "adopt-again").Error
				assert.ErrorIs(t, err, models.ErrExternalIDImmutable)

				// Adopting another live row's external_id fails on the index.
				plain2 := ty.new()
				require.NoError(t, db.Create(plain2).Error)
				err = db.Transaction(func(tx *gorm.DB) error {
					return tx.Model(plain2).Update("external_id", adopted).Error
				})
				require.Error(t, err)
				assert.False(t, errors.Is(err, models.ErrExternalIDImmutable))

				// An update by condition that sets one is refused.
				err = db.Table(ty.table).Where("id > 0").Model(ty.new()).Updates(map[string]interface{}{"external_id": "bulk"}).Error
				assert.ErrorIs(t, err, models.ErrNoPrimaryKey)
				assert.Equal(t, int64(0), pgtest.LiveRows(t, db, ty.table, "bulk", true))
			})
		}
	})
}

// An existing database (rows written before external_id existed) migrates
// in place: the columns are added as empty, the index is created and no
// other data changes. The pre-upgrade schema is the current one with the
// two columns and the index removed.
func TestExternalIDUpgradeInPlace_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		types := extRefTypes()
		for _, ty := range types {
			require.NoError(t, db.Create(ty.new()).Error)
			require.NoError(t, db.Create(ty.new()).Error)
		}
		for _, ty := range types {
			require.NoError(t, db.Exec("DROP INDEX "+models.ExternalIDIndexName(ty.table)).Error)
			require.NoError(t, db.Exec("ALTER TABLE "+ty.table+" DROP COLUMN external_id").Error)
			require.NoError(t, db.Exec("ALTER TABLE "+ty.table+" DROP COLUMN managed_by").Error)
		}
		// A real upgrade starts on fresh connections; drop the pooled ones,
		// whose cached Postgres statements predate the DDL above.
		freshConnections(t, db)
		before := map[string][]map[string]interface{}{}
		for _, ty := range types {
			var rows []map[string]interface{}
			require.NoError(t, db.Table(ty.table).Order("id").Find(&rows).Error)
			require.NotEmpty(t, rows)
			before[ty.table] = rows
		}

		require.NoError(t, models.InitModels(db))
		freshConnections(t, db)

		for _, ty := range types {
			var rows []map[string]interface{}
			require.NoError(t, db.Table(ty.table).Order("id").Find(&rows).Error)
			require.Len(t, rows, len(before[ty.table]), ty.table)
			for i, row := range rows {
				assert.Equal(t, "", row["external_id"], ty.table)
				assert.Equal(t, "", row["managed_by"], ty.table)
				delete(row, "external_id")
				delete(row, "managed_by")
				// The Workspace backfill (BackfillWorkspaceIDs) stamps
				// rows written with 0 on every start; not this change.
				delete(row, "workspace_id")
				delete(before[ty.table][i], "workspace_id")
				assert.Equal(t, before[ty.table][i], row, ty.table)
			}
			assert.True(t, db.Migrator().HasIndex(ty.table, models.ExternalIDIndexName(ty.table)), ty.table)
		}

		// Migrating again is a no-op.
		require.NoError(t, models.InitModels(db))
	})
}

// freshConnections closes db's idle pooled connections, so the next
// statements run on new ones.
func freshConnections(t *testing.T, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxIdleConns(0)
	sqlDB.SetMaxIdleConns(2)
}
