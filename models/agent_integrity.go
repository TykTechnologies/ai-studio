package models

import (
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Integrity of what coding agents are given: tool definitions and instruction
// files (Enterprise, TAS-110 and TAS-111). Edges send hashes, names and flags,
// never content or a directory. Hashes are keyed: two are comparable only when
// HashVersion and KeyID (LedgerKey) agree. Each namespace has its own versions
// and approvals: an edge of one says nothing about another's.

// IntegrityStatus is whether an administrator approved a version.
type IntegrityStatus string

const (
	IntegrityPending  IntegrityStatus = "pending"
	IntegrityApproved IntegrityStatus = "approved"
)

// IntegrityVersion is what the versions of tool definitions and instruction
// files have in common. The indexes on it are in ConcurrentIndexes.
type IntegrityVersion struct {
	Status IntegrityStatus `json:"status" gorm:"size:16;not null;default:'pending'"`
	// Flags are what the edge found in it, such as hidden characters.
	Flags       []string   `json:"flags" gorm:"type:text;serializer:json"`
	FirstSeenAt time.Time  `json:"first_seen_at" gorm:"not null"`
	LastSeenAt  time.Time  `json:"last_seen_at" gorm:"not null"`
	ApprovedBy  uint       `json:"approved_by" gorm:"not null;default:0"` // User.ID
	ApprovedAt  *time.Time `json:"approved_at,omitempty"`
	// LastAppID and LastSpanID are a call that had it (AgentTraceSpan), whose
	// captured payload a diff can use while it is kept. 0 and NULL: none.
	LastAppID  uint   `json:"last_app_id" gorm:"not null;default:0"`
	LastSpanID []byte `json:"last_span_id,omitempty"`
}

// ToolDefinitionPin is one version of a tool's definition. The same tool looks
// different in each agent and wire format, so each has its own. Server is ""
// for a tool of no MCP server, and for one whose name does not tell where the
// server's name ends (mcp_my_server_tool). Tool is "" for what an agent is told
// about the server as a whole (contextledger.Definition).
type ToolDefinitionPin struct {
	ID             uint   `json:"id" gorm:"primaryKey"`
	Namespace      string `json:"namespace" gorm:"size:255;not null;default:'default';uniqueIndex:idx_tool_definition_pins_version,priority:1"` // LedgerCall.EdgeNamespace
	AgentType      string `json:"agent_type" gorm:"size:64;not null;uniqueIndex:idx_tool_definition_pins_version,priority:2"`
	WireFormat     string `json:"wire_format" gorm:"size:32;not null;uniqueIndex:idx_tool_definition_pins_version,priority:3"`
	Server         string `json:"server" gorm:"size:255;not null;uniqueIndex:idx_tool_definition_pins_version,priority:4"`
	Tool           string `json:"tool" gorm:"size:255;not null;uniqueIndex:idx_tool_definition_pins_version,priority:5"`
	HashVersion    int16  `json:"hash_version" gorm:"not null;default:1;uniqueIndex:idx_tool_definition_pins_version,priority:6"`
	KeyID          int32  `json:"key_id" gorm:"not null;default:0;uniqueIndex:idx_tool_definition_pins_version,priority:7"`
	DefinitionHash []byte `json:"definition_hash" gorm:"not null;uniqueIndex:idx_tool_definition_pins_version,priority:8"`
	IntegrityVersion
}

// TableName pins the table name.
func (ToolDefinitionPin) TableName() string { return "tool_definition_pins" }

// InstructionFileVersion is one version of an instruction file, such as
// CLAUDE.md, wherever in its namespace it was seen: the same content in another
// checkout is the same version. Its flags are the content's, not a path's.
type InstructionFileVersion struct {
	ID          uint   `json:"id" gorm:"primaryKey"`
	Namespace   string `json:"namespace" gorm:"size:255;not null;default:'default';uniqueIndex:idx_instruction_file_versions_version,priority:1"` // LedgerCall.EdgeNamespace
	Name        string `json:"name" gorm:"size:255;not null;uniqueIndex:idx_instruction_file_versions_version,priority:2"`                        // the base name only
	HashVersion int16  `json:"hash_version" gorm:"not null;default:1;uniqueIndex:idx_instruction_file_versions_version,priority:3"`
	KeyID       int32  `json:"key_id" gorm:"not null;default:0;uniqueIndex:idx_instruction_file_versions_version,priority:4"`
	ContentHash []byte `json:"content_hash" gorm:"not null;uniqueIndex:idx_instruction_file_versions_version,priority:5"`
	// Confidence is the best of all sightings (contextledger.Confidence). A text
	// that was only ever low, so possibly pasted, has an alert only for what it
	// hides, and that ends with the retention.
	Confidence string `json:"confidence" gorm:"size:16;not null;default:'high'"`
	IntegrityVersion
}

// TableName pins the table name.
func (InstructionFileVersion) TableName() string { return "instruction_file_versions" }

// IntegrityKind is what an IntegrityAlert is about.
type IntegrityKind string

const (
	IntegrityToolDefinition  IntegrityKind = "tool_definition"  // ToolDefinitionPin
	IntegrityInstructionFile IntegrityKind = "instruction_file" // InstructionFileVersion
)

// States of an IntegrityAlert.
const (
	IntegrityAlertOpen     = "open"
	IntegrityAlertApproved = "approved"
	// IntegrityAlertNever is a version that was approved without ever having an
	// alert (ApproveIntegrityVersion). It is no alert, so no list has it, and is
	// kept for closedAlertKept.
	IntegrityAlertNever = "never_opened"
)

// IntegrityAlert is a version that needs an administrator's look. A version
// has one alert, however many sessions saw it (IntegrityAlertSession). An
// approval is of an instruction file's content, never of a path that hides
// something (contextledger.FlagPath): that opens the alert again, or one for a
// version that is approved.
type IntegrityAlert struct {
	ID        uint          `json:"id" gorm:"primaryKey"`
	Kind      IntegrityKind `json:"kind" gorm:"size:32;not null;uniqueIndex:idx_integrity_alerts_version,priority:1"`
	VersionID uint          `json:"version_id" gorm:"not null;uniqueIndex:idx_integrity_alerts_version,priority:2"`
	// PreviousVersionID is the approved version it differs from, NULL if none.
	// An instruction file never has one: files of other directories and
	// repositories have the same name.
	PreviousVersionID *uint      `json:"previous_version_id,omitempty"`
	Status            string     `json:"status" gorm:"size:16;not null;default:'open';index:idx_integrity_alerts_status,priority:1"`
	Flags             []string   `json:"flags" gorm:"type:text;serializer:json"`
	OpenedAt          time.Time  `json:"opened_at" gorm:"not null"`
	LastSeenAt        time.Time  `json:"last_seen_at" gorm:"not null;index:idx_integrity_alerts_status,priority:2"`
	ClosedBy          uint       `json:"closed_by" gorm:"not null;default:0"` // User.ID
	ClosedAt          *time.Time `json:"closed_at,omitempty"`
}

// TableName pins the table name.
func (IntegrityAlert) TableName() string { return "integrity_alerts" }

// IntegrityAlertSession is a session that saw an alert's version, keyed as
// WorkUnit is, with the first call that had it. It is kept as long as that call's
// trace is (PruneIntegritySessions), also when there is none.
type IntegrityAlertSession struct {
	AlertID   uint   `json:"alert_id" gorm:"primaryKey;autoIncrement:false"`
	AppID     uint   `json:"app_id" gorm:"primaryKey;autoIncrement:false;index:idx_integrity_alert_sessions_session,priority:1;index:idx_integrity_alert_sessions_app_session,priority:1;index:idx_integrity_alert_sessions_trace_session,priority:1;index:idx_integrity_alert_sessions_span,priority:1"`
	UserID    uint   `json:"user_id" gorm:"primaryKey;autoIncrement:false;index:idx_integrity_alert_sessions_session,priority:2"` // 0 = none
	SessionID string `json:"session_id" gorm:"primaryKey;size:255;index:idx_integrity_alert_sessions_session,priority:3;index:idx_integrity_alert_sessions_app_session,priority:2"`
	AgentType string `json:"agent_type" gorm:"size:64;not null;default:''"`
	SpanID    []byte `json:"span_id,omitempty" gorm:"index:idx_integrity_alert_sessions_span,priority:2"` // AgentTraceSpan of AppID
	IntegrityCaller
	// PathHash is the keyed hash of an instruction file's path. HidingPath: that
	// path hides something, and stays here also when the session has the file
	// under another one. Confidence is how sure the edge is, at best, that the
	// text was the file, and not pasted.
	PathHash   []byte    `json:"path_hash,omitempty"`
	HidingPath bool      `json:"hiding_path" gorm:"not null;default:false"`
	Confidence string    `json:"confidence" gorm:"size:16;not null;default:''"`
	SeenAt     time.Time `json:"seen_at" gorm:"not null;index:idx_integrity_alert_sessions_seen"`
}

// IntegrityCaller is what an erasure finds the IntegrityAlertSession of a call
// by when the call has no span, or none any more.
type IntegrityCaller struct {
	// TraceSession is the session agent tracing has the call in: the id the
	// client declared to it, which can differ from SessionID, or the
	// AgentTraceSession.ID once the span is deleted (linkIntegritySpans).
	TraceSession string `json:"trace_session" gorm:"size:255;not null;default:'';index:idx_integrity_alert_sessions_trace_session,priority:2"`
	// EndUser and OnBehalfOf are who the call was for, as on AgentTraceSpan, and
	// empty while Studio's agent tracing is off, as no erasure is possible then.
	// They are personal data: only for an erasure, never in an answer, an event
	// or a log.
	EndUser    string `json:"-" gorm:"size:255;not null;default:''"`
	OnBehalfOf string `json:"-" gorm:"size:255;not null;default:''"`
}

// TableName pins the table name.
func (IntegrityAlertSession) TableName() string { return "integrity_alert_sessions" }

// prepareIntegrityIndexes runs before the AutoMigrate of tables, which changes
// no index that is there: the unique indexes of versions had no namespace in
// schema 101. It drops those of the tables given only, as nothing else makes
// them again. It looks at the index, not at the table's column: when a migration
// stopped between the two, code of schema 101 that starts makes its index again.
//
// Every name has its schema: another one of the search path can be another
// Studio's.
func prepareIntegrityIndexes(db *gorm.DB, tables ...any) error {
	// Not Migrator().GetIndexes: on Postgres it mixes the schemas of a database.
	schema, columns := "main", "SELECT name FROM pragma_index_info(@index, @schema)"
	if db.Dialector.Name() == "postgres" {
		if err := db.Raw("SELECT COALESCE(current_schema(), '')").Scan(&schema).Error; err != nil {
			return fmt.Errorf("reading the current schema: %w", err)
		}
		columns = `SELECT a.attname FROM pg_catalog.pg_attribute a
			JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relname = @index AND n.nspname = @schema AND c.relkind = 'i'`
	}
	for _, table := range tables {
		var index string
		switch table.(type) {
		case *ToolDefinitionPin:
			index = "idx_tool_definition_pins_version"
		case *InstructionFileVersion:
			index = "idx_instruction_file_versions_version"
		default:
			continue
		}
		var names []string // none: no index
		if err := db.Raw(columns, sql.Named("index", index), sql.Named("schema", schema)).Scan(&names).Error; err != nil {
			return fmt.Errorf("reading the columns of %s: %w", index, err)
		}
		if len(names) == 0 || slices.Contains(names, "namespace") {
			continue
		}
		if err := db.Exec("DROP INDEX IF EXISTS " + pgx.Identifier{schema, index}.Sanitize()).Error; err != nil {
			return fmt.Errorf("dropping %s: %w", index, err)
		}
	}
	return nil
}
