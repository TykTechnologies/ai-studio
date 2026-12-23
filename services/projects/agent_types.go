package projects

import (
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// AgentTypeRule is a project's setting for the agent types it expects its LLM
// requests to come from (models.Project.ExpectedAgentTypes). The zero value
// expects nothing.
type AgentTypeRule struct {
	Expected []string
	// Action is models.ProjectAgentTypeFlag or ProjectAgentTypeRefuse. Any
	// other value flags.
	Action string
}

// Check is the flag for a request of agent type t ("": none), and whether the
// request is refused. Only a verified type is ever refused; its version does
// not count. A declared type is also on the list by its catalog id, as
// analytics counts it: "claude-code" is claude_code.
func (r AgentTypeRule) Check(t *authidentity.AgentType) (flag models.AgentTypeMismatch, refuse bool) {
	switch {
	case len(r.Expected) == 0:
		return "", false
	case t == nil || t.ID == "":
		return models.AgentTypeMismatchUnknown, false
	case slices.Contains(r.Expected, t.ID),
		t.Source == authidentity.AgentTypeDeclared && slices.Contains(r.Expected, models.DiscoveredAgentTypeID(t.ID)):
		return "", false
	}
	return models.AgentTypeMismatchUnexpected, r.Action == models.ProjectAgentTypeRefuse && t.Verified()
}
