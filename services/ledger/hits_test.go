package ledger

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// flag stores a guardrail's event for a request about the tool calls with these
// ids.
func flag(t testing.TB, db *gorm.DB, g *gateway, app uint, request string, at time.Time, detector, severity string, toolIDs ...string) uint {
	t.Helper()
	meta := map[string]any{"action": "log", "request_id": request, "tool_names": []string{"named"}}
	refs := []string{}
	for _, id := range toolIDs {
		refs = append(refs, g.rec.ToolRef(id))
	}
	if len(refs) > 0 {
		meta[models.ComplianceToolRefsKey] = refs
	}
	raw, err := json.Marshal(meta)
	require.NoError(t, err)
	e := models.ComplianceEvent{AppID: app, FilterName: "guard", EventType: "guardrail." + detector, Severity: severity, Metadata: string(raw), TimeStamp: at}
	require.NoError(t, db.Create(&e).Error)
	return e.ID
}

func TestHits_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.ComplianceEvent{}, &models.ProxyLog{})) // analytics.Migrate
		h := newHub(t, db)
		g := h.session("s")
		start := g.at
		ask, use, result, use2, result2 := user("go"), toolCall("t1", "Read"), toolResult("t1", "a file"), toolCall("t2", "mcp__jira__search"), toolResult("t2", "an issue")
		g.call(ask, use)                                        // req-1
		g.call(ask, use, result, use2)                          // req-2
		g.call(ask, use, result, use2, result2, assistant("a")) // req-3
		rows := g.arrived()
		h.put(rows)
		var records []models.LLMChatRecord
		require.NoError(t, db.Order("id").Find(&records).Error)
		at := func(i int) time.Time { return g.at.Add(time.Duration(i) * time.Second) }
		key := models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}

		empty, err := ReadHits(t.Context(), db, key, start)
		require.NoError(t, err)
		assert.Empty(t, empty.Hits)

		// The first result is flagged in both calls that send it, by two detectors.
		flag(t, db, g, 1, "req-2", at(1), "injection", "critical", "t1")
		flag(t, db, g, 1, "req-2", at(1), "injection", "warning", "t1") // twice in a request
		flag(t, db, g, 1, "req-3", at(0), "injection", "warning", "t1") // and with another in between
		last := flag(t, db, g, 1, "req-3", at(2), "injection", "warning", "t1", "t2")
		flag(t, db, g, 1, "req-3", at(3), "pii", "info", "t1")
		// A tool call is flagged in the response, before it has a result.
		flag(t, db, g, 1, "req-1", at(-600), "command", "warning", "t1")
		// What is no tool's.
		flag(t, db, g, 1, "req-1", at(4), "prompt", "info")
		// A blocked request has only a log. Its result never got to the model.
		two, other := uint(2), uint(3)
		blocked := func(request, session string, user *uint, code int, when time.Time) {
			require.NoError(t, db.Create(&models.ProxyLog{AppID: 1, RequestID: request, ResponseCode: code, TimeStamp: when,
				AnalyticsIdentity: models.AnalyticsIdentity{SessionID: session, IdentityUserID: user}}).Error)
			flag(t, db, g, 1, request, at(5), "secret", "critical", "t9")
		}
		blocked("req-blocked", "s", &two, 400, at(5))
		blocked("req-first", "s", &two, 400, start.Add(-time.Hour))
		// Others': of another user, session and App, and with an id no request has.
		blocked("x-user", "s", &other, 400, at(5))
		blocked("x-nobody", "s", nil, 400, at(5))
		blocked("x-session", "s2", &two, 400, at(5))
		flag(t, db, g, 4, "req-2", at(1), "x-app", "critical", "t1")
		flag(t, db, g, 1, "x-unknown", at(1), "x-unknown", "critical", "t1")
		flag(t, db, g, 1, "", at(1), "x-none", "critical", "t1")

		got, err := ReadHits(t.Context(), db, key, start)
		require.NoError(t, err)
		assert.False(t, got.Truncated)
		assert.Nil(t, got.RawExpiredOn)
		say := func(h Hit) string {
			call := "-"
			if h.Result != nil {
				call = fmt.Sprint(h.Result.CallID)
			}
			return fmt.Sprintf("%s %s %s x%d %s %s", h.EventType, h.Severity, h.Action, h.Requests, h.Tool, call)
		}
		var said []string
		for _, h := range got.Hits {
			said = append(said, say(h))
		}
		second, third := records[1].ID, records[2].ID
		assert.Equal(t, []string{
			"guardrail.secret critical log x2 named -",
			"guardrail.prompt info log x1 named -",
			fmt.Sprintf("guardrail.pii info log x1 Read %d", second),
			fmt.Sprintf("guardrail.injection critical log x2 Read %d", second),
			fmt.Sprintf("guardrail.injection warning log x1 mcp__jira__search %d", third),
			fmt.Sprintf("guardrail.command warning log x1 Read %d", second),
		}, said)
		both := got.Hits[3]
		assert.Equal(t, last, both.EventID)
		assert.True(t, both.FirstAt.Equal(at(0)) && both.LastAt.Equal(at(2)), "%v to %v", both.FirstAt, both.LastAt)

		// The tool calls count them.
		tools, err := ReadToolResults(t.Context(), db, key, start, 0, 10)
		require.NoError(t, err)
		hits := map[string]int{}
		for _, r := range tools.Page {
			hits[r.Tool] = r.Hits
		}
		assert.Equal(t, map[string]int{"Read": 3, "mcp__jira__search": 1}, hits)
		tools, err = ReadToolResults(t.Context(), db, key, time.Time{}, 0, 10)
		require.NoError(t, err)
		require.Len(t, tools.Page, 2)
		assert.Zero(t, tools.Page[0].Hits+tools.Page[1].Hits, "not asked for")

		// Only the last events are read.
		some, err := readHits(t.Context(), db, key, start, 3, sizeLimit{maxCalls, maxBlocks})
		require.NoError(t, err)
		assert.True(t, some.Truncated)
		assert.Len(t, some.Hits, 2)

		// Without the raw rows the hits are still there.
		require.NoError(t, db.Create(&models.LedgerSessionRollup{AppID: 1, UserID: 2, SessionID: "s", StartedAt: start, EndedAt: start, UpdatedAt: start, RawExpiredOn: &start}).Error)
		got, err = ReadHits(t.Context(), db, key, start)
		require.NoError(t, err)
		require.NotNil(t, got.RawExpiredOn)
		assert.Len(t, got.Hits, 6)
		for _, h := range got.Hits {
			assert.Nil(t, h.Result)
		}
	})
}

// One event of a guardrail is about all it found in a request: a message can be in
// it together with the result of a tool call.
func TestHits_MessageAndToolResult_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(&models.ComplianceEvent{}, &models.ProxyLog{})) // analytics.Migrate
		h := newHub(t, db)
		g := h.session("s")
		start := g.at
		ask, use, result := user("go"), toolCall("t1", "Read"), toolResult("t1", "a file")
		g.call(ask, use)                                       // req-1
		g.call(ask, use, result, assistant("a"))               // req-2
		g.call(ask, use, result, assistant("a"), user("more")) // req-3
		h.put(g.arrived())
		var second models.LLMChatRecord
		require.NoError(t, db.Where("request_id = ?", "req-2").First(&second).Error)
		at := func(i int) time.Time { return g.at.Add(time.Duration(i) * time.Second) }
		event := func(request string, at time.Time, detector string, meta map[string]any) {
			meta["request_id"], meta["action"] = request, "log"
			raw, err := json.Marshal(meta)
			require.NoError(t, err)
			require.NoError(t, db.Create(&models.ComplianceEvent{AppID: 1, FilterName: "guard", EventType: detector, Severity: "warning", Metadata: string(raw), TimeStamp: at}).Error)
		}
		of := func(kinds ...string) map[string]any {
			meta := map[string]any{"kinds": kinds}
			if slices.Contains(kinds, "tool_result") {
				meta["tool_names"], meta[models.ComplianceToolRefsKey] = []string{"Read"}, []string{g.rec.ToolRef("t1")}
			}
			return meta
		}
		event("req-1", at(1), "card", of("text"))
		event("req-2", at(2), "card", of("text", "tool_result"))
		event("req-3", at(3), "card", of("text", "tool_result"))
		event("req-2", at(2), "result", of("tool_result"))
		event("req-2", at(2), "call", of("tool_call", "tool_result"))

		got, err := ReadHits(t.Context(), db, models.SessionKey{AppID: 1, UserID: 2, SessionID: "s"}, start)
		require.NoError(t, err)
		said := map[string]string{}
		for _, h := range got.Hits {
			call := uint(0)
			if h.Result != nil {
				call = h.Result.CallID
			}
			k := h.EventType + " " + h.Tool
			assert.NotContains(t, said, k)
			said[k] = fmt.Sprintf("x%d, %v to %v, call %d", h.Requests, h.FirstAt.Sub(g.at), h.LastAt.Sub(g.at), call)
		}
		assert.Equal(t, map[string]string{
			"card ":       "x3, 1s to 3s, call 0", // the message
			"card Read":   fmt.Sprintf("x2, 2s to 3s, call %d", second.ID),
			"result Read": fmt.Sprintf("x1, 2s to 2s, call %d", second.ID),
			"call Read":   fmt.Sprintf("x1, 2s to 2s, call %d", second.ID),
		}, said)
	})
}

// After a compaction a result that was kept is another one, and the ids of tool
// calls can come again in another thread.
func TestHitsOf_SameID(t *testing.T) {
	g := newGateway(t)
	ask, use, result := user("go"), toolCall("t1", "Read"), toolResult("t1", "a file")
	g.call(ask, use)
	second := g.call(ask, use, result, assistant("a"))
	compacted := g.call(user(reminder), use, result, assistant("b"))
	event := func(request string, at time.Time) hitEvent {
		ref := g.rows.blocks[len(g.rows.blocks)-1].ToolRef
		for _, b := range g.rows.blocks {
			if len(b.ToolRef) > 0 {
				ref = b.ToolRef
			}
		}
		return hitEvent{ComplianceEvent: models.ComplianceEvent{RequestID: &request, TimeStamp: at}, refs: []string{string(ref)}}
	}
	of := func(events ...hitEvent) (calls []uint) {
		for _, h := range hitsOf(events, rawLedger(g.arrived()).toolResultsOf(flagsOf(events), nil)) {
			if h.Result == nil {
				calls = append(calls, 0)
				continue
			}
			calls = append(calls, h.Result.CallID)
		}
		return calls
	}
	end := g.at.Add(time.Hour)
	assert.Equal(t, []uint{compacted, second}, of(event("req-3", end), event("req-2", end)), "two hits, by request")
	third := g.rows.calls[2].CalledAt
	assert.Equal(t, []uint{compacted, second, second}, append(of(event("blocked", end)), append(of(event("blocked", third.Add(-time.Second))), of(event("blocked", third.AddDate(0, 0, -1)))...)...), "by time")

	g.thread = "agent-1"
	fourth := g.call(user("task"), toolCall("t1", "Read"), toolResult("t1", "another"), assistant("c"))
	assert.Equal(t, []uint{0}, of(event("blocked", end)), "of which thread is not known")
	assert.Equal(t, []uint{fourth, second}, of(event("req-4", end), event("req-2", end)))
}
