// Package extref holds the caller-defined stable identifier (external_id)
// and its owner (managed_by) that declaratively managed objects carry next
// to their uint primary key (features/ExternalIDs.md, TAS-49). It is its own
// package so that models and secrets (which models imports) share it.
//
// The rules enforced here, at the model layer so every write path is
// covered:
//   - an external_id is empty ("not set") or matches ValidateExternalID;
//   - once set, an external_id cannot be changed or cleared by an update. It
//     can be set once on a row where it is empty (adoption of an object
//     created before it was managed);
//   - an update that does not name an external_id (or managed_by) keeps the
//     stored one, so a struct rebuilt from a request without them and saved
//     does not clear them.
package extref

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Column names.
const (
	ExternalIDColumn = "external_id"
	ManagedByColumn  = "managed_by"
)

// Limits.
const (
	MaxExternalIDLength = 253
	MaxManagedByLength  = 64
)

// ExternalRef is embedded in every model that can be managed declaratively.
// Uniqueness of ExternalID (per table, live rows only) is a partial unique
// index created by models.EnsureExternalIDIndexes, not a tag, so its WHERE
// clause is the same on Postgres and SQLite.
type ExternalRef struct {
	// ExternalID is the caller's stable identifier for the object, unique
	// among the table's live rows; empty when the object has none.
	ExternalID string `json:"external_id" gorm:"size:253;default:''"`
	// ManagedBy names the tool that manages the object (tyk-operator,
	// terraform); free-form, empty when none.
	ManagedBy string `json:"managed_by" gorm:"size:64;default:''"`
}

// GetExternalRef returns the object's ExternalRef; promoted to the models
// that embed it, so hooks can read it from any of them.
func (r ExternalRef) GetExternalRef() ExternalRef { return r }

// SetExternalRef sets both fields; promoted to the models that embed
// ExternalRef, so generic code (services.Apply) can stamp a desired object.
func (r *ExternalRef) SetExternalRef(externalID, managedBy string) {
	r.ExternalID, r.ManagedBy = externalID, managedBy
}

// Holder is a model embedding ExternalRef.
type Holder interface {
	GetExternalRef() ExternalRef
}

var (
	// ErrInvalidExternalID: the value does not match the external_id format.
	ErrInvalidExternalID = errors.New("invalid external_id")
	// ErrInvalidManagedBy: managed_by is longer than MaxManagedByLength.
	ErrInvalidManagedBy = errors.New("invalid managed_by")
	// ErrExternalIDImmutable: an update would change or clear an object's
	// external_id, which is fixed once set.
	ErrExternalIDImmutable = errors.New("external_id cannot be changed or cleared once set")
)

// externalIDPattern is the D1 format: lowercase alphanumerics, with '.', '_',
// '/' and '-' allowed inside (not at either end).
var externalIDPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9._/-]*[a-z0-9])?$`)

// ValidateExternalID reports whether id is a valid external_id. Empty means
// "not set" and is valid. Errors wrap ErrInvalidExternalID.
func ValidateExternalID(id string) error {
	if id == "" {
		return nil
	}
	if len(id) > MaxExternalIDLength {
		return fmt.Errorf("%w: longer than %d characters", ErrInvalidExternalID, MaxExternalIDLength)
	}
	if !externalIDPattern.MatchString(id) {
		return fmt.Errorf("%w %q: use lowercase letters, digits, '.', '_', '/' and '-', starting and ending with a letter or digit", ErrInvalidExternalID, id)
	}
	return nil
}

// ValidateManagedBy reports whether v is a valid managed_by. Errors wrap
// ErrInvalidManagedBy.
func ValidateManagedBy(v string) error {
	if len(v) > MaxManagedByLength {
		return fmt.Errorf("%w: longer than %d characters", ErrInvalidManagedBy, MaxManagedByLength)
	}
	return nil
}

// Validate checks both fields.
func (r ExternalRef) Validate() error {
	if err := ValidateExternalID(r.ExternalID); err != nil {
		return err
	}
	return ValidateManagedBy(r.ManagedBy)
}

// CheckChange reports whether an object whose stored external_id is stored
// may be updated to desired: unchanged, or set once on an object that has
// none. Clearing or changing a set one wraps ErrExternalIDImmutable.
func CheckChange(stored, desired string) error {
	if stored == desired || stored == "" {
		return ValidateExternalID(desired)
	}
	if desired == "" {
		return fmt.Errorf("%w: it is %q", ErrExternalIDImmutable, stored)
	}
	return fmt.Errorf("%w: it is %q, not %q", ErrExternalIDImmutable, stored, desired)
}

// OnCreate is the BeforeCreate check of a model embedding ExternalRef.
func OnCreate(r ExternalRef) error {
	return r.Validate()
}

// OnUpdate is the BeforeUpdate hook of a model embedding ExternalRef.
//
// A struct update (Save, Updates(struct)) with an empty ExternalID or
// ManagedBy leaves that column as stored. A non-empty ExternalID, from a
// struct or a map, must pass CheckChange against the stored row; a map
// update naming external_id with "" is refused when one is stored. A change
// of external_id needs the row's primary key (an update of one object): a
// statement updating rows by condition that sets one is refused.
func OnUpdate(tx *gorm.DB) error {
	desired, named, err := desiredValues(tx)
	if err != nil {
		return err
	}
	if !named[ExternalIDColumn] {
		tx.Statement.Omits = append(tx.Statement.Omits, ExternalIDColumn)
	}
	if !named[ManagedByColumn] {
		tx.Statement.Omits = append(tx.Statement.Omits, ManagedByColumn)
	} else if err := ValidateManagedBy(desired.ManagedBy); err != nil {
		return err
	}
	if !named[ExternalIDColumn] {
		return nil
	}
	stored, err := storedExternalID(tx)
	if err != nil {
		return err
	}
	return CheckChange(stored, desired.ExternalID)
}

// desiredValues reads the values an update writes. named reports which of
// the two columns it writes: a map names a column by its key; a struct names
// a field that is not empty.
func desiredValues(tx *gorm.DB) (ExternalRef, map[string]bool, error) {
	named := map[string]bool{}
	var desired ExternalRef
	switch dest := tx.Statement.Dest.(type) {
	case map[string]interface{}:
		for k, v := range dest {
			var col string
			switch k {
			case ExternalIDColumn, "ExternalID":
				col = ExternalIDColumn
			case ManagedByColumn, "ManagedBy":
				col = ManagedByColumn
			default:
				continue
			}
			s, ok := v.(string)
			if !ok {
				return desired, nil, fmt.Errorf("%s must be written as a string, not %T", col, v)
			}
			named[col] = true
			if col == ExternalIDColumn {
				desired.ExternalID = s
			} else {
				desired.ManagedBy = s
			}
		}
	default:
		// A struct (Save, Updates(struct)); any other destination names
		// neither column.
		if h, ok := dest.(Holder); ok {
			desired = h.GetExternalRef()
		}
		named[ExternalIDColumn] = desired.ExternalID != ""
		named[ManagedByColumn] = desired.ManagedBy != ""
	}
	return desired, named, nil
}

// ErrNoPrimaryKey: an update by condition (no single object) names
// external_id; it can only be written to one object, by its id.
var ErrNoPrimaryKey = errors.New("external_id can only be written by an update of one object by its id")

// storedExternalID reads the external_id stored for the row the update
// targets, inside the update's transaction. A row that does not exist (Save
// of a new object) has none.
func storedExternalID(tx *gorm.DB) (string, error) {
	sch := tx.Statement.Schema
	if sch == nil || sch.PrioritizedPrimaryField == nil {
		return "", ErrNoPrimaryKey
	}
	rv := tx.Statement.ReflectValue
	for rv.Kind() == reflect.Ptr {
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return "", ErrNoPrimaryKey
	}
	id, zero := sch.PrioritizedPrimaryField.ValueOf(tx.Statement.Context, rv)
	if zero {
		return "", ErrNoPrimaryKey
	}
	var stored []string
	if err := tx.Session(&gorm.Session{NewDB: true}).Table(sch.Table).
		Where(sch.PrioritizedPrimaryField.DBName+" = ?", id).
		Limit(1).Pluck(ExternalIDColumn, &stored).Error; err != nil {
		return "", err
	}
	if len(stored) == 0 {
		return "", nil
	}
	return stored[0], nil
}
