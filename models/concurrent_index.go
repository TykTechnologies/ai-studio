package models

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ConcurrentIndex is an index on a table that can be large (analytics,
// logs), created outside AutoMigrate: AutoMigrate builds indexes with a
// plain CREATE INDEX, which blocks writes to the table for the whole build,
// and on a large table that is minutes to hours. AutoMigrate leaves indexes
// it does not declare alone, so these are not gorm tags.
type ConcurrentIndex struct {
	// Name is the index name, unique in the schema.
	Name string
	// On is the rest of the CREATE INDEX statement after the name, e.g.
	// "ON proxy_logs (time_stamp) WHERE deleted_at IS NULL"; the same text
	// must work on Postgres and SQLite.
	On string
}

// ProxyLogWindowIndex serves counts of proxy_logs over a time window by
// response code (the Compliance overview's total, 401 and 5xx counts): gorm
// adds deleted_at IS NULL to every ProxyLog query, and no gorm-tagged index
// covers it, so those counts read every row of the window. The partial
// index answers them from the index alone.
const ProxyLogWindowIndex = "idx_proxy_logs_window_code"

// ConcurrentIndexes are built by EnsureConcurrentIndexes, in this order.
// They need the analytics tables (analytics.Migrate).
var ConcurrentIndexes = []ConcurrentIndex{
	{Name: ProxyLogWindowIndex, On: "ON proxy_logs (time_stamp, response_code) WHERE deleted_at IS NULL"},
	// The block events of a window (the Compliance overview's policy
	// blocks): action = 'block' over the window, and the action IS NULL
	// events written before the column existed.
	{Name: ComplianceEventActionIndex, On: "ON compliance_events (action, time_stamp) WHERE deleted_at IS NULL"},
	// A request's compliance events, by the id its proxy log row carries.
	{Name: ComplianceEventRequestIDIndex, On: "ON compliance_events (request_id) WHERE deleted_at IS NULL"},
	// Spend by agent App and by resolved user (the identity usage report,
	// contract section 9); only rows that have one.
	{Name: ChatRecordAgentIndex, On: "ON llm_chat_records (agent_id, time_stamp) WHERE agent_id IS NOT NULL"},
	{Name: ChatRecordIdentityUserIndex, On: "ON llm_chat_records (identity_user_id, time_stamp) WHERE identity_user_id IS NOT NULL"},
	// The calls of a session, in order; only rows that have one. A query
	// must repeat the condition (session_id = ? AND session_id <> ''): with
	// the parameter alone, SQLite and a generic Postgres plan cannot use it.
	// It must also filter by App and user (app_id, identity_user_id): a
	// session id is the client's own and can repeat between callers, so
	// alone it can return another caller's calls.
	{Name: ChatRecordSessionIndex, On: "ON llm_chat_records (session_id, time_stamp) WHERE session_id <> ''"},
	// Spend by agent type (IdentityBudget).
	{Name: ChatRecordAgentTypeIndex, On: "ON llm_chat_records (agent_type_id, time_stamp) WHERE agent_type_id <> ''"},
	// The calls from an agent type their project doesn't expect, which the
	// leader looks for every few minutes. A query must use
	// UnexpectedAgentTypeSQL, not a parameter (see the session index).
	{Name: ChatRecordUnexpectedAgentTypeIndex, On: "ON llm_chat_records (project_id, time_stamp) WHERE " + UnexpectedAgentTypeSQL},
	// The calls for a repository, or for one of its revisions; only rows that
	// have one.
	{Name: ChatRecordVCSIndex, On: "ON llm_chat_records (vcs_repository_id, vcs_revision) WHERE vcs_repository_id IS NOT NULL"},
	// The audit trail by kind of actor and by subject (TAS-119). The subject
	// is stored as sent and looked up ignoring case, so its index is on
	// lower(on_behalf_of), and a query must compare that expression:
	// LOWER(on_behalf_of) = LOWER(?).
	{Name: AuditActorTypeIndex, On: "ON audit_records (actor_type, timestamp)"},
	{Name: AuditOnBehalfOfIndex, On: "ON audit_records (lower(on_behalf_of), timestamp)"},
	// The agent trace calls of a declared end user, for an erasure; only rows
	// that have one, so a query must repeat the condition (end_user <> '').
	{Name: AgentTraceSpanEndUserIndex, On: "ON agent_trace_spans (end_user, app_id) WHERE end_user <> ''"},
}

// AuditActorTypeIndex and AuditOnBehalfOfIndex index the actor_type and
// on_behalf_of columns of audit_records (AuditRecord).
const (
	AuditActorTypeIndex  = "idx_audit_actor_type_time"
	AuditOnBehalfOfIndex = "idx_audit_on_behalf_of_lower_time"
)

// The ChatRecord indexes are on the identity columns of llm_chat_records
// (AnalyticsIdentity).
const (
	ChatRecordAgentIndex               = "idx_llm_chat_records_agent_time"
	ChatRecordIdentityUserIndex        = "idx_llm_chat_records_identity_user_time"
	ChatRecordSessionIndex             = "idx_llm_chat_records_session_time"
	ChatRecordAgentTypeIndex           = "idx_llm_chat_records_agent_type_time"
	ChatRecordUnexpectedAgentTypeIndex = "idx_llm_chat_records_unexpected_agent_type"
	ChatRecordVCSIndex                 = "idx_llm_chat_records_vcs"
)

// UnexpectedAgentTypeSQL is the condition for chat records marked
// AgentTypeMismatchUnexpected, and of ChatRecordUnexpectedAgentTypeIndex.
const UnexpectedAgentTypeSQL = "agent_type_mismatch = '" + string(AgentTypeMismatchUnexpected) + "'"

// AgentTraceSpanEndUserIndex is on the end_user column of agent_trace_spans.
const AgentTraceSpanEndUserIndex = "idx_agent_trace_spans_end_user"

// ComplianceEventActionIndex and ComplianceEventRequestIDIndex index the
// action and request_id columns of compliance_events (ComplianceEvent).
const (
	ComplianceEventActionIndex    = "idx_compliance_events_action_time"
	ComplianceEventRequestIDIndex = "idx_compliance_events_request_id"
)

// BuildIndexesInBackground reports whether EnsureConcurrentIndexes should
// run in the background (on the leader replica): on Postgres it builds
// CONCURRENTLY, so writes go on and only the build itself takes time.
// SQLite has no concurrent build (and one process per database); it builds
// the indexes during startup.
func BuildIndexesInBackground(db *gorm.DB) bool {
	return db.Dialector.Name() == "postgres"
}

// EnsureConcurrentIndexes ensures every ConcurrentIndexes entry, one at a
// time. Studio runs it on every start, on the leader replica. It goes on
// past an index it cannot build and returns the errors joined; nil once ctx
// is cancelled.
func EnsureConcurrentIndexes(ctx context.Context, db *gorm.DB) error {
	var errs []error
	for _, idx := range ConcurrentIndexes {
		if err := EnsureConcurrentIndex(ctx, db, idx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// ConcurrentIndexesReady reports whether every ConcurrentIndexes entry
// exists and, on Postgres, is valid (a build has finished).
func ConcurrentIndexesReady(ctx context.Context, db *gorm.DB) (bool, error) {
	db = db.WithContext(ctx)
	for _, idx := range ConcurrentIndexes {
		if db.Dialector.Name() != "postgres" {
			var n int64
			if err := db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?", idx.Name).Scan(&n).Error; err != nil {
				return false, fmt.Errorf("check index %s: %w", idx.Name, err)
			}
			if n == 0 {
				return false, nil
			}
			continue
		}
		if _, valid, err := concurrentIndexState(db, idx.Name); err != nil || !valid {
			return false, err
		}
	}
	return true, nil
}

// EnsureConcurrentIndex creates idx if it is missing, and returns when it
// exists.
//
// On Postgres it builds with CREATE INDEX CONCURRENTLY, outside a
// transaction, so the table takes writes throughout; cancelling ctx (Studio
// stopping) cancels the build, which is not an error. A build that did not
// finish (cancelled, failed, the process killed) leaves an INVALID index,
// which Postgres keeps maintaining but never uses: the next attempt drops
// it (DROP INDEX CONCURRENTLY) and builds it again, unless another instance
// is building an index on the table right now (an administrator building it
// by hand). Studio makes attempts on every start and, until the indexes are
// valid, again every few minutes. Studio runs the builds on the leader replica only, so replicas
// sharing a database do not build, or drop, the same index at once.
//
// On SQLite it is a plain CREATE INDEX IF NOT EXISTS.
func EnsureConcurrentIndex(ctx context.Context, db *gorm.DB, idx ConcurrentIndex) error {
	db = db.WithContext(ctx)
	if db.Dialector.Name() != "postgres" {
		if err := db.Exec("CREATE INDEX IF NOT EXISTS " + idx.Name + " " + idx.On).Error; err != nil {
			return fmt.Errorf("create index %s: %w", idx.Name, err)
		}
		return nil
	}

	exists, valid, err := concurrentIndexState(db, idx.Name)
	if err != nil {
		return err
	}
	if valid {
		return nil
	}
	if exists {
		building, err := concurrentIndexBuilding(db, idx.Name)
		if err != nil {
			return err
		}
		if building {
			logger.Infof("Index %s is not built yet: another session is building an index on its table; it is checked again later", idx.Name)
			return nil
		}
	}
	// The build runs on one connection of its own with no statement or lock
	// timeout: a role- or database-level statement_timeout (common on
	// managed Postgres) would cancel a long build on every start and leave
	// an INVALID index that inserts keep maintaining and no query uses.
	// The connection goes back to the pool when the build ends, which
	// cancelling ctx (Studio stopping) makes it do at once.
	return db.Connection(func(conn *gorm.DB) error {
		for _, setting := range []string{"statement_timeout", "lock_timeout"} {
			var was string
			if err := conn.Raw("SHOW " + setting).Scan(&was).Error; err != nil {
				return fmt.Errorf("build index %s: show %s: %w", idx.Name, setting, err)
			}
			if err := conn.Exec("SET " + setting + " = 0").Error; err != nil {
				return fmt.Errorf("build index %s: set %s: %w", idx.Name, setting, err)
			}
			logger.Debugf("Building index %s with %s 0 (the session had %s)", idx.Name, setting, was)
		}
		// Put the session settings back before the connection returns to
		// the pool, even when ctx has ended.
		defer func() {
			rctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			conn.WithContext(rctx).Exec("RESET statement_timeout")
			conn.WithContext(rctx).Exec("RESET lock_timeout")
		}()
		return buildConcurrentIndex(ctx, conn, idx, exists)
	})
}

// buildConcurrentIndex drops the INVALID leftover of idx (when invalid)
// and builds idx concurrently, on conn.
func buildConcurrentIndex(ctx context.Context, conn *gorm.DB, idx ConcurrentIndex, invalid bool) error {
	if invalid {
		logger.Warnf("Index %s is invalid (an earlier build did not finish); dropping it and building it again", idx.Name)
		if err := conn.Exec("DROP INDEX CONCURRENTLY IF EXISTS " + idx.Name).Error; err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("drop invalid index %s: %w", idx.Name, err)
		}
	}

	logger.Infof("Building index %s concurrently; on a large table this can take a long time, and the table keeps taking writes meanwhile", idx.Name)
	started := time.Now()
	createSQL := "CREATE INDEX CONCURRENTLY IF NOT EXISTS " + idx.Name + " " + idx.On
	if err := conn.Exec(createSQL).Error; err != nil {
		if ctx.Err() != nil {
			logger.Infof("Building index %s was interrupted by shutdown; it is built again on the next start", idx.Name)
			return nil
		}
		// Another instance may have created it between our check and our
		// build: that is not a failure.
		if _, valid, stateErr := concurrentIndexState(conn, idx.Name); stateErr == nil && valid {
			return nil
		}
		if building, buildErr := concurrentIndexBuilding(conn, idx.Name); buildErr == nil && building {
			return nil
		}
		return fmt.Errorf("build index %s (it is tried again later, or create it by hand with %q): %w",
			idx.Name, createSQL, err)
	}
	logger.Infof("Built index %s in %s", idx.Name, time.Since(started).Round(time.Second))
	return nil
}

// concurrentIndexState reports whether the index exists in the current
// schema and whether it is valid (usable).
func concurrentIndexState(db *gorm.DB, name string) (exists, valid bool, err error) {
	var rows []struct{ Valid bool }
	if err := db.Raw(`SELECT i.indisvalid AS valid
		FROM pg_index i
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = ? AND n.nspname = current_schema()`, name).Scan(&rows).Error; err != nil {
		return false, false, fmt.Errorf("check index %s: %w", name, err)
	}
	if len(rows) == 0 {
		return false, false, nil
	}
	return true, rows[0].Valid, nil
}

// concurrentIndexBuilding reports whether another session is running a
// CREATE INDEX on the index's table. It matches the table, not the index:
// early in a concurrent build the progress row does not name the index yet
// while the invalid index is already in the catalog, and dropping it then
// would fail that build. Another index being built on the table defers this
// one to a later attempt.
func concurrentIndexBuilding(db *gorm.DB, name string) (bool, error) {
	var building bool
	if err := db.Raw(`SELECT EXISTS (
		SELECT 1 FROM pg_stat_progress_create_index p
		JOIN pg_index i ON i.indrelid = p.relid
		JOIN pg_class c ON c.oid = i.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = ? AND n.nspname = current_schema()
		  AND p.pid <> pg_backend_pid())`, name).Scan(&building).Error; err != nil {
		return false, fmt.Errorf("check index %s build progress: %w", name, err)
	}
	return building, nil
}
