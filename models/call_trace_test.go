package models_test

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	traceA = "0192a4c8-7f00-7000-8000-00000000000a"
	traceB = "0192a4c8-7f00-7000-8000-00000000000b"
	traceC = "0192a4c8-7f00-7000-8000-00000000000c"
)

var everyApp = models.AgentTraceAppScope{AllApps: true}

func onlyApps(ids ...uint) models.AgentTraceAppScope { return models.AgentTraceAppScope{AppIDs: ids} }

// eachTraceDB runs fn on each engine, with the tables of calls and traces.
func eachTraceDB(t *testing.T, fn func(t *testing.T, db *gorm.DB)) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, db.AutoMigrate(append(models.AnalyticsModels(), models.AgentTraceModels()...)...))
		fn(t, db)
	})
}

// tracedCall is a call with its request id, and a proxy log with the span id
// ("" = not traced).
func tracedCall(t *testing.T, db *gorm.DB, app, user uint, session, parent string, second int, request, span string) *models.LLMChatRecord {
	t.Helper()
	r := sessionCall(app, user, session, parent, second)
	r.RequestID = request
	storeCalls(t, db, r)
	require.NoError(t, db.Create(&models.ProxyLog{AppID: app, RequestID: request, TraceSpanID: span, TimeStamp: r.TimeStamp}).Error)
	return r
}

// callWithOwnSpan is tracedCall after the proxy log of a traced call was
// deleted: the span id is on the usage record alone.
func callWithOwnSpan(t *testing.T, db *gorm.DB, app, user uint, session, parent string, second int, request, span string) *models.LLMChatRecord {
	t.Helper()
	if span == "" {
		return tracedCall(t, db, app, user, session, parent, second, request, span)
	}
	r := sessionCall(app, user, session, parent, second)
	r.RequestID, r.TraceSpanID = request, span
	storeCalls(t, db, r)
	return r
}

type callFunc = func(t *testing.T, db *gorm.DB, app, user uint, session, parent string, second int, request, span string) *models.LLMChatRecord

// eachTracePath runs fn on each engine with calls that have their span id on
// the proxy log, and with calls that have it themselves.
func eachTracePath(t *testing.T, fn func(t *testing.T, db *gorm.DB, tracedCall callFunc)) {
	for name, call := range map[string]callFunc{"proxy log": tracedCall, "own span": callWithOwnSpan} {
		t.Run(name, func(t *testing.T) {
			eachTraceDB(t, func(t *testing.T, db *gorm.DB) { fn(t, db, call) })
		})
	}
}

func traceSession(t *testing.T, db *gorm.DB, app uint, id string, second int) {
	t.Helper()
	at := sessionT0.Add(time.Duration(second) * time.Second)
	require.NoError(t, db.Create(&models.AgentTraceSession{ID: id, AppID: app, Source: "declared", Status: "active", StartedAt: at,
		LastActivityAt: at, ContentMode: "off", RetentionUntil: at.AddDate(0, 0, 30)}).Error)
}

func traceSpan(t *testing.T, db *gorm.DB, app uint, session, span string, second int) {
	t.Helper()
	id, err := hex.DecodeString(span)
	require.NoError(t, err)
	require.NoError(t, db.Create(&models.AgentTraceSpan{AppID: app, SpanID: id, TraceID: make([]byte, 16), SessionID: session, Kind: "llm",
		Name: "chat", StartTime: sessionT0.Add(time.Duration(second) * time.Second), Status: "ok", ContentState: "not_captured"}).Error)
}

func spanHex(n int) string { return fmt.Sprintf("%016x", n) }

func callTraces(t *testing.T, db *gorm.DB, scope models.AgentTraceAppScope, calls ...*models.LLMChatRecord) []models.CallTrace {
	t.Helper()
	ids := make([]uint, len(calls))
	for i, c := range calls {
		ids[i] = c.ID
	}
	found, err := models.CallTraces(db, scope, ids)
	require.NoError(t, err)
	out := make([]models.CallTrace, len(calls))
	for i, id := range ids {
		out[i] = found[id]
	}
	return out
}

func TestCallTraces(t *testing.T) {
	eachTraceDB(t, func(t *testing.T, db *gorm.DB) {
		traceSession(t, db, 1, traceA, 0)
		traceSession(t, db, 2, traceB, 0)
		traceSpan(t, db, 1, traceA, spanHex(1), 0)
		traceSpan(t, db, 2, traceB, spanHex(1), 0) // the same span id in another App
		traceSpan(t, db, 1, traceA, spanHex(9), 0) // no proxy log of App 1 has it

		one := tracedCall(t, db, 1, 7, "s", "", 0, "same", spanHex(1))
		two := tracedCall(t, db, 2, 7, "s", "", 0, "same", spanHex(1)) // and the same request id
		untraced := tracedCall(t, db, 1, 7, "s", "", 1, "untraced", "")
		noSpan := tracedCall(t, db, 1, 7, "s", "", 2, "no-span", spanHex(2))
		malformed := tracedCall(t, db, 1, 7, "s", "", 3, "malformed", "zz")
		noLog, noRequest := sessionCall(1, 7, "s", "", 4), sessionCall(1, 7, "s", "", 5)
		noLog.RequestID = "no-log"
		// Another App's log names this request id and a span id App 1 has.
		stolen := sessionCall(1, 7, "s", "", 6)
		stolen.RequestID = "stolen"
		// A log that was deleted is no log.
		purged := tracedCall(t, db, 1, 7, "s", "", 7, "purged", spanHex(1))
		storeCalls(t, db, noLog, noRequest, stolen)
		require.NoError(t, db.Create(&models.ProxyLog{AppID: 2, RequestID: "stolen", TraceSpanID: spanHex(9)}).Error)
		require.NoError(t, db.Create(&models.ProxyLog{AppID: 1, TraceSpanID: spanHex(9)}).Error)
		require.NoError(t, db.Where("request_id = ?", "purged").Delete(&models.ProxyLog{}).Error)
		// A failover attempt before the one that answered: one more log.
		require.NoError(t, db.Create(&models.ProxyLog{AppID: 1, RequestID: "same", TraceSpanID: spanHex(1), FailoverAttempt: 1}).Error)

		found := models.CallTrace{SessionID: traceA, SpanID: spanHex(1)}
		assert.Equal(t, []models.CallTrace{found, {SessionID: traceB, SpanID: spanHex(1)}, {Untraced: true}, {}, {}, {}, {}, {}, {}},
			callTraces(t, db, everyApp, one, two, untraced, noSpan, malformed, noLog, noRequest, stolen, purged))

		// A deleted call and one of the gateway's own have no trace, and are not
		// untraced either.
		var none []*models.LLMChatRecord
		for i, span := range []string{"", spanHex(1)} {
			deleted := tracedCall(t, db, 1, 7, "s", "", 8, fmt.Sprint("deleted-", i), span)
			require.NoError(t, db.Delete(deleted).Error)
			judge := tracedCall(t, db, 1, 7, "s", "", 9, fmt.Sprint("judge-", i), span)
			require.NoError(t, db.Model(judge).Update("interaction_type", models.GuardrailJudgeInteraction).Error)
			none = append(none, deleted, judge)
		}
		assert.Equal(t, make([]models.CallTrace, 4), callTraces(t, db, everyApp, none...))

		// A span outside the scope is as one that does not exist.
		assert.Equal(t, []models.CallTrace{found, {}, {}}, callTraces(t, db, onlyApps(1), one, two, noSpan))
		assert.Equal(t, []models.CallTrace{{}, {Untraced: true}}, callTraces(t, db, onlyApps(), one, untraced))
		assert.Empty(t, callTraces(t, db, everyApp))
	})
}

// The span id on the usage record counts before that of its proxy log, and
// only within its App.
func TestCallTraces_OwnSpan(t *testing.T) {
	eachTraceDB(t, func(t *testing.T, db *gorm.DB) {
		traceSession(t, db, 1, traceA, 0)
		traceSession(t, db, 2, traceB, 0)
		traceSpan(t, db, 1, traceA, spanHex(1), 0)
		traceSpan(t, db, 2, traceB, spanHex(1), 0) // the same span id in another App
		traceSpan(t, db, 2, traceB, spanHex(2), 0)
		traceSpan(t, db, 1, traceA, spanHex(3), 0)

		one := callWithOwnSpan(t, db, 1, 7, "s", "", 0, "same", spanHex(1))
		two := callWithOwnSpan(t, db, 2, 7, "s", "", 0, "same", spanHex(1))
		notMine := callWithOwnSpan(t, db, 1, 7, "s", "", 1, "not-mine", spanHex(2)) // only App 2 has it
		malformed := callWithOwnSpan(t, db, 1, 7, "s", "", 2, "malformed", "zz")
		// Its own id has no span; the log's, which has one, does not replace it.
		both := callWithOwnSpan(t, db, 1, 7, "s", "", 3, "both", spanHex(8))
		require.NoError(t, db.Create(&models.ProxyLog{AppID: 1, RequestID: "both", TraceSpanID: spanHex(3)}).Error)
		// Traced, whatever its log says.
		traced := callWithOwnSpan(t, db, 1, 7, "s", "", 4, "traced", spanHex(9))
		require.NoError(t, db.Create(&models.ProxyLog{AppID: 1, RequestID: "traced"}).Error)

		found := models.CallTrace{SessionID: traceA, SpanID: spanHex(1)}
		assert.Equal(t, []models.CallTrace{found, {SessionID: traceB, SpanID: spanHex(1)}, {}, {}, {}, {}},
			callTraces(t, db, everyApp, one, two, notMine, malformed, both, traced))
		assert.Equal(t, []models.CallTrace{found, {}}, callTraces(t, db, onlyApps(1), one, two), "outside the scope")
		assert.Equal(t, []models.CallTrace{{}}, callTraces(t, db, onlyApps(), one))
	})
}

func TestFillProxyLogTraceIDs(t *testing.T) {
	eachTraceDB(t, func(t *testing.T, db *gorm.DB) {
		trace, other := fmt.Sprintf("%032x", 1), fmt.Sprintf("%032x", 2)
		for name, l := range map[string]models.ProxyLog{
			"one":       {AppID: 1, TraceSpanID: spanHex(1)},
			"failover":  {AppID: 1, TraceSpanID: spanHex(1)},
			"two":       {AppID: 1, TraceSpanID: spanHex(2)},
			"known":     {AppID: 1, TraceSpanID: spanHex(2), TraceID: other},
			"not named": {AppID: 1, TraceSpanID: spanHex(3)},
			"untraced":  {AppID: 1},
			"other App": {AppID: 2, TraceSpanID: spanHex(1)},
		} {
			l.RequestID = name
			require.NoError(t, db.Create(&l).Error)
		}
		// As on a row from before the column.
		require.NoError(t, db.Exec("UPDATE proxy_logs SET trace_id = NULL WHERE request_id = 'two'").Error)
		logs := func() map[string]models.ProxyLog {
			var rows []models.ProxyLog
			require.NoError(t, db.Raw("SELECT * FROM proxy_logs").Scan(&rows).Error)
			out := map[string]models.ProxyLog{}
			for _, l := range rows {
				out[l.RequestID] = l
			}
			return out
		}
		want := logs()

		spans := []string{spanHex(1), "", spanHex(2)}
		n, err := models.FillProxyLogTraceIDs(db, 1, trace, spans)
		require.NoError(t, err)
		assert.EqualValues(t, 3, n)
		for _, name := range []string{"one", "failover", "two"} {
			l := want[name]
			l.TraceID = trace
			want[name] = l
		}
		assert.Equal(t, want, logs(), "nothing else changes, updated_at included")
		assert.Equal(t, []string{spanHex(1), "", spanHex(2)}, spans)

		for _, again := range []struct {
			trace string
			spans []string
		}{{other, spans}, {trace, []string{""}}, {trace, nil}, {"", []string{spanHex(3)}}} {
			n, err = models.FillProxyLogTraceIDs(db, 1, again.trace, again.spans)
			require.NoError(t, err)
			assert.Zero(t, n, again)
		}
		assert.Equal(t, want, logs())
	})
}

// Starting on a database from before the trace and call ids adds the columns,
// also to partitions that exist, and leaves the rows as they were.
func TestTraceIDColumnsUpgrade(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		start := func() {
			require.NoError(t, models.InitModels(db))
			require.NoError(t, db.AutoMigrate(append(models.AnalyticsModels(), models.AgentTraceModels()...)...))
			require.NoError(t, models.EnsureConcurrentIndexes(t.Context(), db))
		}
		start()
		traceSpan(t, db, 1, traceA, spanHex(1), 0)
		require.NoError(t, db.Create(&models.LLMChatRecord{Name: "old", RequestID: "r", TimeStamp: time.Now()}).Error)
		require.NoError(t, db.Create(&models.ProxyLog{ModelName: "old", RequestID: "r", TimeStamp: time.Now()}).Error)
		decisionPartitions(t, db, e)
		now := time.Now().UTC()
		_, err := models.SaveToolDecisions(db, []*models.ToolDecision{decision("old", now)}, now)
		require.NoError(t, err)

		require.NoError(t, db.Exec("DROP INDEX IF EXISTS "+models.ChatRecordTraceSpanIndex).Error)
		added := map[string]map[string]any{
			"llm_chat_records":  {"trace_span_id": nil},
			"proxy_logs":        {"trace_id": nil},
			"tool_decisions":    {"tool_call_id": "", "turn_id": ""},
			"agent_trace_spans": {"client_turn_id": nil},
		}
		row := func(table string) map[string]any {
			got := map[string]any{}
			require.NoError(t, db.Table(table).Take(&got).Error)
			return got
		}
		before := map[string]map[string]any{}
		for table, cols := range added {
			for col := range cols {
				require.NoError(t, db.Exec("ALTER TABLE "+table+" DROP COLUMN "+col).Error)
			}
			pgtest.FreshConnections(t, db)
			before[table] = row(table)
		}

		start()
		pgtest.FreshConnections(t, db)

		for table, cols := range added {
			after := row(table)
			for col, want := range cols {
				got, ok := after[col]
				assert.True(t, ok, "%s.%s", table, col)
				assert.Equal(t, want, got, "%s.%s", table, col)
				delete(after, col)
			}
			assert.Equal(t, before[table], after, table)
		}
		d := decision("new", now)
		d.ToolCallID, d.TurnID = "call_1", "turn_1"
		_, err = models.SaveToolDecisions(db, []*models.ToolDecision{d}, now)
		require.NoError(t, err)
		var got models.ToolDecision
		require.NoError(t, db.Where("decision_id = ?", "new").Take(&got).Error)
		assert.Equal(t, [2]string{"call_1", "turn_1"}, [2]string{got.ToolCallID, got.TurnID})

		ready, err := models.ConcurrentIndexReady(t.Context(), db, models.ChatRecordTraceSpanIndex)
		require.NoError(t, err)
		assert.True(t, ready)
	})
}

// The client's turn id stays inside: a trace's JSON has none.
func TestAgentTraceSpan_ClientTurnIDNotInJSON(t *testing.T) {
	turn := "0192a4c8-7f00-7000-8000-0000000000ff"
	out, err := json.Marshal(models.AgentTraceSpan{ClientTurnID: &turn})
	require.NoError(t, err)
	assert.NotContains(t, string(out), turn)
	assert.NotContains(t, string(out), "client_turn_id")
}

func TestSessionTraces(t *testing.T) {
	eachTracePath(t, func(t *testing.T, db *gorm.DB, tracedCall callFunc) {
		traceSession(t, db, 1, traceA, 0)
		traceSession(t, db, 1, traceB, 50)
		traceSession(t, db, 1, traceC, 90)
		for i, session := range []string{traceA, traceA, traceB, traceC} {
			traceSpan(t, db, 1, session, spanHex(i+1), 100-i) // later calls have earlier spans
		}
		// User 7's session: two calls in A, and its sub-agent's in B. User 8 sent
		// the same session id: C.
		tracedCall(t, db, 1, 7, "s", "", 0, "r1", spanHex(1))
		tracedCall(t, db, 1, 7, "s", "", 1, "r2", spanHex(2))
		tracedCall(t, db, 1, 7, "sub", "s", 2, "r3", spanHex(3))
		tracedCall(t, db, 1, 8, "s", "", 3, "r4", spanHex(4))
		main, sub, other := sessionUnit(t, db, 1, 7, "s"), sessionUnit(t, db, 1, 7, "sub"), sessionUnit(t, db, 1, 8, "s")

		traces := func(scope models.AgentTraceAppScope, unit uint, limit int) (out []string) {
			rows, _, err := models.SessionTraces(db, scope, unit, 0, limit)
			require.NoError(t, err)
			for _, r := range rows {
				assert.Equal(t, uint(1), r.AppID)
				out = append(out, fmt.Sprintf("%s calls=%d first=%x total=%d at=%d", r.SessionID[35:], r.Calls, r.FirstSpanID, r.Total,
					int(r.StartedAt.Sub(sessionT0).Seconds())))
			}
			return out
		}
		b, a := "b calls=1 first="+spanHex(3)+" total=2 at=50", "a calls=2 first="+spanHex(2)+" total=2 at=0"
		assert.Equal(t, []string{b, a}, traces(everyApp, main.ID, 10), "newest first")
		assert.Equal(t, []string{b}, traces(everyApp, main.ID, 1))
		assert.Equal(t, []string{"b calls=1 first=" + spanHex(3) + " total=1 at=50"}, traces(everyApp, sub.ID, 10))
		assert.Equal(t, []string{"c calls=1 first=" + spanHex(4) + " total=1 at=90"}, traces(everyApp, other.ID, 10))
		assert.Equal(t, []string{b, a}, traces(onlyApps(1, 2), main.ID, 10))
		assert.Empty(t, traces(onlyApps(2), main.ID, 10))
		assert.Empty(t, traces(onlyApps(), main.ID, 10))

		for offset, want := range []string{traceB, traceA, ""} {
			rows, total, err := models.SessionTraces(db, everyApp, main.ID, offset, 1)
			require.NoError(t, err)
			assert.EqualValues(t, 2, total, "also after the last page")
			if want == "" {
				assert.Empty(t, rows)
			} else if assert.Len(t, rows, 1) {
				assert.Equal(t, want, rows[0].SessionID)
			}
		}
		_, total, err := models.SessionTraces(db, onlyApps(2), main.ID, 5, 1)
		require.NoError(t, err)
		assert.Zero(t, total)
	})
}

func TestGetSessionTraceFacts(t *testing.T) {
	eachTracePath(t, func(t *testing.T, db *gorm.DB, tracedCall callFunc) {
		tracedCall(t, db, 1, 7, "s", "", 0, "r1", "")
		last := tracedCall(t, db, 1, 7, "sub", "s", 5, "r2", spanHex(1))
		f, err := models.GetSessionTraceFacts(db, sessionUnit(t, db, 1, 7, "s").ID)
		require.NoError(t, err)
		assert.EqualValues(t, 2, f.Calls)
		assert.EqualValues(t, 1, f.Untraced)
		assert.True(t, last.TimeStamp.Equal(f.LastCallAt), f.LastCallAt)

		f, err = models.GetSessionTraceFacts(db, 9999)
		require.NoError(t, err)
		assert.Equal(t, models.SessionTraceFacts{}, f)
	})
}

func TestTraceCodingSessions(t *testing.T) {
	eachTracePath(t, func(t *testing.T, db *gorm.DB, tracedCall callFunc) {
		traceSession(t, db, 1, traceA, 0)
		traceSession(t, db, 2, traceB, 0)
		for i := 1; i <= 4; i++ {
			traceSpan(t, db, 1, traceA, spanHex(i), i)
		}
		traceSpan(t, db, 2, traceB, spanHex(1), 0)
		// Two users who sent the same session id, and a sub-agent's session. The
		// same request and span ids in App 2.
		first := tracedCall(t, db, 1, 7, "s", "", 0, "r1", spanHex(1))
		tracedCall(t, db, 1, 7, "s", "", 1, "r2", spanHex(2))
		subCall := tracedCall(t, db, 1, 7, "sub", "s", 2, "r3", spanHex(3))
		theirs := tracedCall(t, db, 1, 8, "s", "", 3, "r4", spanHex(4))
		elsewhere := tracedCall(t, db, 2, 7, "s", "", 0, "r1", spanHex(1))
		// The gateway's own call for the same request is not the agent's.
		judge := sessionCall(1, 7, "s", "", 0)
		judge.RequestID, judge.InteractionType = "r1", models.GuardrailJudgeInteraction
		require.NoError(t, db.Create(judge).Error)
		mine, sub, other := sessionUnit(t, db, 1, 7, "s"), sessionUnit(t, db, 1, 7, "sub"), sessionUnit(t, db, 1, 8, "s")

		type row struct {
			unit, call uint
			calls      int64
			total      int64
		}
		sessions := func(scope models.AgentTraceAppScope, app uint, trace string, limit int) (out []row) {
			rows, _, err := models.TraceCodingSessions(db, scope, app, trace, 0, limit)
			require.NoError(t, err)
			for _, r := range rows {
				out = append(out, row{r.ID, r.FirstCallID, r.Calls, r.Total})
				assert.False(t, r.StartedAt.IsZero())
				assert.Equal(t, r.ID == sub.ID, r.ParentID != nil)
			}
			return out
		}
		all := []row{{other.ID, theirs.ID, 1, 3}, {sub.ID, subCall.ID, 1, 3}, {mine.ID, first.ID, 2, 3}}
		assert.Equal(t, all, sessions(everyApp, 1, traceA, 10), "newest first")
		assert.Equal(t, all[:2], sessions(onlyApps(1), 1, traceA, 2))
		assert.Equal(t, []row{{sessionUnit(t, db, 2, 7, "s").ID, elsewhere.ID, 1, 1}}, sessions(everyApp, 2, traceB, 10))
		assert.Empty(t, sessions(everyApp, 2, traceA, 10), "not that App's")
		assert.Empty(t, sessions(onlyApps(2), 1, traceA, 10))

		for offset, want := range []uint{other.ID, sub.ID, mine.ID, 0} {
			rows, total, err := models.TraceCodingSessions(db, everyApp, 1, traceA, offset, 1)
			require.NoError(t, err)
			assert.EqualValues(t, 3, total, "also after the last page")
			if want == 0 {
				assert.Empty(t, rows)
			} else if assert.Len(t, rows, 1) {
				assert.Equal(t, want, rows[0].ID)
			}
		}
		_, total, err := models.TraceCodingSessions(db, onlyApps(2), 1, traceA, 5, 1)
		require.NoError(t, err)
		assert.Zero(t, total)
	})
}

func TestSpanCalls(t *testing.T) {
	eachTracePath(t, func(t *testing.T, db *gorm.DB, tracedCall callFunc) {
		span, err := hex.DecodeString(spanHex(1))
		require.NoError(t, err)
		for app, trace := range map[uint]string{1: traceA, 2: traceB} {
			traceSession(t, db, app, trace, 0)
			traceSpan(t, db, app, trace, spanHex(1), 0)
		}
		// Two failover attempts of a session's call, stored out of order.
		second := tracedCall(t, db, 1, 7, "s", "", 1, "r1", spanHex(1))
		first := tracedCall(t, db, 1, 7, "s", "", 0, "r1", spanHex(1))
		noSession := tracedCall(t, db, 2, 0, "", "", 0, "r1", spanHex(1))

		calls := func(scope models.AgentTraceAppScope, app uint, limit int) (ids []uint, units []*uint) {
			rows, err := models.SpanCalls(db, scope, app, span, limit)
			require.NoError(t, err)
			for _, r := range rows {
				assert.Equal(t, "m", r.Name)
				assert.EqualValues(t, map[uint]int64{1: 2, 2: 1}[app], r.Total, "whatever the limit")
				ids, units = append(ids, r.ID), append(units, r.WorkUnitID)
			}
			return ids, units
		}
		unit := sessionUnit(t, db, 1, 7, "s").ID
		ids, units := calls(everyApp, 1, 10)
		assert.Equal(t, []uint{first.ID, second.ID}, ids, "the last attempt last")
		assert.Equal(t, []*uint{&unit, &unit}, units)
		ids, _ = calls(everyApp, 1, 1)
		assert.Equal(t, []uint{second.ID}, ids)
		ids, units = calls(onlyApps(2), 2, 10)
		assert.Equal(t, []uint{noSession.ID}, ids)
		assert.Equal(t, []*uint{nil}, units)
		ids, _ = calls(onlyApps(2), 1, 10)
		assert.Empty(t, ids)
	})
}
