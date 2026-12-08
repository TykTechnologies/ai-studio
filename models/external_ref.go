package models

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models/extref"
	"github.com/TykTechnologies/midsommar/v2/models/wsstamp"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ExternalRef is the caller-defined stable identifier (external_id) and
// owner (managed_by) of a declaratively managed object; see package extref
// and features/ExternalIDs.md.
type ExternalRef = extref.ExternalRef

// External ID errors and validation, from package extref.
var (
	ErrInvalidExternalID   = extref.ErrInvalidExternalID
	ErrInvalidManagedBy    = extref.ErrInvalidManagedBy
	ErrExternalIDImmutable = extref.ErrExternalIDImmutable
	ErrNoPrimaryKey        = extref.ErrNoPrimaryKey
	ValidateExternalID     = extref.ValidateExternalID
)

// ExternalRefModels are the models embedding ExternalRef (phase 1 of
// TAS-49). Each table gets the partial unique index on external_id
// (EnsureExternalIDIndexes), and each model's hooks run extref.OnCreate and
// extref.OnUpdate.
func ExternalRefModels() []interface{} {
	return []interface{}{
		&LLM{}, &App{}, &Tool{}, &Datasource{}, &Filter{}, &Group{},
		&Catalogue{}, &DataCatalogue{}, &ToolCatalogue{}, &ModelPrice{},
		&secrets.Secret{}, &Project{},
	}
}

// EnsureExternalIDIndexes creates, on every ExternalRefModels table, the
// unique index over the live rows that have an external_id. A soft-deleted
// row leaves the index, so deleting an object frees its external_id for a
// new one; rows without one (empty) are not indexed.
func EnsureExternalIDIndexes(db *gorm.DB) error {
	for _, m := range ExternalRefModels() {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(m); err != nil {
			return err
		}
		_, softDelete := stmt.Schema.FieldsByDBName["deleted_at"]
		if err := ensureExternalIDIndex(db, stmt.Schema.Table, softDelete); err != nil {
			return err
		}
	}
	return nil
}

// ExternalIDIndexName is the name of table's external_id index.
func ExternalIDIndexName(table string) string {
	return "idx_" + table + "_external_id"
}

// ensureExternalIDIndex creates table's partial unique index on external_id,
// over the rows with a non-empty external_id (and, with softDelete, only the
// live ones), when it does not exist.
// Postgres and SQLite take the same statement.
func ensureExternalIDIndex(db *gorm.DB, table string, softDelete bool) error {
	where := "external_id <> ''"
	if softDelete {
		where += " AND deleted_at IS NULL"
	}
	sql := fmt.Sprintf("CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s (external_id) WHERE %s",
		ExternalIDIndexName(table), table, where)
	if err := db.Exec(sql).Error; err != nil {
		return fmt.Errorf("creating %s: %w", ExternalIDIndexName(table), err)
	}
	return nil
}

// keepOnUpdate is the BeforeUpdate hook of a Workspace-stamped model that
// embeds ExternalRef: the stamp is kept (wsstamp.KeepOnUpdate) and the
// external_id rules are enforced (extref.OnUpdate).
func keepOnUpdate(tx *gorm.DB) error {
	if err := wsstamp.KeepOnUpdate(tx); err != nil {
		return err
	}
	return extref.OnUpdate(tx)
}
