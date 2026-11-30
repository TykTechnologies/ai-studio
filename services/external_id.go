package services

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/models/extref"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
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
// existing service paths (the ones POST and PATCH use), so hooks, secret
// encryption, derived fields and their own transactions stay as they are;
// they write on the db they are given (Apply's handle, with its context).
// Apply does not wrap them in a transaction of its own: it serializes the
// applies of one external_id with a lock (see Apply), so the atomicity of
// one apply is that of those paths. Anything that can refuse the request
// (unknown references, permissions) must be checked before Create or
// Update writes, as POST and PATCH do.
//
// desired has no id (Apply refuses one: ids are the server's). When a
// create loses a race to a writer that does not take the lock (a POST with
// the same external_id), Apply retries once from a shallow copy of desired
// as it was passed in, so changes a failed Create made to desired's own
// fields (timestamps, hook stamps, an inline association's id such as
// App.Credential.ID) are undone. Elements of slices or pointed-to structs
// are shared with that copy, so Create must not rely on them being
// unchanged after a failure: build association rows from desired's values
// (ids to link, specs) rather than saving desired's slices in place, or
// clear the ids it set when it fails.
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
	// A failed Create changes desired (timestamps, hook stamps, the ids of
	// association rows it wrote); the retry starts from this copy. It is
	// shallow: see ApplyAdapter.
	pristine := *desired

	db = db.WithContext(ctx)
	unlock, err := lockApply(ctx, db, a.Kind, extID, opts.LockTimeout)
	if err != nil {
		return none, err
	}
	res, err := func() (ApplyResult[T], error) {
		// Deferred: an adapter that panics (gin recovers it) must not
		// leave the external_id locked.
		defer unlock()
		return applyLocked(db, a, table, extID, desired, &pristine, opts)
	}()
	if err != nil {
		return none, err
	}
	if res.Changed && a.AfterCommit != nil {
		a.AfterCommit(res.Object, res.Created)
	}
	return res, nil
}

// applyLocked is Apply's decision and write, under the external_id's lock.
func applyLocked[T any, P externalRefPtr[T]](db *gorm.DB, a ApplyAdapter[T], table, extID string, desired P, pristine *T, opts ApplyOptions[T]) (ApplyResult[T], error) {
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			*desired = *pristine
		}
		res, err := applyOnce(db, a, table, extID, (*T)(desired), opts)
		if err != nil && attempt == 0 && models.IsUniqueViolation(err) && liveExternalID(db, table, extID) {
			// A writer that does not take the lock (a POST with this
			// external_id) created it first: apply again, now as an update
			// (or a no-op).
			continue
		}
		return res, err
	}
}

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

// lockApply takes the lock of (kind, extID) and returns its release.
//
// The in-process keyed mutex comes first on every engine, so a replica
// waits for one external_id with a single goroutine. On Postgres the
// advisory lock then serializes the replicas: pg_advisory_xact_lock in a
// transaction on a connection of the lock pool (applyLockPool), never of
// db's pool, so holding or waiting for a lock never takes a connection the
// applies need to write (a capped pool would otherwise starve them).
func lockApply(ctx context.Context, db *gorm.DB, kind ExternalKind, extID string, timeout time.Duration) (func(), error) {
	if timeout <= 0 {
		timeout = DefaultApplyLockTimeout
	}
	key := string(kind) + ":" + extID
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	releaseLocal, err := applyLocks.lock(waitCtx, key)
	if err != nil {
		return nil, lockWaitError(ctx, err)
	}
	if db.Dialector.Name() != "postgres" {
		return releaseLocal, nil
	}
	pool, err := applyLockPool(db)
	if err != nil {
		releaseLocal()
		return nil, err
	}
	// The connection is waited for at most until waitCtx ends; the
	// transaction lives on ctx (it holds the lock until the release) and
	// only the lock statement waits on waitCtx.
	conn, err := pool.Conn(waitCtx)
	if err != nil {
		releaseLocal()
		return nil, lockWaitError(ctx, err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		conn.Close()
		releaseLocal()
		return nil, err
	}
	if _, err := tx.ExecContext(waitCtx, "SELECT pg_advisory_xact_lock(hashtext($1))", key); err != nil {
		tx.Rollback()
		conn.Close()
		releaseLocal()
		return nil, lockWaitError(ctx, err)
	}
	return func() {
		tx.Rollback()
		conn.Close()
		releaseLocal()
	}, nil
}

// applyLockPoolSize caps each lock pool: the applies of different external
// IDs one replica runs at once (more wait for a lock connection, within
// their lock timeout).
const applyLockPoolSize = 16

var (
	applyLockPoolsMu sync.Mutex
	applyLockPools   = map[string]*sql.DB{}
)

// lockPoolDSN is the DSN of a lock pool: a URL DSN without its search_path,
// since advisory locks belong to the database, not a schema (databases
// opened on several schemas of one database share a lock pool).
func lockPoolDSN(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme == "" {
		return dsn
	}
	q := u.Query()
	if !q.Has("search_path") {
		return dsn
	}
	q.Del("search_path")
	u.RawQuery = q.Encode()
	return u.String()
}

// applyLockPool returns the connection pool Apply takes its Postgres
// advisory locks on: one per database (lockPoolDSN), opened on first use, separate from the
// database's own pool. A database opened without a DSN (on an existing
// connection) has no second pool to open; its locks use its own pool.
func applyLockPool(db *gorm.DB) (*sql.DB, error) {
	dsn := ""
	if d, ok := db.Dialector.(*postgres.Dialector); ok && d.Config != nil {
		dsn = d.Config.DSN
	}
	if dsn == "" {
		return db.DB()
	}
	dsn = lockPoolDSN(dsn)
	applyLockPoolsMu.Lock()
	defer applyLockPoolsMu.Unlock()
	if pool, ok := applyLockPools[dsn]; ok {
		return pool, nil
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(applyLockPoolSize)
	pool.SetMaxIdleConns(1)
	pool.SetConnMaxIdleTime(time.Minute)
	applyLockPools[dsn] = pool
	return pool, nil
}

// lockWaitError is the error of a lock wait that failed: the caller's own
// context ending, or ErrApplyLockTimeout.
func lockWaitError(ctx context.Context, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "canceling statement") {
		return ErrApplyLockTimeout
	}
	return err
}

// applyLocks is the in-process lock of each (kind, external_id) being
// applied (every engine; see lockApply).
var applyLocks = &keyedLocks{m: map[string]*keyedLock{}}

type keyedLocks struct {
	mu sync.Mutex
	m  map[string]*keyedLock
}

type keyedLock struct {
	ch   chan struct{}
	refs int
}

// lock takes key's lock, waiting at most until ctx ends.
func (k *keyedLocks) lock(ctx context.Context, key string) (func(), error) {
	k.mu.Lock()
	l := k.m[key]
	if l == nil {
		l = &keyedLock{ch: make(chan struct{}, 1)}
		k.m[key] = l
	}
	l.refs++
	k.mu.Unlock()
	select {
	case l.ch <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() {
				<-l.ch
				k.release(key, l)
			})
		}, nil
	case <-ctx.Done():
		k.release(key, l)
		return nil, ctx.Err()
	}
}

func (k *keyedLocks) release(key string, l *keyedLock) {
	k.mu.Lock()
	defer k.mu.Unlock()
	l.refs--
	if l.refs == 0 {
		delete(k.m, key)
	}
}

// liveExternalID reports whether a live row of table has extID.
func liveExternalID(db *gorm.DB, table, extID string) bool {
	var n int64
	err := db.Table(table).Where("external_id = ? AND deleted_at IS NULL", extID).Count(&n).Error
	return err == nil && n > 0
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
