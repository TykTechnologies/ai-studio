package models

import (
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// What tool rules decided, next to the steps of an agent trace (TAS-138). All
// IDs of a decision are what the client says. They are for display, and count
// only within the App, user, session and agent type of the decision.

// DecisionSession is a coding session as its tool decisions name it.
type DecisionSession struct {
	SessionKey
	AgentType string // the catalog's id
}

// decisionsBefore is how long before the first call of a session its decisions
// can have been made. Those of a client whose clock is further behind are not
// found.
const decisionsBefore = maxToolDecisionAhead

// SessionToolDecisions returns what was denied or asked about in the sessions,
// or would have been, the newest first and at most limit. started is when the
// first of the sessions did. A session without an App, a user, an id or an
// agent type has none.
func SessionToolDecisions(db *gorm.DB, sessions []DecisionSession, started time.Time, limit int) ([]ToolDecision, error) {
	var ids []string
	var same []string
	var args []any
	for _, s := range sessions {
		if s.AppID == 0 || s.UserID == 0 || s.SessionID == "" || s.AgentType == "" {
			continue
		}
		ids = append(ids, s.SessionID)
		same = append(same, "(session_id = ? AND app_id = ? AND user_id = ? AND agent_type = ?)")
		args = append(args, s.SessionID, s.AppID, s.UserID, s.AgentType)
	}
	if len(ids) == 0 {
		return nil, nil
	}
	var out []ToolDecision
	// The time is there so that not every partition is read.
	err := db.Where("decided_at >= ?", started.UTC().Add(-decisionsBefore)).
		Where("session_id IN ? AND outcome IN ?", ids, []string{"deny", "ask"}).
		Where(strings.Join(same, " OR "), args...).
		Order("decided_at DESC, decision_id DESC").Limit(limit).Find(&out).Error
	return out, err
}

// TraceToolStep is a span that stands for a tool call, and the spans that can
// be the model call that asked for it.
type TraceToolStep struct {
	SpanID, TraceID []byte
	ToolCallIDs     []string
	AskedBy         [][]byte
}

// TraceToolSteps returns the tool steps of a trace session that have one of the
// tool call ids, oldest first.
func TraceToolSteps(db *gorm.DB, appID uint, sessionID string, toolCallIDs []string) ([]TraceToolStep, error) {
	if len(toolCallIDs) == 0 {
		return nil, nil
	}
	// The column is a JSON list, nearly always of one id. The ids of decisions
	// have no character that JSON escapes.
	single := make([]string, len(toolCallIDs))
	for i, id := range toolCallIDs {
		single[i] = `["` + id + `"]`
	}
	var spans []AgentTraceSpan
	err := db.Select("span_id", "trace_id", "parent_span_id", "tool_call_ids").
		Where("app_id = ? AND session_id = ? AND kind IN ?", appID, sessionID, []string{"inferred_client_tool", "tool_call", "datasource_call"}).
		Where("tool_call_ids IN ? OR tool_call_ids LIKE ?", single, "%,%").
		Order("start_time, span_id").Find(&spans).Error
	if err != nil {
		return nil, err
	}
	var out []TraceToolStep
	var ids [][]byte
	at := map[string]int{}
	for _, s := range spans {
		if !slices.ContainsFunc(s.ToolCallIDs, func(id string) bool { return slices.Contains(toolCallIDs, id) }) {
			continue
		}
		step := TraceToolStep{SpanID: s.SpanID, TraceID: s.TraceID, ToolCallIDs: s.ToolCallIDs}
		if len(s.ParentSpanID) > 0 {
			step.AskedBy = append(step.AskedBy, s.ParentSpanID)
		}
		at[string(s.SpanID)] = len(out)
		ids, out = append(ids, s.SpanID), append(out, step)
	}
	links, err := ListAgentTraceSpanLinks(db, appID, ids, false)
	for _, l := range links {
		if l.LinkType == "caused_by" {
			step := &out[at[string(l.SpanID)]]
			step.AskedBy = append(step.AskedBy, l.LinkedSpanID)
		}
	}
	return out, err
}

// TraceCallOwner is a coding session and a model call of a trace that it made.
type TraceCallOwner struct {
	WorkUnitID uint
	SpanID     []byte
}

// TraceCallOwners returns which coding sessions made the given model calls of a
// trace session. The span's user has to be the session's too (spanUserSQL).
func TraceCallOwners(db *gorm.DB, scope AgentTraceAppScope, appID uint, sessionID string, spanIDs [][]byte) ([]TraceCallOwner, error) {
	if len(spanIDs) == 0 {
		return nil, nil
	}
	spans, args := callSpansSQL(db, scope, "s.app_id = ? AND s.session_id = ? AND s.span_id IN ? AND "+spanUserSQL, appID, sessionID, spanIDs)
	var out []TraceCallOwner
	err := db.Raw(`WITH spans AS (`+spans+`) SELECT DISTINCT t.id AS work_unit_id, spans.span_id
		FROM spans JOIN llm_chat_records r ON r.id = spans.call_id
		JOIN work_units t ON t.type = 'session' AND `+sessionCallOnSQL, args...).Scan(&out).Error
	return out, err
}

// TraceTurn is a turn of a coding session in a trace session.
type TraceTurn struct {
	WorkUnitID   uint
	ClientTurnID string
	TraceID      []byte
}

// TraceTurns returns where the turns with the client's ids are in a trace
// session, and whose they are, in the order of their first calls.
func TraceTurns(db *gorm.DB, scope AgentTraceAppScope, appID uint, sessionID string, turnIDs []string) ([]TraceTurn, error) {
	if len(turnIDs) == 0 {
		return nil, nil
	}
	spans, args := callSpansSQL(db, scope, "s.app_id = ? AND s.session_id = ? AND s.client_turn_id IN ? AND "+spanUserSQL, appID, sessionID, turnIDs)
	var out []TraceTurn
	err := db.Raw(`WITH spans AS (`+spans+`) SELECT t.id AS work_unit_id, a.client_turn_id, a.trace_id
		FROM spans JOIN agent_trace_spans a ON a.app_id = spans.app_id AND a.span_id = spans.span_id
		JOIN llm_chat_records r ON r.id = spans.call_id
		JOIN work_units t ON t.type = 'session' AND `+sessionCallOnSQL+`
		GROUP BY t.id, a.client_turn_id, a.trace_id ORDER BY MIN(a.start_time), a.trace_id`, args...).Scan(&out).Error
	return out, err
}

// spanUserSQL is the condition that the user who made a call, whom its usage
// record (r) has, is the user of its span (s), which is the owner of the App. The
// two differ for an App key that is used by others. They do not for an agent's
// sign-in, which is only accepted with an App of the same user
// (SignInAppRefusal), and all tool decisions come with such a sign-in.
const spanUserSQL = `s.user_id = r.identity_user_id`
