package budget

import (
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
)

type sessionCapKey struct{ scope, id, class string }

// SessionCaps are spend caps per coding session by what they are for. Edges
// enforce those that apply to a session (Of), and Studio shows the lowest one.
type SessionCaps map[sessionCapKey]SessionCapData

// NewSessionCaps returns the caps for every session, and those for a class of them.
func NewSessionCaps(all, byClass []SessionCapData) SessionCaps {
	caps := make(SessionCaps, len(all)+len(byClass))
	for _, c := range all {
		caps[sessionCapKey{c.Scope, c.ScopeID, c.AutonomyClass}] = c
	}
	for _, c := range byClass {
		if c.AutonomyClass != "" { // never one for every session
			caps[sessionCapKey{c.Scope, c.ScopeID, c.AutonomyClass}] = c
		}
	}
	return caps
}

// Of returns the caps of a session's project and agent type, for every session and
// for its autonomy class. Each applies by itself. The client names the class, so it
// only ever adds caps to those for every session.
func (c SessionCaps) Of(of Session) (caps []SessionCapData) {
	if len(c) == 0 {
		return nil
	}
	addOne := func(scope, id, class string) {
		if v, ok := c[sessionCapKey{scope, id, class}]; ok {
			caps = append(caps, v)
		}
	}
	add := func(scope, id string) {
		addOne(scope, id, "")
		if of.Autonomy != "" {
			addOne(scope, id, of.Autonomy)
		}
	}
	if of.ProjectID != 0 {
		add(models.SessionCapProject, strconv.FormatUint(uint64(of.ProjectID), 10))
	}
	if of.AgentType != "" {
		// A client may declare acme-bot for the catalog's acme_bot.
		add(models.SessionCapAgentType, models.DiscoveredAgentTypeID(of.AgentType))
	}
	return caps
}

// Lowest returns the lowest one of the caps of a session. Of two with the same
// amount, it is one that refuses.
func (c SessionCaps) Lowest(of Session) (lowest SessionCapData, ok bool) {
	for _, v := range c.Of(of) {
		same := v.Amount == lowest.Amount && lowest.Action == models.BudgetActionDowngrade
		if !ok || v.Amount < lowest.Amount || same {
			lowest, ok = v, true
		}
	}
	return lowest, ok
}
