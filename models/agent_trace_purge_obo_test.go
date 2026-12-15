package models

import (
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
