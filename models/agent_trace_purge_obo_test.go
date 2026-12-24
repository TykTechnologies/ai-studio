package models

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A right-to-erasure purge finds the sessions of an end user declared by
// the client, of an on-behalf-of subject, and with any span on behalf of
// them, within the caller's Apps (SQLite and, with DATABASE_URL, Postgres).
func TestAgentTraceSessionsOfEndUser_OnBehalfOf(t *testing.T) {
	agentTraceDBs(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC()
		session := func(id string, app uint, endUser, obo string) {
			require.NoError(t, db.Create(&AgentTraceSession{ID: id, AppID: app, EndUser: endUser, OnBehalfOf: obo,
				ActingAgent: "agent-1", Source: "inferred", Status: "closed", StartedAt: now, LastActivityAt: now,
				ContentMode: "metadata", RetentionUntil: now.Add(time.Hour)}).Error)
		}
		span := func(id byte, app uint, sessionID, obo string) {
			require.NoError(t, db.Create(&AgentTraceSpan{AppID: app, SpanID: []byte{id, 0, 0, 0, 0, 0, 0, 1},
				TraceID: []byte{1}, SessionID: sessionID, Kind: "llm", Name: "chat", StartTime: now, Status: "ok",
				OnBehalfOf: obo, ActingAgent: "agent-1", ContentState: "metadata"}).Error)
		}
		const jane = "jane@example.com"
		session("declared", 7, jane, "")
		session("obo", 7, "", jane)
		session("span-only", 7, "", "bob@example.com")
		span(1, 7, "span-only", "bob@example.com")
		span(2, 7, "span-only", jane)
		session("bob", 7, "bob@example.com", "bob@example.com")
		span(3, 7, "bob", "bob@example.com")
		session("other-app", 8, "", jane)
		span(4, 8, "other-app", jane)

		ids := func(scope AgentTraceAppScope) []string {
			got, err := AgentTraceSessionsOfEndUser(db, scope, jane)
			require.NoError(t, err)
			out := make([]string, 0, len(got))
			for _, s := range got {
				out = append(out, s.ID)
			}
			sort.Strings(out)
			return out
		}
		assert.Equal(t, []string{"declared", "obo", "span-only"}, ids(AgentTraceAppScope{AppIDs: []uint{7}}))
		assert.Equal(t, []string{"declared", "obo", "other-app", "span-only"}, ids(AgentTraceAppScope{AllApps: true}))
		assert.Empty(t, ids(AgentTraceAppScope{}), "no Apps in scope matches nothing")

		var stored AgentTraceSpan
		require.NoError(t, db.Where("app_id = ? AND session_id = ?", 7, "bob").First(&stored).Error)
		assert.Equal(t, "bob@example.com", stored.OnBehalfOf)
		assert.Equal(t, "agent-1", stored.ActingAgent)
	})
}

// A subject or actor wider than the 255-byte columns is stored cut by
// BoundTraceIdentity, and an erasure for the full subject still finds it
// (SQLite and Postgres). Subjects that share the kept prefix stay distinct.
func TestAgentTraceSessionsOfEndUser_LongSubject(t *testing.T) {
	agentTraceDBs(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC()
		prefix := strings.Repeat("é", 300) // multi-byte: the cut keeps whole runes
		long, sibling := prefix+"-jane", prefix+"-bob"
		require.LessOrEqual(t, len(BoundTraceIdentity(long)), 255)
		require.True(t, utf8.ValidString(BoundTraceIdentity(long)))
		require.Equal(t, strings.Repeat("a", 255), BoundTraceIdentity(strings.Repeat("a", 255)))
		require.NotEqual(t, BoundTraceIdentity(long), BoundTraceIdentity(sibling))
		require.Equal(t, "short", BoundTraceIdentity("short"))
		require.Equal(t, "a�b", BoundTraceIdentity("a\xffb"))

		for i, obo := range []string{long, sibling} {
			id := []string{"jane", "bob"}[i]
			require.NoError(t, db.Create(&AgentTraceSession{ID: id, AppID: 7, OnBehalfOf: BoundTraceIdentity(obo),
				ActingAgent: BoundTraceIdentity(strings.Repeat("a", 400)), Source: "inferred", Status: "closed",
				StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now.Add(time.Hour)}).Error)
		}
		require.NoError(t, db.Create(&AgentTraceSpan{AppID: 7, SpanID: []byte{9, 0, 0, 0, 0, 0, 0, 1},
			TraceID: []byte{1}, SessionID: "bob", Kind: "llm", Name: "chat", StartTime: now, Status: "ok",
			OnBehalfOf: BoundTraceIdentity(long), ContentState: "metadata"}).Error)

		got, err := AgentTraceSessionsOfEndUser(db, AgentTraceAppScope{AllApps: true}, long)
		require.NoError(t, err)
		ids := []string{}
		for _, s := range got {
			ids = append(ids, s.ID)
		}
		sort.Strings(ids)
		assert.Equal(t, []string{"bob", "jane"}, ids, "the subject's session and the session with a span on their behalf")

		got, err = AgentTraceSessionsOfEndUser(db, AgentTraceAppScope{AllApps: true}, sibling)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "bob", got[0].ID)
	})
}

// The calls of an end user in a session of several are found through the
// spans' end user, long identifiers as they are stored, and the lookup can use
// its index on both engines. NULL (written before the column) matches nobody.
func TestAgentTraceSessionsOfEndUser_SpanEndUser(t *testing.T) {
	agentTraceDBs(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, EnsureConcurrentIndex(context.Background(), db, concurrentIndex(t, AgentTraceSpanEndUserIndex)))
		now, long := time.Now().UTC(), strings.Repeat("j", 300)+"@example.com"
		for i, user := range []*string{new("jane@example.com"), new(BoundTraceIdentity(long)), new(""), nil} {
			id := string(rune('a' + i))
			require.NoError(t, db.Create(&AgentTraceSession{ID: id, AppID: 7, EndUser: "bob@example.com", Source: "inferred", Status: "closed",
				StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now}).Error)
			require.NoError(t, db.Create(&AgentTraceSpan{AppID: 7, SpanID: []byte{byte(i), 1}, TraceID: []byte{1}, SessionID: id, Kind: "llm",
				Name: "chat", StartTime: now, Status: "ok", EndUser: user, ContentState: "metadata"}).Error)
		}
		for user, want := range map[string]string{"jane@example.com": "a", long: "b"} {
			for _, scope := range []AgentTraceAppScope{{AppIDs: []uint{7}}, {AllApps: true}} {
				got, err := AgentTraceSessionsOfEndUser(db, scope, user)
				require.NoError(t, err)
				require.Len(t, got, 1)
				assert.Equal(t, want, got[0].ID)
			}
			got, err := AgentTraceSessionsOfEndUser(db, AgentTraceAppScope{AppIDs: []uint{8}}, user)
			require.NoError(t, err)
			assert.Empty(t, got)
		}
		// Sessions c and d, their spans and every on_behalf_of name nobody.
		require.NoError(t, db.Model(&AgentTraceSession{}).Where("id IN ?", []string{"c", "d"}).Update("end_user", "").Error)
		got, err := AgentTraceSessionsOfEndUser(db, AgentTraceAppScope{AllApps: true}, "")
		require.NoError(t, err)
		assert.Empty(t, got, "an empty end user matches no session")

		explain, scan := "EXPLAIN QUERY PLAN ", ""
		if db.Dialector.Name() == "postgres" {
			explain, scan = "EXPLAIN ", "SET LOCAL enable_seqscan = off"
		}
		require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
			if scan != "" {
				require.NoError(t, tx.Exec(scan).Error)
			}
			rows, err := tx.Raw(explain+"SELECT session_id FROM agent_trace_spans WHERE end_user = ? AND end_user <> ''", "jane@example.com").Rows()
			require.NoError(t, err)
			defer rows.Close()
			cols, err := rows.Columns()
			require.NoError(t, err)
			var plan string
			for rows.Next() {
				vals := make([]any, len(cols))
				for i := range vals {
					vals[i] = new(any)
				}
				require.NoError(t, rows.Scan(vals...))
				plan += fmt.Sprint(*vals[len(vals)-1].(*any)) + "\n"
			}
			assert.Contains(t, plan, AgentTraceSpanEndUserIndex)
			return nil
		}))
	})
}

func concurrentIndex(t *testing.T, name string) ConcurrentIndex {
	for _, idx := range ConcurrentIndexes {
		if idx.Name == name {
			return idx
		}
	}
	t.Fatalf("no index %s", name)
	return ConcurrentIndex{}
}

// Deleting a session that is in the middle of a long one keeps the chain: the
// next session continues the one before it (SQLite and Postgres).
func TestPurgeAgentTraceSession_KeepsTheChain(t *testing.T) {
	agentTraceDBs(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now().UTC()
		for _, s := range []struct{ id, previous string }{{"s1", ""}, {"s2", "s1"}, {"s3", "s2"}} {
			require.NoError(t, db.Create(&AgentTraceSession{ID: s.id, AppID: 7, PreviousSessionID: s.previous, Source: "inferred",
				Status: "closed", StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now.Add(time.Hour)}).Error)
		}
		previous := func(id string) string {
			var s AgentTraceSession
			require.NoError(t, db.Where("id = ?", id).First(&s).Error)
			return s.PreviousSessionID
		}
		// A session of another App that names s2 is not s2's next one.
		require.NoError(t, db.Create(&AgentTraceSession{ID: "other", AppID: 8, PreviousSessionID: "s2", Source: "inferred",
			Status: "closed", StartedAt: now, LastActivityAt: now, ContentMode: "metadata", RetentionUntil: now.Add(time.Hour)}).Error)
		// A purge that fails at its last step, the session row, leaves the chain.
		fail := true
		require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:fail", func(tx *gorm.DB) {
			if fail && tx.Statement.Table == "agent_trace_sessions" {
				_ = tx.AddError(assert.AnError)
			}
		}))
		_, err := PurgeAgentTraceSession(db, 7, "s2")
		require.ErrorIs(t, err, assert.AnError)
		assert.Equal(t, "s2", previous("s3"))
		fail = false
		n, err := PurgeAgentTraceSession(db, 7, "s2")
		require.NoError(t, err)
		assert.EqualValues(t, 1, n, "the session row")
		assert.Equal(t, "s1", previous("s3"))
		assert.Equal(t, "s2", previous("other"))
		// A database from a development build can have NULL there.
		require.NoError(t, db.Exec("UPDATE agent_trace_sessions SET previous_session_id = NULL WHERE id = 's1'").Error)
		_, err = PurgeAgentTraceSession(db, 7, "s1")
		require.NoError(t, err)
		assert.Empty(t, previous("s3"))
	})
}
