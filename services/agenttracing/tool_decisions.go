package agenttracing

import (
	"context"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// DecisionMatch says how near a tool decision could be placed in a trace.
type DecisionMatch string

const (
	// DecisionAtStep: the step has the decision's tool call ID.
	DecisionAtStep DecisionMatch = "step"
	// DecisionInTurn: the turn has the decision's turn ID.
	DecisionInTurn DecisionMatch = "turn"
	// DecisionInSession: only the coding session is the same.
	DecisionInSession DecisionMatch = "session"
)

const (
	maxTraceDecisions  = 500
	maxDecisionSources = 100 // coding sessions of a trace
)

// TraceDecision is a tool decision and where in the trace it belongs.
type TraceDecision struct {
	models.ToolDecision
	Match   DecisionMatch
	SpanID  []byte // the step, for DecisionAtStep
	TraceID []byte // the turn, nil for DecisionInSession
}

// ToolDecisions returns what tool rules denied, asked about or would have, in
// the coding sessions of a trace session, oldest first. more is set when there
// are others: only the latest are returned.
//
// The client chooses a decision's IDs, so they only count within the App, user,
// session and agent type it is of. Its time is never used for a match.
func (l Links) ToolDecisions(ctx context.Context, v Viewer, sessionID string) (out []TraceDecision, more bool, err error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return nil, false, err
	}
	sess, err := models.GetAgentTraceSession(db, scope, sessionID)
	if err != nil {
		return nil, false, notFound(err)
	}
	units, total, err := models.TraceCodingSessions(db, scope, sess.AppID, sess.ID, 0, maxDecisionSources)
	if err != nil || len(units) == 0 {
		return nil, false, err
	}
	sources := make([]models.DecisionSession, len(units))
	unitOf := make(map[models.DecisionSession]uint, len(units))
	started := units[0].StartedAt
	for i, u := range units {
		sources[i] = models.DecisionSession{
			SessionKey: models.SessionKey{AppID: u.AppID, UserID: u.UserID, SessionID: u.ExternalKey},
			AgentType:  models.DeclaredAgentTypeID(u.AgentType),
		}
		unitOf[sources[i]] = u.ID
		if u.StartedAt.Before(started) {
			started = u.StartedAt
		}
	}
	rows, err := models.SessionToolDecisions(db, sources, started, maxTraceDecisions+1)
	if err != nil {
		return nil, false, err
	}
	more = total > int64(len(units))
	if len(rows) > maxTraceDecisions {
		rows, more = rows[:maxTraceDecisions], true
	}
	slices.Reverse(rows)

	var calls, turns []string
	for _, d := range rows {
		if d.ToolCallID != "" {
			calls = append(calls, d.ToolCallID)
		}
		if d.TurnID != "" {
			turns = append(turns, strings.ToLower(d.TurnID))
		}
	}
	steps, err := models.TraceToolSteps(db, sess.AppID, sess.ID, calls)
	if err != nil {
		return nil, false, err
	}
	var askers [][]byte
	for _, s := range steps {
		askers = append(askers, s.AskedBy...)
	}
	asked, err := models.TraceCallOwners(db, scope, sess.AppID, sess.ID, askers)
	if err != nil {
		return nil, false, err
	}
	found, err := models.TraceTurns(db, scope, sess.AppID, sess.ID, turns)
	if err != nil {
		return nil, false, err
	}

	type key struct {
		unit uint
		id   string
	}
	askedBy := map[string][]uint{} // the sessions, by model call
	for _, a := range asked {
		askedBy[string(a.SpanID)] = append(askedBy[string(a.SpanID)], a.WorkUnitID)
	}
	stepOf, turnOf := map[key]models.TraceToolStep{}, map[key][]byte{}
	for _, s := range steps {
		for _, asker := range s.AskedBy {
			for _, unit := range askedBy[string(asker)] {
				for _, id := range s.ToolCallIDs {
					if k := (key{unit, id}); stepOf[k].SpanID == nil { // the first one
						stepOf[k] = s
					}
				}
			}
		}
	}
	for _, t := range found {
		if k := (key{t.WorkUnitID, t.ClientTurnID}); turnOf[k] == nil {
			turnOf[k] = t.TraceID
		}
	}

	out = make([]TraceDecision, len(rows))
	for i, d := range rows {
		unit := unitOf[models.DecisionSession{SessionKey: models.SessionKey{AppID: d.AppID, UserID: d.UserID, SessionID: d.SessionID}, AgentType: d.AgentType}]
		out[i] = TraceDecision{ToolDecision: d, Match: DecisionInSession}
		if s := stepOf[key{unit, d.ToolCallID}]; s.SpanID != nil {
			out[i].Match, out[i].SpanID, out[i].TraceID = DecisionAtStep, s.SpanID, s.TraceID
		} else if turn := turnOf[key{unit, strings.ToLower(d.TurnID)}]; turn != nil {
			out[i].Match, out[i].TraceID = DecisionInTurn, turn
		}
	}
	return out, more, nil
}
