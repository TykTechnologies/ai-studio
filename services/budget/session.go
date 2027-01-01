package budget

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// SessionCapData is one spend cap per coding session in a budget.sync event
// (models.SessionCap).
type SessionCapData struct {
	Scope   string `json:"scope"`
	ScopeID string `json:"scope_id"`
	// Amount is in the unit of the spend, like a budget.
	Amount float64 `json:"amount"`
	// AutonomyClass is the class of sessions that the cap is for, "" for every
	// session. The budget sync sends those with a class apart
	// (BudgetSyncPayload.SessionClassCaps).
	AutonomyClass string `json:"autonomy_class,omitempty"`
	models.BudgetExhaustion
}

// Name names the cap in an event by its kind and id, and its class if it has one,
// such as "project:7" or "agent_type:codex:autonomous".
func (c SessionCapData) Name() string {
	name := c.Scope + ":" + c.ScopeID
	if c.AutonomyClass != "" {
		name += ":" + c.AutonomyClass
	}
	return name
}

// Session is the coding session of a request, and what its caps depend on.
// ID, ParentID, AgentType and Autonomy are the client's word: they never raise
// a limit, and may stop a session earlier. A session counts within its App and
// its verified user, so nobody can use up another user's cap.
type Session struct {
	AppID, UserID uint // UserID 0: no verified user
	ID            string
	// ParentID is the session that started this one, whose caps it counts
	// towards and has to be within too.
	ParentID  string
	ProjectID uint // 0: none
	AgentType string
	// Autonomy is how the agent says it runs (agentident.Call), "" if nothing is
	// known. It can only add a cap.
	Autonomy string
}

type withoutCountKey struct{}

// WithoutCount marks a check of the budgets before the one that decides about the
// request, so that the metrics count the request once.
func WithoutCount(ctx context.Context) context.Context {
	return context.WithValue(ctx, withoutCountKey{}, true)
}

// Counts reports whether a check counts in the metrics.
func Counts(ctx context.Context) bool { return ctx.Value(withoutCountKey{}) == nil }
