package grpc

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// edgeAgentCall is the coding-agent part of an edge's chat record. Edge
// values are untrusted: ids are bounded, only known enum values are kept, and
// reasoning tokens stay within the response tokens they are part of. All of
// it is information; nothing is refused on it. Everything is empty from an
// edge without agent_identity_v1.
func edgeAgentCall(event *pb.AnalyticsEvent, id *authidentity.IdentityContext) models.AgentCall {
	c := models.AgentCall{
		TurnID:          models.BoundTraceIdentity(event.TurnId),
		ParentSessionID: models.BoundTraceIdentity(event.ParentSessionId),
	}
	if v := models.RequestClass(event.RequestClass); v.Known() {
		c.RequestClass = v
	}
	if v := models.Autonomy(event.Autonomy); v.Known() {
		c.Autonomy = v
	}
	if v := models.AgentTypeMismatch(event.AgentTypeMismatch); v.Known() {
		c.AgentTypeMismatch = v
	}
	if event.ReasoningTokens != nil {
		n := int(min(event.GetReasoningTokens(), event.ResponseTokens))
		c.ReasoningTokens = &n
	}
	if id == nil || id.AgentType == nil || id.AgentType.ID == "" {
		if client, ok := agentident.ParseClient(event.AgentClient); ok {
			c.Client = client.String()
		}
	}
	if id != nil {
		if p := id.ManagedPolicy; p != nil && p.ID != "" {
			c.ManagedPolicyChecksum = models.BoundPolicyChecksum(p.Checksum)
		}
		if id.SessionID != "" {
			// An older edge says nothing, and took the id from
			// X-Tyk-Session-Id.
			c.SessionBinding = models.WorkUnitAsserted
			if models.WorkUnitBinding(event.SessionBinding) == models.WorkUnitInferred {
				c.SessionBinding = models.WorkUnitInferred
			}
		}
	}
	return c
}
