package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/extref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// The external_id service framework (features/ExternalIDs.md, TAS-49):
// resolving caller-defined external IDs to the internal uint primary keys,
// and Apply, the idempotent create-or-update by external_id that per-type
// services wire to their existing create and update paths.

// ExternalKind names a type that carries an external_id. The names are the
// object types of the system.<kind>.* events.
type ExternalKind string

const (
	ExternalKindLLM           ExternalKind = "llm"
	ExternalKindApp           ExternalKind = "app"
	ExternalKindTool          ExternalKind = "tool"
	ExternalKindDatasource    ExternalKind = "datasource"
	ExternalKindFilter        ExternalKind = "filter"
	ExternalKindGroup         ExternalKind = "group"
	ExternalKindCatalogue     ExternalKind = "catalogue"
	ExternalKindDataCatalogue ExternalKind = "data_catalogue"
	ExternalKindToolCatalogue ExternalKind = "tool_catalogue"
	ExternalKindModelPrice    ExternalKind = "model_price"
	ExternalKindSecret        ExternalKind = "secret"
)

// externalKindTables maps each kind to its table (models.ExternalRefModels).
// Every phase-1 table soft-deletes.
var externalKindTables = map[ExternalKind]string{
	ExternalKindLLM:           "llms",
	ExternalKindApp:           "apps",
	ExternalKindTool:          "tools",
	ExternalKindDatasource:    "datasources",
	ExternalKindFilter:        "filters",
	ExternalKindGroup:         "groups",
	ExternalKindCatalogue:     "catalogues",
	ExternalKindDataCatalogue: "data_catalogues",
	ExternalKindToolCatalogue: "tool_catalogues",
	ExternalKindModelPrice:    "model_prices",
	ExternalKindSecret:        "secrets",
}

// Table returns the kind's table, or "" for an unknown kind.
func (k ExternalKind) Table() string { return externalKindTables[k] }

var (
	// ErrExternalIDNotFound: no live object of the kind has the external_id.
	// It wraps gorm.ErrRecordNotFound, so existing not-found handling works.
	ErrExternalIDNotFound = fmt.Errorf("no object with that external_id: %w", gorm.ErrRecordNotFound)
	// ErrExternalIDRequired: Apply was called without an external_id.
	ErrExternalIDRequired = fmt.Errorf("%w: an external_id is required", extref.ErrInvalidExternalID)
	// ErrPreconditionFailed: the stored object no longer matches the
	// caller's precondition (If-Match; ApplyOptions.Precondition).
	ErrPreconditionFailed  = errors.New("the object has changed since it was read")
	errUnknownExternalKind = errors.New("unknown external_id kind")
	errDesiredHasID        = errors.New("apply: the desired object must not have an id")
)

// ErrUnknownReferences is returned by ResolveExternalIDs when some of the
// external IDs name no live object of the kind.
type ErrUnknownReferences struct {
	Kind    ExternalKind
	Missing []string
}

func (e *ErrUnknownReferences) Error() string {
	return fmt.Sprintf("unknown %s external_id references: %v", e.Kind, e.Missing)
}

func kindTable(kind ExternalKind) (string, error) {
	table := kind.Table()
	if table == "" {
		return "", fmt.Errorf("%w %q", errUnknownExternalKind, kind)
	}
	return table, nil
}

// ResolveExternalID returns the id of the live object of kind with
// external_id extID: ErrExternalIDNotFound when there is none, and an error
// wrapping models.ErrInvalidExternalID when extID is empty or malformed.
func ResolveExternalID(db *gorm.DB, kind ExternalKind, extID string) (uint, error) {
	if extID == "" {
		return 0, ErrExternalIDRequired
	}
	if err := models.ValidateExternalID(extID); err != nil {
		return 0, err
	}
	table, err := kindTable(kind)
	if err != nil {
		return 0, err
	}
	var ids []uint
	if err := db.Table(table).Where("external_id = ? AND deleted_at IS NULL", extID).
		Limit(1).Pluck("id", &ids).Error; err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, ErrExternalIDNotFound
	}
	return ids[0], nil
}

// ResolveExternalIDs resolves several external IDs of one kind, for
// relationship inputs (llm_external_ids, ...). The ids come back in the
// order of extIDs (a repeated external_id gives its id again). When any is
// unknown, it returns *ErrUnknownReferences listing every unknown one, in
// input order and without repeats. No external IDs give no ids.
func ResolveExternalIDs(db *gorm.DB, kind ExternalKind, extIDs []string) ([]uint, error) {
	if len(extIDs) == 0 {
		return nil, nil
	}
	table, err := kindTable(kind)
	if err != nil {
		return nil, err
	}
	for _, id := range extIDs {
		if id == "" {
			return nil, ErrExternalIDRequired
		}
		if err := models.ValidateExternalID(id); err != nil {
			return nil, err
		}
	}
	var rows []struct {
		ID         uint
		ExternalID string
	}
	if err := db.Table(table).Select("id", "external_id").
		Where("external_id IN ? AND deleted_at IS NULL", extIDs).Scan(&rows).Error; err != nil {
		return nil, err
	}
	byExt := make(map[string]uint, len(rows))
	for _, r := range rows {
		byExt[r.ExternalID] = r.ID
	}
	ids := make([]uint, 0, len(extIDs))
	var missing []string
	for _, e := range extIDs {
		id, ok := byExt[e]
		if !ok {
			if !slices.Contains(missing, e) {
				missing = append(missing, e)
			}
			continue
		}
		ids = append(ids, id)
	}
	if len(missing) > 0 {
		return nil, &ErrUnknownReferences{Kind: kind, Missing: missing}
	}
	return ids, nil
}

// externalRefPtr is a pointer to a model embedding models.ExternalRef.
type externalRefPtr[T any] interface {
	*T
	extref.Holder
	SetExternalRef(externalID, managedBy string)
}

// ApplyAdapter wires one type to Apply. Create and Update are the type's
// existing service paths, so hooks, secret encryption and derived fields
// stay correct; they MUST write on the tx they are given (Apply holds the
// row lock in it), never on a connection of their own.
//
// desired has no id (Apply refuses one: ids are the server's). When a
// create loses a race, Apply retries once from a shallow copy of desired as
// it was passed in, so changes a failed Create made to desired's own fields
// (timestamps, hook stamps, an inline association's id such as
// App.Credential.ID) are undone. Elements of slices or pointed-to structs
// are shared with that copy, so Create must not rely on them being
// unchanged after a failure: build association rows from desired's values
// (ids to link, specs) rather than saving desired's slices in place, or
// clear the ids it set when it fails.
type ApplyAdapter[T any] struct {
	// Kind is the type (its table and event object type).
	Kind ExternalKind
	// Load reads the live object id on tx with everything Owned and Update
	// need (associations). Nil: tx.First.
	Load func(tx *gorm.DB, id uint) (*T, error)
	// Owned returns the operator-owned view of an object: the attributes
	// of the type's create input, normalised (nil and empty slices alike,
	// associations as sorted ids). Apply compares stored and desired by the
	// JSON of this view (plus managed_by) to detect a no-op. external_id
	// itself need not be in it. Required.
	Owned func(obj *T) any
	// Create creates desired (ExternalRef already set) on tx and returns
	// the stored object. Required.
	Create func(tx *gorm.DB, desired *T) (*T, error)
	// Update replaces stored's operator-owned attributes with desired's on
	// tx and returns the stored object. Server-owned fields (credentials,
	// derived slugs, counters) come from stored. Required.
	Update func(tx *gorm.DB, stored, desired *T) (*T, error)
	// AfterCommit runs after the transaction commits, only when Apply
	// created or changed the object: system events, proxy reloads, edge
	// pushes. Never on a no-op. Optional.
	AfterCommit func(obj *T, created bool)
}

// ApplyOptions are the per-call options of Apply.
type ApplyOptions[T any] struct {
	// ManagedBy is stored as the object's managed_by. Empty keeps the
	// stored one (and is not compared).
	ManagedBy string
	// Precondition, when set, checks the stored object before an update
	// (the If-Match hook, p8a.13); return ErrPreconditionFailed when stale.
	// Not called on create.
	Precondition func(stored *T) error
}

// ApplyResult is Apply's outcome.
type ApplyResult[T any] struct {
	Object *T
	// Created: no live object had the external_id; one was created.
	Created bool
	// Changed: created, or updated because the spec differed. False for a
	// no-op, which wrote nothing and ran no AfterCommit.
	Changed bool
}

// Apply makes the live object of a.Kind with external_id extID match
// desired: it creates it when there is none, updates it when its
// operator-owned attributes (a.Owned) or managed_by differ, and does
// nothing otherwise. desired's ExternalRef is set from extID and
// opts.ManagedBy.
//
// The row is locked for the decision: SELECT ... FOR UPDATE on Postgres; on
// SQLite a write first (UPDATE ... SET id = id), so the transaction holds
// the write lock before it reads. Two applies of a new external_id racing
// to create it both insert; the loser fails on the external_id index, and
// its transaction is retried once, which finds the winner's row.
func Apply[T any, P externalRefPtr[T]](ctx context.Context, db *gorm.DB, a ApplyAdapter[T], extID string, desired P, opts ApplyOptions[T]) (ApplyResult[T], error) {
	var none ApplyResult[T]
	if extID == "" {
		return none, ErrExternalIDRequired
	}
	if err := models.ValidateExternalID(extID); err != nil {
		return none, err
	}
	if err := extref.ValidateManagedBy(opts.ManagedBy); err != nil {
		return none, err
	}
	table, err := kindTable(a.Kind)
	if err != nil {
		return none, err
	}
	if a.Owned == nil || a.Create == nil || a.Update == nil {
		return none, fmt.Errorf("apply %s: the adapter needs Owned, Create and Update", a.Kind)
	}
	if id, ok := primaryKeyOf(desired); !ok || id != 0 {
		// The id is the server's (a caller-chosen one would collide with
		// the Postgres sequence later, design 2.3); Update gets stored's.
		return none, errDesiredHasID
	}
	desired.SetExternalRef(extID, opts.ManagedBy)
	// A failed Create changes desired (timestamps, hook stamps, the ids of
	// association rows its transaction rolled back); the retry starts from
	// this copy. It is shallow: see ApplyAdapter.
	pristine := *desired

	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			*desired = pristine
		}
		var res ApplyResult[T]
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			id, found, err := lockExternalID(tx, table, extID)
			if err != nil {
				return err
			}
			if !found {
				obj, err := a.Create(tx, (*T)(desired))
				if err != nil {
					return err
				}
				res = ApplyResult[T]{Object: obj, Created: true, Changed: true}
				return nil
			}
			stored, err := loadApplied(tx, a, id)
			if err != nil {
				return err
			}
			if opts.Precondition != nil {
				if err := opts.Precondition(stored); err != nil {
					return err
				}
			}
			same, err := sameSpec(a, stored, (*T)(desired), opts.ManagedBy)
			if err != nil {
				return err
			}
			if same {
				res = ApplyResult[T]{Object: stored}
				return nil
			}
			obj, err := a.Update(tx, stored, (*T)(desired))
			if err != nil {
				return err
			}
			res = ApplyResult[T]{Object: obj, Changed: true}
			return nil
		})
		if err != nil {
			if attempt == 0 && models.IsUniqueViolation(err) && liveExternalID(db.WithContext(ctx), table, extID) {
				// A concurrent apply created it first: apply again, now
				// as an update (or a no-op).
				continue
			}
			return none, err
		}
		if res.Changed && a.AfterCommit != nil {
			a.AfterCommit(res.Object, res.Created)
		}
		return res, nil
	}
}

// lockExternalID finds the live row of table with extID and locks it for
// tx: FOR UPDATE on Postgres; on SQLite a write first, which takes the
// database write lock before the read, so two applies cannot both read and
// then deadlock upgrading to write.
func lockExternalID(tx *gorm.DB, table, extID string) (uint, bool, error) {
	q := tx.Session(&gorm.Session{NewDB: true})
	where := "external_id = ? AND deleted_at IS NULL"
	if tx.Dialector.Name() == "sqlite" {
		if err := q.Exec("UPDATE "+table+" SET id = id WHERE "+where, extID).Error; err != nil {
			return 0, false, err
		}
	}
	sel := q.Table(table).Where(where, extID).Limit(1)
	if tx.Dialector.Name() == "postgres" {
		sel = sel.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var ids []uint
	if err := sel.Pluck("id", &ids).Error; err != nil {
		return 0, false, err
	}
	if len(ids) == 0 {
		return 0, false, nil
	}
	return ids[0], true, nil
}

// liveExternalID reports whether a live row of table has extID (read
// outside the failed transaction).
func liveExternalID(db *gorm.DB, table, extID string) bool {
	var n int64
	err := db.Table(table).Where("external_id = ? AND deleted_at IS NULL", extID).Count(&n).Error
	return err == nil && n > 0
}

func loadApplied[T any](tx *gorm.DB, a ApplyAdapter[T], id uint) (*T, error) {
	if a.Load != nil {
		return a.Load(tx, id)
	}
	obj := new(T)
	if err := tx.First(obj, id).Error; err != nil {
		return nil, err
	}
	return obj, nil
}

// sameSpec reports whether stored already matches desired: the same
// operator-owned view, and the same managed_by unless the apply leaves it
// as stored.
func sameSpec[T any](a ApplyAdapter[T], stored, desired *T, managedBy string) (bool, error) {
	if managedBy != "" {
		if h, ok := any(stored).(extref.Holder); ok && h.GetExternalRef().ManagedBy != managedBy {
			return false, nil
		}
	}
	s, err := json.Marshal(a.Owned(stored))
	if err != nil {
		return false, err
	}
	d, err := json.Marshal(a.Owned(desired))
	if err != nil {
		return false, err
	}
	return string(s) == string(d), nil
}

// primaryKeyOf reads the ID field of a model (gorm.Model's or its own).
func primaryKeyOf(obj any) (uint64, bool) {
	v := reflect.ValueOf(obj)
	for v.Kind() == reflect.Ptr {
		if v.IsNil() {
			return 0, false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return 0, false
	}
	f := v.FieldByName("ID")
	if !f.IsValid() {
		return 0, false
	}
	switch f.Kind() {
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return f.Uint(), true
	}
	return 0, false
}
