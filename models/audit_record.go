package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/schema"
)

// RawJSON is a string column that already holds JSON. It marshals to the API
// as the JSON value itself (not a quoted string) so clients get an object.
// An empty value marshals as null.
type RawJSON string

// MarshalJSON emits the stored JSON verbatim, or null when empty or invalid.
func (r RawJSON) MarshalJSON() ([]byte, error) {
	if r == "" || !json.Valid([]byte(r)) {
		return []byte("null"), nil
	}
	return []byte(r), nil
}

// UnmarshalJSON accepts any JSON value and stores its raw bytes.
func (r *RawJSON) UnmarshalJSON(b []byte) error {
	if string(b) == "null" {
		*r = ""
		return nil
	}
	*r = RawJSON(b)
	return nil
}

// AuditRecord is one entry in the platform audit trail: a single request made
// to the management API, who made it, from where, what it touched, and what
// changed. The field set mirrors the Tyk Dashboard audit log (req_id, ip,
// user, action, method, url, status, diff, request_dump, response_dump) with
// resource identification added because AI Studio objects are typed.
//
// Records are append-only: there is no update path and retention is the only
// delete path. Deliberately not gorm.Model so there is no soft-delete column.
type AuditRecord struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	RequestID string    `gorm:"size:64;index:idx_audit_req_id" json:"req_id"`
	Timestamp time.Time `gorm:"index:idx_audit_ts" json:"timestamp"`

	// Actor
	IP        string `gorm:"size:64;index:idx_audit_ip" json:"ip"`
	UserID    uint   `gorm:"index:idx_audit_user_id" json:"user_id"`
	UserEmail string `gorm:"size:255;index:idx_audit_user_email" json:"user"`
	UserName  string `gorm:"size:255" json:"user_name"`
	UserAgent string `gorm:"size:512" json:"user_agent,omitempty"`
	// AuthMethod is how the actor authenticated: "session" (browser
	// cookie) or "api_key" (user API key); empty for unauthenticated
	// requests such as failed logins.
	AuthMethod string `gorm:"size:16;index:idx_audit_auth_method" json:"auth_method,omitempty"`
	// ActorType is what the actor is: AuditActorUser,
	// AuditActorServiceAccount or AuditActorAgent; empty where no actor is
	// known (failed logins, system records) and on rows from before it.
	ActorType string `gorm:"size:16" json:"actor_type,omitempty"`
	// OnBehalfOf is the subject an agent acted for, by the id its identity
	// provider gave it. Never a token or a claim set. Both columns are
	// indexed outside AutoMigrate (ConcurrentIndexes).
	OnBehalfOf string `gorm:"size:255" json:"on_behalf_of,omitempty"`
	// ActorVerification and SubjectVerification are how the actor and
	// OnBehalfOf were established: "verified", "asserted" (named by an agent
	// allowed to), "declared" (the caller's word, unchecked: not a fact) or
	// "none" (the record names no such identity). Empty where it was not
	// recorded, as on rows from before the columns.
	ActorVerification   string `gorm:"size:16" json:"actor_verification,omitempty"`
	SubjectVerification string `gorm:"size:16" json:"subject_verification,omitempty"`

	// What happened
	Action string `gorm:"size:128;index:idx_audit_action" json:"action"`
	Method string `gorm:"size:16;index:idx_audit_method" json:"method"`
	URL    string `gorm:"size:2048" json:"url"`
	Route  string `gorm:"size:255;index:idx_audit_route" json:"route"`
	Status int    `gorm:"index:idx_audit_status" json:"status"`

	// What it touched
	ResourceType string `gorm:"size:64;index:idx_audit_resource,priority:1" json:"resource_type"`
	ResourceID   string `gorm:"size:255;index:idx_audit_resource,priority:2" json:"resource_id"`
	ResourceName string `gorm:"size:255" json:"resource_name"`

	// Diff of changed fields for updates, and the final state for deletes.
	// Shape: {"field": {"old": <v>, "new": <v>}}. Sensitive columns are
	// redacted before storage.
	Diff RawJSON `gorm:"type:text" json:"diff"`

	// Populated only when detailed recording is enabled.
	RequestDump  RawJSON `gorm:"type:text" json:"request_dump"`
	ResponseDump RawJSON `gorm:"type:text" json:"response_dump"`

	Error      string `gorm:"size:1024" json:"error,omitempty"`
	DurationMs int64  `json:"duration_ms"`
}

// Actor types of an audit record (AuditRecord.ActorType).
const (
	AuditActorUser           = "user"
	AuditActorServiceAccount = "service_account"
	AuditActorAgent          = "agent"
)

// AuditActorType is the user's actor type in an audit record.
func (u *User) AuditActorType() string {
	switch {
	case u == nil:
		return ""
	case u.IsServiceAccount():
		return AuditActorServiceAccount
	}
	return AuditActorUser
}

// TableName matches the Tyk Dashboard audit collection name.
func (AuditRecord) TableName() string {
	return "audit_records"
}

// Create inserts a single audit record.
func (r *AuditRecord) Create(db *gorm.DB) error {
	return db.Create(r).Error
}

// AuditRecords is a slice helper for batch inserts.
type AuditRecords []AuditRecord

// CreateBatch inserts the records in batches of batchSize, each text bounded
// to its column first (bound). One record never costs the others: a batch the
// database refuses is written row by row, and the error counts the rows that
// are lost. Each try is a transaction of its own, a savepoint when db is
// one already, which a refusal then does not spoil on Postgres.
func (rs AuditRecords) CreateBatch(db *gorm.DB, batchSize int) error {
	if batchSize <= 0 {
		batchSize = 100
	}
	for i := range rs {
		rs[i].bound()
	}
	lost := 0
	var errs []error
	for batch := range slices.Chunk(rs, batchSize) {
		ids := make([]uint, len(batch))
		for i := range batch {
			ids[i] = batch[i].ID
		}
		err := db.Transaction(func(tx *gorm.DB) error { return tx.Create(&batch).Error })
		if err == nil {
			continue
		}
		if len(batch) == 1 || db.Exec("SELECT 1").Error != nil {
			// The database is not there: no row would do better.
			lost += len(batch)
			errs = append(errs, err)
			continue
		}
		for i := range batch {
			batch[i].ID = ids[i]
			if err := db.Transaction(func(tx *gorm.DB) error { return tx.Create(&batch[i]).Error }); err != nil {
				lost++
				errs = append(errs, fmt.Errorf("record %s: %w", batch[i].RequestID, err))
			}
		}
	}
	if lost > 0 {
		return fmt.Errorf("%d of %d audit records not stored: %w", lost, len(rs), errors.Join(errs...))
	}
	return nil
}

// auditTextColumns are the text fields of an AuditRecord by index, with the
// size of their column (0: no limit), read from the model itself.
var auditTextColumns = sync.OnceValue(func() map[int]int {
	out := map[int]int{}
	sch, err := schema.Parse(&AuditRecord{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		panic(fmt.Sprintf("audit record: %v", err)) // the model is fixed: found by any test
	}
	for _, f := range sch.Fields {
		if f.FieldType.Kind() == reflect.String {
			out[f.StructField.Index[0]] = f.Size
		}
	}
	return out
})

// bound makes every text valid for the database: valid UTF-8 without NUL
// bytes, no longer than its column. Postgres refuses the whole statement
// otherwise.
func (r *AuditRecord) bound() {
	v := reflect.ValueOf(r).Elem()
	for i, size := range auditTextColumns() {
		f := v.Field(i)
		s := f.String()
		if size == 0 {
			size = len(s)
		}
		f.SetString(clampString(s, size))
	}
}

// BoundAuditText is s as valid text without NUL bytes, cut to n bytes, for a
// column of an audit record.
func BoundAuditText(s string, n int) string { return clampString(s, n) }
