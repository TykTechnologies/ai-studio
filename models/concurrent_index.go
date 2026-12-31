package models

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// table is the table idx is on, and rest what follows it in On.
func (idx ConcurrentIndex) table() (name, rest string) {
	name, rest, _ = strings.Cut(strings.TrimPrefix(idx.On, "ON "), " ")
	return name, rest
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
	// The calls of an agent trace step; only rows that have one, so a query must
	// repeat the condition (trace_span_id <> '').
	{Name: ChatRecordTraceSpanIndex, On: "ON llm_chat_records (trace_span_id) WHERE trace_span_id <> ''"},
	// The audit trail by kind of actor and by subject (TAS-119). The subject
	// is stored as sent and looked up ignoring case, so its index is on
	// lower(on_behalf_of), and a query must compare that expression:
	// LOWER(on_behalf_of) = LOWER(?).
	{Name: AuditActorTypeIndex, On: "ON audit_records (actor_type, timestamp)"},
	{Name: AuditOnBehalfOfIndex, On: "ON audit_records (lower(on_behalf_of), timestamp)"},
	// The agent trace calls of a declared end user, for an erasure; only rows
	// that have one, so a query must repeat the condition (end_user <> '').
	{Name: AgentTraceSpanEndUserIndex, On: "ON agent_trace_spans (end_user, app_id) WHERE end_user <> ''"},
	// The versions of tool definitions and instruction files (IntegrityVersion):
	// for the retention those nobody approved, and those that name a call; for
	// an erasure those that name one of its calls; and the approved ones of a tool
	// or file, of which a client can send any number of others. A query must use
	// approvedSQL.
	{Name: "idx_tool_definition_pins_status_seen", On: "ON tool_definition_pins (status, last_seen_at)"},
	{Name: "idx_tool_definition_pins_call_seen", On: "ON tool_definition_pins (last_seen_at) WHERE last_span_id IS NOT NULL"},
	{Name: "idx_tool_definition_pins_call", On: "ON tool_definition_pins (last_app_id, last_span_id)"},
	{Name: "idx_tool_definition_pins_approved", On: "ON tool_definition_pins (namespace, agent_type, wire_format, server, tool) WHERE status = 'approved'"},
	{Name: "idx_instruction_file_versions_status_seen", On: "ON instruction_file_versions (status, last_seen_at)"},
	{Name: "idx_instruction_file_versions_call_seen", On: "ON instruction_file_versions (last_seen_at) WHERE last_span_id IS NOT NULL"},
	{Name: "idx_instruction_file_versions_call", On: "ON instruction_file_versions (last_app_id, last_span_id)"},
	{Name: "idx_instruction_file_versions_approved", On: "ON instruction_file_versions (namespace, name) WHERE status = 'approved'"},
	// The decisions of a tool rule, newest first; only rows that have one. A
	// query must repeat the condition (pack_id <> ''), as for the session index.
	{Name: ToolDecisionRuleIndex, On: "ON tool_decisions (pack_id, rule_id, decided_at) WHERE pack_id <> ''"},
}

// ToolDecisionRuleIndex is on the rule columns of tool_decisions.
const ToolDecisionRuleIndex = "idx_tool_decisions_rule"

// AuditActorTypeIndex and AuditOnBehalfOfIndex index the actor_type and
// on_behalf_of columns of audit_records (AuditRecord).
const (
	AuditActorTypeIndex  = "idx_audit_actor_type_time"
	AuditOnBehalfOfIndex = "idx_audit_on_behalf_of_lower_time"
)

// The ChatRecord indexes are on the identity columns of llm_chat_records
// (AnalyticsIdentity) and others.
const (
	ChatRecordAgentIndex               = "idx_llm_chat_records_agent_time"
	ChatRecordIdentityUserIndex        = "idx_llm_chat_records_identity_user_time"
	ChatRecordSessionIndex             = "idx_llm_chat_records_session_time"
	ChatRecordAgentTypeIndex           = "idx_llm_chat_records_agent_type_time"
	ChatRecordUnexpectedAgentTypeIndex = "idx_llm_chat_records_unexpected_agent_type"
	ChatRecordVCSIndex                 = "idx_llm_chat_records_vcs"
	ChatRecordTraceSpanIndex           = "idx_llm_chat_records_trace_span"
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
	for _, idx := range ConcurrentIndexes {
		if ready, err := ConcurrentIndexReady(ctx, db, idx.Name); err != nil || !ready {
			return false, err
		}
	}
	return true, nil
}

// ConcurrentIndexReady reports so for the one with this name.
func ConcurrentIndexReady(ctx context.Context, db *gorm.DB, name string) (bool, error) {
	db = db.WithContext(ctx)
	if db.Dialector.Name() == "postgres" {
		_, valid, err := concurrentIndexState(db, name)
		return valid, err
	}
	var n int64
	if err := db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&n).Error; err != nil {
		return false, fmt.Errorf("check index %s: %w", name, err)
	}
	return n > 0, nil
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
// On a partitioned table, which Postgres builds no index on concurrently, each
// partition's index is built that way and attached to the parent's
// (buildPartitionedIndex).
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
		partitioned, err := isPartitioned(conn, idx)
		if err != nil {
			return err
		}
		if partitioned {
			return buildPartitionedIndex(ctx, conn, idx, exists)
		}
		return buildConcurrentIndex(ctx, conn, idx, exists)
	})
}

// partitionedIndexLockTimeout bounds the waits of buildPartitionedIndex's
// short statements: reads or writes of the table queue behind them.
const partitionedIndexLockTimeout = "2s"

// isPartitioned reports whether idx's table is a partitioned one.
func isPartitioned(db *gorm.DB, idx ConcurrentIndex) (partitioned bool, err error) {
	table, _ := idx.table()
	if err := db.Raw(`SELECT EXISTS (SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relname = ? AND n.nspname = current_schema() AND c.relkind = 'p')`, table).Scan(&partitioned).Error; err != nil {
		return false, fmt.Errorf("check table %s of index %s: %w", table, idx.Name, err)
	}
	return partitioned, nil
}

// buildPartitionedIndex builds idx on a partitioned table, on conn: on the
// parent alone, which leaves it invalid, then concurrently on each partition,
// attaching it to the parent's. The last one makes the parent's valid.
// Partitions created meanwhile get theirs from the parent. An interrupted
// build goes on with the partitions that are left. exists says that the
// parent's index is there, not valid yet.
func buildPartitionedIndex(ctx context.Context, conn *gorm.DB, idx ConcurrentIndex, exists bool) error {
	table, rest := idx.table()
	short := func(sql string) error {
		return conn.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("SET LOCAL lock_timeout = '" + partitionedIndexLockTimeout + "'").Error; err != nil {
				return err
			}
			return tx.Exec(sql).Error
		})
	}
	failed := func(step string, err error) error {
		if ctx.Err() != nil {
			logger.Infof("Building index %s was interrupted by shutdown; it goes on at the next start", idx.Name)
			return nil
		}
		return fmt.Errorf("build index %s on the partitions of %s (it is tried again later): %s: %w", idx.Name, table, step, err)
	}

	var left []struct {
		OID  uint32 `gorm:"column:oid"`
		Name string
	}
	readLeft := func() error {
		return conn.Raw(`SELECT c.oid, c.relname AS name FROM pg_inherits i
			JOIN pg_class c ON c.oid = i.inhrelid
			JOIN pg_class p ON p.oid = i.inhparent
			JOIN pg_namespace n ON n.oid = p.relnamespace
			WHERE p.relname = ? AND n.nspname = current_schema() AND NOT EXISTS (
				SELECT 1 FROM pg_index x JOIN pg_inherits a ON a.inhrelid = x.indexrelid
				WHERE x.indrelid = c.oid AND a.inhparent = to_regclass(?))
			ORDER BY c.relname`, table, idx.Name).Scan(&left).Error
	}
	if err := readLeft(); err != nil {
		return failed("list the partitions", err)
	}
	if exists && len(left) == 0 {
		// The partition the index was waiting for has been dropped. Postgres
		// makes the parent's index valid only when one is attached, so start
		// again.
		logger.Warnf("Index %s is invalid with every partition indexed; dropping it and building it again", idx.Name)
		if err := short("DROP INDEX IF EXISTS " + idx.Name); err != nil {
			return failed("drop the invalid index", err)
		}
		exists = false
	}
	if !exists {
		if err := short("CREATE INDEX IF NOT EXISTS " + idx.Name + " ON ONLY " + table + " " + rest); err != nil {
			return failed("create it on the parent", err)
		}
		if err := readLeft(); err != nil {
			return failed("list the partitions", err)
		}
	}
	for _, part := range left {
		// Named by the partition's OID: short, and the same at the next attempt.
		child := ConcurrentIndex{
			Name: fmt.Sprintf("%s_%d", idx.Name, part.OID),
			On:   `ON "` + strings.ReplaceAll(part.Name, `"`, `""`) + `" ` + rest,
		}
		found, valid, err := concurrentIndexState(conn, child.Name)
		if err != nil {
			return failed("partition "+part.Name, err)
		}
		if !valid {
			if found {
				building, err := concurrentIndexBuilding(conn, child.Name)
				if err != nil {
					return failed("partition "+part.Name, err)
				}
				if building {
					return nil // checked again later
				}
			}
			if err := buildConcurrentIndex(ctx, conn, child, found); err != nil {
				return failed("partition "+part.Name, err)
			}
			// It also returns nil when stopped, or when another session is
			// building the index.
			if _, valid, err = concurrentIndexState(conn, child.Name); err != nil || !valid {
				if err != nil {
					return failed("partition "+part.Name, err)
				}
				return nil
			}
		}
		if err := short("ALTER INDEX " + idx.Name + " ATTACH PARTITION " + child.Name); err != nil {
			return failed("attach the index of partition "+part.Name, err)
		}
	}
	return nil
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
