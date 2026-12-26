package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/extref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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
	ExternalKindProject       ExternalKind = "project"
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
	ExternalKindProject:       "projects",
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
	seenMissing := map[string]bool{}
	for _, e := range extIDs {
		id, ok := byExt[e]
		if !ok {
			if !seenMissing[e] {
				seenMissing[e] = true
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

// liveIDTables are the tables RequireLiveIDs checks, per kind: the
// external_id kinds and the relationship kinds that have no external_id
// yet (phase 2).
var liveIDTables = map[ExternalKind]string{
	"mcp_server":      "mcp_servers",
	"model_router":    "model_routers",
	"semantic_router": "semantic_routers",
	"user":            "users",
}

// RequireLiveIDs checks that every id names a live row of kind, for the
// numeric relationship ids of a create or apply input, before anything is
// written (design 4.4). Unknown ones come back as *ErrUnknownReferences,
// the error unknown external_id references give (Missing holds the ids as
// strings, in input order, without repeats), so the API answers both with
// the same 422. No ids is nil.
func RequireLiveIDs(db *gorm.DB, kind ExternalKind, ids []uint) error {
	if len(ids) == 0 {
		return nil
	}
	table := kind.Table()
	if table == "" {
		table = liveIDTables[kind]
	}
	if table == "" {
		return fmt.Errorf("%w %q", errUnknownExternalKind, kind)
	}
	var found []uint
	if err := db.Table(table).Where("id IN ? AND deleted_at IS NULL", ids).Pluck("id", &found).Error; err != nil {
		return err
	}
	live := make(map[uint]bool, len(found))
	for _, id := range found {
		live[id] = true
	}
	var missing []string
	seen := map[uint]bool{}
	for _, id := range ids {
		if !live[id] && !seen[id] {
			seen[id] = true
			missing = append(missing, strconv.FormatUint(uint64(id), 10))
		}
	}
	if len(missing) > 0 {
		return &ErrUnknownReferences{Kind: kind, Missing: missing}
	}
	return nil
}

// externalRefPtr is a pointer to a model embedding models.ExternalRef.
type externalRefPtr[T any] interface {
	*T
	extref.Holder
	SetExternalRef(externalID, managedBy string)
}

// ApplyAdapter wires one type to Apply. Create and Update are the type's
// existing service paths (the ones POST and PATCH use), so hooks, secret
// encryption, derived fields and their own transactions stay as they are;
// they write on the db they are given (Apply's handle, with its context).
// Apply does not wrap them in a transaction of its own: it serializes the
// applies of one external_id with a lock (see Apply), so the atomicity of
// one apply is that of those paths. Anything that can refuse the request
// (unknown references, permissions) must be checked before Create or
// Update writes, as POST and PATCH do.
//
// desired has no id (Apply refuses one: ids are the server's). Applies
// are serialized by the lock, so a create can only lose a race to a writer
// that does not take it (a POST with the same external_id): Create then
// fails on the external_id index and Apply returns that error (the API
// answers 409 naming the existing object); applying again updates it.
type ApplyAdapter[T any] struct {
	// Kind is the type (its table and event object type).
	Kind ExternalKind
	// Load reads the live object id with everything Owned and Update need
	// (associations). Nil: db.First.
	Load func(db *gorm.DB, id uint) (*T, error)
	// Owned returns the operator-owned view of an object: the attributes
	// of the type's create input, normalised (nil and empty slices alike,
	// associations as sorted ids). Apply compares stored and desired by the
	// JSON of this view (plus managed_by) to detect a no-op. external_id
	// itself need not be in it. Required.
	Owned func(obj *T) any
	// Create creates desired (ExternalRef already set) through the type's
	// create path and returns the stored object. Required.
	Create func(db *gorm.DB, desired *T) (*T, error)
	// Update replaces stored's operator-owned attributes with desired's
	// through the type's update path and returns the stored object.
	// Server-owned fields (credentials, derived slugs, counters) come from
	// stored. Required.
	Update func(db *gorm.DB, stored, desired *T) (*T, error)
	// AfterCommit runs once the apply has written and released its lock,
	// only when it created or changed the object: system events, proxy
	// reloads, edge pushes the type's path does not do itself. Never on a
	// no-op. Optional.
	AfterCommit func(obj *T, created bool)
}

// DefaultApplyLockTimeout bounds the wait for another apply of the same
// external_id (ApplyOptions.LockTimeout).
const DefaultApplyLockTimeout = 30 * time.Second

// ErrApplyLockTimeout: another apply of the same external_id held it for
// longer than the lock timeout. The request can be retried.
var ErrApplyLockTimeout = errors.New("another apply of this external_id is in progress; retry later")

// ApplyOptions are the per-call options of Apply.
type ApplyOptions[T any] struct {
	// ManagedBy is stored as the object's managed_by. Empty keeps the
	// stored one (and is not compared).
	ManagedBy string
	// Precondition, when set, checks the stored object before an update
	// (the If-Match hook, p8a.13); return ErrPreconditionFailed when stale.
	// Not called on create.
	Precondition func(stored *T) error
	// LockTimeout bounds the wait for the external_id's lock; 0 is
	// DefaultApplyLockTimeout.
	LockTimeout time.Duration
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
// Applies of one (kind, external_id) are serialized by a lock held for the
// whole apply: an in-process keyed mutex, and on Postgres also, across
// replicas, pg_advisory_xact_lock in a short transaction of its own on a
// separate small lock pool (released when it ends, also on any error or a
// dropped connection, and correct behind transaction-mode poolers). The wait
// is bounded (ErrApplyLockTimeout). The writes themselves run through the
// adapter's paths on db, outside that transaction.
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

	db = db.WithContext(ctx)
	unlock, err := lockApply(ctx, db, a.Kind, extID, opts.LockTimeout)
	if err != nil {
		return none, err
	}
	res, err := func() (ApplyResult[T], error) {
		// Deferred: an adapter that panics (gin recovers it) must not
		// leave the external_id locked.
		defer unlock()
		return applyOnce(db, a, table, extID, (*T)(desired), opts)
	}()
	if err != nil {
		return none, err
	}
	if res.Changed && a.AfterCommit != nil {
		a.AfterCommit(res.Object, res.Created)
	}
	return res, nil
}

// applyOnce is Apply's decision and write, under the external_id's lock.
func applyOnce[T any](db *gorm.DB, a ApplyAdapter[T], table, extID string, desired *T, opts ApplyOptions[T]) (ApplyResult[T], error) {
	var none ApplyResult[T]
	id, found, err := findExternalID(db, table, extID)
	if err != nil {
		return none, err
	}
	if !found {
		obj, err := a.Create(db, desired)
		if err != nil {
			return none, err
		}
		return ApplyResult[T]{Object: obj, Created: true, Changed: true}, nil
	}
	stored, err := loadApplied(db, a, id)
	if err != nil {
		return none, err
	}
	if opts.Precondition != nil {
		if err := opts.Precondition(stored); err != nil {
			return none, err
		}
	}
	same, err := sameSpec(a, stored, desired, opts.ManagedBy)
	if err != nil {
		return none, err
	}
	if same {
		return ApplyResult[T]{Object: stored}, nil
	}
	obj, err := a.Update(db, stored, desired)
	if err != nil {
		return none, err
	}
	return ApplyResult[T]{Object: obj, Changed: true}, nil
}

// findExternalID returns the id of the live row of table with extID.
func findExternalID(db *gorm.DB, table, extID string) (uint, bool, error) {
	var ids []uint
	if err := db.Session(&gorm.Session{NewDB: true}).Table(table).
		Where("external_id = ? AND deleted_at IS NULL", extID).Limit(1).Pluck("id", &ids).Error; err != nil {
		return 0, false, err
	}
	if len(ids) == 0 {
		return 0, false, nil
	}
	return ids[0], true, nil
}

func loadApplied[T any](db *gorm.DB, a ApplyAdapter[T], id uint) (*T, error) {
	if a.Load != nil {
		return a.Load(db, id)
	}
	obj := new(T)
	if err := db.First(obj, id).Error; err != nil {
		return nil, err
	}
	return obj, nil
}

// sameSpec reports whether stored already matches desired: the same
// operator-owned view, and the same managed_by unless the apply leaves it
// as stored.
func sameSpec[T any](a ApplyAdapter[T], stored, desired *T, managedBy string) (bool, error) {
	// managed_by is provenance, not part of the spec: an apply that omits
	// it keeps the stored value (design 4.1), so it is compared only when
	// sent. Applies and UI PATCHes that omit it must not strip which tool
	// manages the object, and an omitted value must still be a no-op.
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
