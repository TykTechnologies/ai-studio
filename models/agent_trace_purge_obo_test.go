package models

import (
	"sort"
	"testing"
	"time"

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
