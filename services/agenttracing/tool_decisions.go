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

// NoDecisionsReason says why a trace has no decisions. None of them says that
// tool rules decided nothing.
type NoDecisionsReason string

const (
	// NoCodingSession: no stored call of the trace is one of a coding session. No
	// coding agent made them, or retention has deleted their usage records.
	NoCodingSession NoDecisionsReason = "no_coding_session"
	// NoSignedInUser: the calls name no user, as usually with an App key
	// instead of the developer's sign-in.
	NoSignedInUser NoDecisionsReason = "no_user"
	// NoDecisionsFound: none is stored with the App, user, session and agent type
	// of the newest maxDecisionSources coding sessions.
	NoDecisionsFound NoDecisionsReason = "not_found"
)

// TraceDecisions is the decisions of a trace, oldest first.
type TraceDecisions struct {
	Rows []TraceDecision
	// More is set when there are others: Rows has only the latest. It doesn't say
	// that the trace has coding sessions beyond the newest maxDecisionSources, in
	// which decisions are not looked for.
	More bool
	// Missing is only there without Rows.
	Missing NoDecisionsReason
}

// ToolDecisions returns what tool rules denied, asked about or would have, in
// the coding sessions of a trace session.
//
// The client chooses a decision's IDs, so they only count within the App, user,
// session and agent type it is of. Its time places it nowhere, but one from more
// than a day before the coding sessions began is left out.
func (l Links) ToolDecisions(ctx context.Context, v Viewer, sessionID string) (out TraceDecisions, err error) {
	db, scope, err := l.open(ctx, v)
	if err != nil {
		return out, err
	}
	sess, err := models.GetAgentTraceSession(db, scope, sessionID)
	if err != nil {
		return out, notFound(err)
	}
	units, _, err := models.TraceCodingSessions(db, scope, sess.AppID, sess.ID, 0, maxDecisionSources)
	if err != nil {
		return out, err
	}
	if len(units) == 0 {
		out.Missing = NoCodingSession
		return out, nil
	}
	sources := make([]models.DecisionSession, len(units))
	unitOf := make(map[models.DecisionSession]uint, len(units))
	started, known := units[0].StartedAt, false
	for i, u := range units {
		sources[i] = models.DecisionSession{
			SessionKey: models.SessionKey{AppID: u.AppID, UserID: u.UserID, SessionID: u.ExternalKey},
			AgentType:  models.DeclaredAgentTypeID(u.AgentType),
		}
		unitOf[sources[i]] = u.ID
		known = known || u.UserID != 0
		if u.StartedAt.Before(started) {
			started = u.StartedAt
		}
	}
	rows, err := models.SessionToolDecisions(db, sources, started, maxTraceDecisions+1)
	if err != nil {
		return out, err
	}
	switch {
	case len(rows) > 0:
	case known:
		out.Missing = NoDecisionsFound
		return out, nil
	default:
		out.Missing = NoSignedInUser
		return out, nil
	}
	if len(rows) > maxTraceDecisions {
		rows, out.More = rows[:maxTraceDecisions], true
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
		return out, err
	}
	var askers [][]byte
	for _, s := range steps {
		askers = append(askers, s.AskedBy...)
	}
	asked, err := models.TraceCallOwners(db, scope, sess.AppID, sess.ID, askers)
	if err != nil {
		return out, err
	}
	found, err := models.TraceTurns(db, scope, sess.AppID, sess.ID, turns)
	if err != nil {
		return out, err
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

	out.Rows = make([]TraceDecision, len(rows))
	for i, d := range rows {
		unit := unitOf[models.DecisionSession{SessionKey: models.SessionKey{AppID: d.AppID, UserID: d.UserID, SessionID: d.SessionID}, AgentType: d.AgentType}]
		out.Rows[i] = TraceDecision{ToolDecision: d, Match: DecisionInSession}
		if s := stepOf[key{unit, d.ToolCallID}]; s.SpanID != nil {
			out.Rows[i].Match, out.Rows[i].SpanID, out.Rows[i].TraceID = DecisionAtStep, s.SpanID, s.TraceID
		} else if turn := turnOf[key{unit, strings.ToLower(d.TurnID)}]; turn != nil {
			out.Rows[i].Match, out.Rows[i].TraceID = DecisionInTurn, turn
		}
	}
	return out, nil
}
