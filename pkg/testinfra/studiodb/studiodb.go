// Package studiodb gives a test's SQLite database Studio's schema without
// migrating it again. Migrate is the test-side replacement for
// models.InitModels on a fresh SQLite database: it copies a template that
// models.InitModels migrated once per test binary (pkg/testinfra/sqlitetemplate),
// which takes milliseconds where a migration takes ~300 ms under -race.
//
// Open is the usual way to a database for one test: in memory, migrated, and
// closed when the test ends. A database that is not closed stays in memory for
// the rest of the test binary's run.
//
// Tests that test migration itself (schema goldens, upgrade paths, a database
// that already holds tables) still call models.InitModels.
package studiodb

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/sqlitetemplate"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

var schema = sqlitetemplate.New(models.InitModels)

// Migrate replaces db's contents with Studio's freshly migrated schema and
// registers on db's handle what models.InitModels registers there (the join
// models). db must be a SQLite database whose connection pool keeps it on one
// connection, as an in-memory one opened for a test does in practice.
func Migrate(db *gorm.DB) error {
	if err := schema.CopyInto(db); err != nil {
		return err
	}
	return models.RegisterJoinModels(db)
}

// Open returns a new in-memory database with Studio's schema. It is closed
// when the test ends.
func Open(t testing.TB) *gorm.DB {
	t.Helper()
	db := OpenEmpty(t)
	if err := Migrate(db); err != nil {
		t.Fatalf("migrate the test database: %v", err)
	}
	return db
}

// OpenEmpty returns a new in-memory database without tables. It is closed when
// the test ends. It has one connection, as each connection to ":memory:" is a
// database of its own: a query made while the same goroutine holds rows or a
// transaction open waits forever.
func OpenEmpty(t testing.TB) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), logger.GetGormConfig())
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("test database handle: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	CloseAfter(t, db)
	return db
}

// CloseAfter closes db when the test ends. For a database the test opens
// itself, because it needs a file or its own gorm configuration.
func CloseAfter(t testing.TB, db *gorm.DB) {
	t.Helper()
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("test database handle: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
}
