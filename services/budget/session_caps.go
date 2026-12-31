package budget

import (
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
)

type sessionCapKey struct{ scope, id, class string }

// SessionCaps are spend caps per coding session by what they are for. Edges
// choose the cap they enforce with Lowest, and Studio the one it shows.
type SessionCaps map[sessionCapKey]float64

// NewSessionCaps returns the caps for every session, and those for a class of them.
func NewSessionCaps(all, byClass []SessionCapData) SessionCaps {
	caps := make(SessionCaps, len(all)+len(byClass))
	for _, c := range all {
		caps[sessionCapKey{c.Scope, c.ScopeID, c.AutonomyClass}] = c.Amount
	}
	for _, c := range byClass {
		if c.AutonomyClass != "" { // never one for every session
			caps[sessionCapKey{c.Scope, c.ScopeID, c.AutonomyClass}] = c.Amount
		}
	}
	return caps
}

// Lowest returns the lowest one of the caps of a session's project and agent type,
// for every session and for its autonomy class. The client names the class, so it only
// ever adds caps to those for every session.
func (c SessionCaps) Lowest(of Session) (lowest SessionCapData, ok bool) {
	if len(c) == 0 {
		return SessionCapData{}, false
	}
	addOne := func(scope, id, class string) {
		if v, has := c[sessionCapKey{scope, id, class}]; has && (!ok || v < lowest.Amount) {
			lowest, ok = SessionCapData{Scope: scope, ScopeID: id, Amount: v, AutonomyClass: class}, true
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
	return lowest, ok
}
