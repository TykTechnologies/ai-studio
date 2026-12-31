package models

import (
	"encoding/hex"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The link between a usage record and the agent trace step of the same call
// (TAS-156). The two features keep their own stores and session ids, so calls
// are matched one by one, never by the session id a client sent.

// callLogOnSQL joins the proxy logs (p) of a usage record (r). An edge reports
// its request ids itself, so one counts only within its App. Without the plus
// signs, SQLite reads all logs of the App by its index instead of the few with
// the request id.
func callLogOnSQL(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return `p.request_id = r.request_id AND p.app_id = r.app_id AND r.request_id <> '' AND p.deleted_at IS NULL`
	}
	return `p.request_id = r.request_id AND +p.app_id = +r.app_id AND r.request_id <> '' AND +p.deleted_at IS NULL`
}

// linkedCallSQL is the condition for the usage records (r) that can have a
// trace: those of a session's usage, so not deleted and not the gateway's own.
func linkedCallSQL(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return `r.deleted_at IS NULL AND ` + NotOwnCallSQL("r.")
	}
	return `+r.deleted_at IS NULL AND ` + NotOwnCallSQL("r.")
}

// callSpansSQL is the one place that maps usage records (r) to trace spans (s):
// a row per call and span, with call_id, app_id, span_id, session_id and
// start_time. where is a condition on r or s, and args are its arguments. The
// gateway's own calls and spans outside scope are left out. Failover attempts
// share a span, so a span can have several calls.
//
// A usage record has its span id itself; one from before that column gets it
// from its proxy log.
func callSpansSQL(db *gorm.DB, scope AgentTraceAppScope, where string, args ...any) (string, []any) {
	inScope, all := "1 = 1", []any{}
	if !scope.AllApps {
		inScope = "1 = 0"
		if len(scope.AppIDs) > 0 {
			inScope, all = "s.app_id IN ?", append(all, scope.AppIDs)
		}
	}
	all = append(all, args...)
	columns := `r.id AS call_id, s.app_id, s.span_id, s.session_id, s.start_time FROM llm_chat_records r`
	cond := ` WHERE ` + linkedCallSQL(db) + ` AND ` + inScope + ` AND ` + where
	return `SELECT ` + columns + `
		JOIN agent_trace_spans s ON ` + spanOfSQL(db, "r") + cond + ` AND r.trace_span_id <> ''
		UNION ALL SELECT DISTINCT ` + columns + `
		JOIN proxy_logs p ON ` + callLogOnSQL(db) + ` AND p.trace_span_id <> ''
		JOIN agent_trace_spans s ON ` + spanOfSQL(db, "p") + cond + ` AND ` + noOwnSpanSQL, slices.Concat(all, all)
}

// spanOfSQL joins the span (s) that a usage record or proxy log names, in its
// own App. The id is compared both ways round, so that either side can be
// looked up by its index, and a malformed one does not fail the query.
func spanOfSQL(db *gorm.DB, of string) string {
	if db.Dialector.Name() == "postgres" {
		return `s.app_id = ` + of + `.app_id AND s.span_id = CASE WHEN ` + of + `.trace_span_id ~ '^[0-9a-f]{16}$' THEN decode(` + of + `.trace_span_id, 'hex') END
			AND ` + of + `.trace_span_id = encode(s.span_id, 'hex')`
	}
	return `s.app_id = +` + of + `.app_id AND s.span_id = unhex(` + of + `.trace_span_id) AND ` + of + `.trace_span_id = lower(hex(s.span_id))`
}

// noOwnSpanSQL is the condition for a usage record without a span id: one of an
// older schema, or of a call that was not traced.
const noOwnSpanSQL = `COALESCE(r.trace_span_id, '') = ''`

// CallTrace is what is known about the trace of a call.
type CallTrace struct {
	// SessionID and SpanID (hex) are the trace step, "" when none was found.
	SessionID string
	SpanID    string
	// Untraced is set when the call's proxy log says that it was not traced.
	Untraced bool
}

// CallTraces returns the trace of each of the calls, in a fixed number of
// queries. A call about which nothing is known is left out; one whose span is
// outside scope is as one whose span does not exist.
func CallTraces(db *gorm.DB, scope AgentTraceAppScope, callIDs []uint) (map[uint]CallTrace, error) {
	out := map[uint]CallTrace{}
	if len(callIDs) == 0 {
		return out, nil
	}
	var untraced []uint
	if err := db.Raw(untracedCallsSQL(db, "r.id IN ?"), callIDs).Scan(&untraced).Error; err != nil {
		return nil, err
	}
	for _, id := range untraced {
		out[id] = CallTrace{Untraced: true}
	}
	var found []struct {
		CallID    uint
		SpanID    []byte
		SessionID string
	}
	query, args := callSpansSQL(db, scope, "r.id IN ?", callIDs)
	if err := db.Raw(query+` ORDER BY start_time, span_id`, args...).Scan(&found).Error; err != nil {
		return nil, err
	}
	for _, f := range found {
		if out[f.CallID].SpanID == "" {
			out[f.CallID] = CallTrace{SessionID: f.SessionID, SpanID: hex.EncodeToString(f.SpanID)}
		}
	}
	return out, nil
}

// untracedCallsSQL is the ids of the calls that have a proxy log, but none with
// a span id, and have none themselves: they were not traced.
func untracedCallsSQL(db *gorm.DB, where string) string {
	return `SELECT r.id FROM llm_chat_records r JOIN proxy_logs p ON ` + callLogOnSQL(db) + `
		WHERE ` + linkedCallSQL(db) + ` AND ` + where + ` AND ` + noOwnSpanSQL + ` GROUP BY r.id HAVING MAX(COALESCE(p.trace_span_id, '')) = ''`
}

// SessionTrace is an agent trace session with calls of a coding session.
type SessionTrace struct {
	SessionID   string
	AppID       uint
	StartedAt   time.Time
	Calls       int64 // the coding session's calls in it
	FirstSpanID []byte
	Total       int64 // how many there are, on all pages
}

// SessionTraces returns the trace sessions with calls of a coding session or of
// the sessions it started, newest first: a page of them, and how many there are.
func SessionTraces(db *gorm.DB, scope AgentTraceAppScope, workUnitID uint, offset, limit int) ([]SessionTrace, int64, error) {
	spans, args := callSpansSQL(db, scope, "r.id IN (SELECT id FROM mine)")
	args = append([]any{[]uint{workUnitID}}, args...)
	var out []SessionTrace
	err := db.Raw(sessionTreeSQL+`, mine AS (SELECT r.id `+sessionTreeCallsSQL+`), spans AS (`+spans+`),
		ranked AS (SELECT app_id, session_id, span_id, COUNT(*) OVER (PARTITION BY session_id) AS calls,
			ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY start_time, span_id) AS place FROM spans)
		SELECT a.id AS session_id, a.app_id, a.started_at, k.calls, k.span_id AS first_span_id, COUNT(*) OVER () AS total
		FROM ranked k JOIN agent_trace_sessions a ON a.id = k.session_id AND a.app_id = k.app_id
		WHERE k.place = 1 ORDER BY a.started_at DESC, a.id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...).Scan(&out).Error
	if err != nil {
		return nil, 0, err
	}
	if len(out) > 0 {
		return out, out[0].Total, nil
	}
	if offset == 0 {
		return nil, 0, nil
	}
	// After the last page, no row says how many there are.
	_, total, err := SessionTraces(db, scope, workUnitID, 0, 1)
	return nil, total, err
}

// SessionTraceFacts says why a coding session may have no trace.
type SessionTraceFacts struct {
	Calls    int64
	Untraced int64 // of Calls, as CallTrace.Untraced
	// LastCallAt is the latest call, zero without calls.
	LastCallAt time.Time
}

// GetSessionTraceFacts returns the facts of a coding session, the sessions it
// started included.
func GetSessionTraceFacts(db *gorm.DB, workUnitID uint) (SessionTraceFacts, error) {
	var out SessionTraceFacts
	ids := []uint{workUnitID}
	if err := db.Raw(sessionTreeSQL+`, mine AS (SELECT r.id `+sessionTreeCallsSQL+`)
		SELECT (SELECT COUNT(*) FROM mine) AS calls,
			(SELECT COUNT(*) FROM (`+untracedCallsSQL(db, "r.id IN (SELECT id FROM mine)")+`) u) AS untraced`, ids).Scan(&out).Error; err != nil {
		return out, err
	}
	var last []LLMChatRecord
	err := db.Raw(sessionTreeSQL+` SELECT r.time_stamp `+sessionTreeCallsSQL+` ORDER BY r.time_stamp DESC LIMIT 1`, ids).Scan(&last).Error
	if len(last) > 0 {
		out.LastCallAt = last[0].TimeStamp
	}
	return out, err
}

// TraceCodingSession is a coding session with calls in a trace session.
type TraceCodingSession struct {
	WorkUnit
	Calls       int64 // its own calls in the trace
	FirstCallID uint
	Total       int64 // how many there are, on all pages
}

// TraceCodingSessions returns the coding sessions that made the calls of a
// trace session, newest first: a page of them, and how many there are. A
// sub-agent's session is one of its own.
func TraceCodingSessions(db *gorm.DB, scope AgentTraceAppScope, appID uint, sessionID string, offset, limit int) ([]TraceCodingSession, int64, error) {
	spans, args := callSpansSQL(db, scope, "s.app_id = ? AND s.session_id = ?", appID, sessionID)
	var out []TraceCodingSession
	err := db.Raw(`WITH spans AS (`+spans+`),
		ranked AS (SELECT t.id, r.id AS call_id, COUNT(*) OVER (PARTITION BY t.id) AS calls,
			ROW_NUMBER() OVER (PARTITION BY t.id ORDER BY spans.start_time, r.id) AS place
			FROM spans JOIN llm_chat_records r ON r.id = spans.call_id
			JOIN work_units t ON t.type = 'session' AND `+sessionCallOnSQL+`)
		SELECT w.*, k.calls, k.call_id AS first_call_id, COUNT(*) OVER () AS total
		FROM ranked k JOIN work_units w ON w.id = k.id
		WHERE k.place = 1 ORDER BY w.started_at DESC, w.id DESC LIMIT ? OFFSET ?`, append(args, limit, offset)...).Scan(&out).Error
	if err != nil {
		return nil, 0, err
	}
	if len(out) > 0 {
		return out, out[0].Total, nil
	}
	if offset == 0 {
		return nil, 0, nil
	}
	_, total, err := TraceCodingSessions(db, scope, appID, sessionID, 0, 1) // as SessionTraces
	return nil, total, err
}

// SpanCall is a usage record of a trace span.
type SpanCall struct {
	ID         uint
	WorkUnitID *uint // the coding session that made it, nil for none
	TimeStamp  time.Time
	LLMID      uint
	Name       string // the model
	Vendor     string
	Total      int64 // how many there are, whatever the limit
}

// SpanCalls returns the usage records of one trace span, oldest first: the
// latest limit of them. Failover attempts share a span.
func SpanCalls(db *gorm.DB, scope AgentTraceAppScope, appID uint, spanID []byte, limit int) ([]SpanCall, error) {
	spans, args := callSpansSQL(db, scope, "s.app_id = ? AND s.span_id = ?", appID, spanID)
	var out []SpanCall
	err := db.Raw(`WITH spans AS (`+spans+`)
		SELECT r.id, t.id AS work_unit_id, r.time_stamp, r.llm_id, r.name, r.vendor, COUNT(*) OVER () AS total
		FROM spans JOIN llm_chat_records r ON r.id = spans.call_id
		LEFT JOIN work_units t ON t.type = 'session' AND `+sessionCallOnSQL+`
		ORDER BY r.time_stamp DESC, r.id DESC LIMIT ?`, append(args, limit)...).Scan(&out).Error
	slices.Reverse(out)
	return out, err
}

// FillProxyLogTraceIDs sets the trace id (hex) of an App's proxy logs with one
// of the span ids (hex), where they have none yet, and returns how many it set.
// The writer of a log knows only a trace that the client declared; the others
// are decided when the calls are assembled into traces.
func FillProxyLogTraceIDs(db *gorm.DB, appID uint, traceID string, spanIDs []string) (int64, error) {
	// Every log of an untraced call has the empty span id.
	spanIDs = slices.DeleteFunc(slices.Clone(spanIDs), func(id string) bool { return id == "" })
	if traceID == "" || len(spanIDs) == 0 {
		return 0, nil
	}
	app := "app_id = ?"
	if db.Dialector.Name() != "postgres" {
		app = "+app_id = ?" // else SQLite reads all logs of the App
	}
	// Unscoped, as the condition on deleted_at would offer its index too.
	res := db.Unscoped().Model(&ProxyLog{}).Where("trace_span_id IN ? AND COALESCE(trace_id, '') = ''", spanIDs).Where(app, appID).
		UpdateColumn("trace_id", traceID)
	return res.RowsAffected, res.Error
}
