package models

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Whichever side a link is looked up from, SQLite must find the logs of a call
// by its request or span id. By the App's index, 100 calls take minutes.
func TestCallSpansSQL_SQLitePlans(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(append(AnalyticsModels(), AgentTraceModels()...)...))
	for _, idx := range ConcurrentIndexes {
		if idx.Name == ChatRecordTraceSpanIndex {
			require.NoError(t, EnsureConcurrentIndex(t.Context(), db, idx))
		}
	}
	plan := func(query string, args ...any) string {
		var steps []string
		rows, err := db.Raw("EXPLAIN QUERY PLAN "+query, args...).Rows()
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
			steps = append(steps, detail)
		}
		return strings.Join(steps, "\n")
	}
	all := AgentTraceAppScope{AllApps: true}
	calls, callArgs := callSpansSQL(db, all, "r.id IN ?", []uint{1, 2})
	assert.Contains(t, plan(calls, callArgs...), "idx_proxy_logs_request_id")
	assert.Contains(t, plan(untracedCallsSQL(db, "r.id IN ?"), []uint{1, 2}), "idx_proxy_logs_request_id")
	span, spanArgs := callSpansSQL(db, all, "s.app_id = ? AND s.span_id = ?", 1, []byte("12345678"))
	session, sessionArgs := callSpansSQL(db, all, "s.app_id = ? AND s.session_id = ?", 1, "x")
	for _, p := range []string{plan(span, spanArgs...), plan(session, sessionArgs...)} {
		assert.Contains(t, p, "idx_proxy_logs_trace_span")
		assert.Contains(t, p, "idx_llm_chat_records_request_id")
		assert.Contains(t, p, ChatRecordTraceSpanIndex)
	}
	var fill string
	require.NoError(t, db.Callback().Update().After("gorm:update").Register("fill", func(tx *gorm.DB) {
		fill = tx.Dialector.Explain(tx.Statement.SQL.String(), tx.Statement.Vars...)
	}))
	_, err = FillProxyLogTraceIDs(db, 1, "t", []string{"a", "b"})
	require.NoError(t, err)
	assert.Contains(t, plan(fill), "idx_proxy_logs_trace_span")
}
