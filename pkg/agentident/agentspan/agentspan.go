// Package agentspan turns where a request belongs in its coding agent's
// session (agentident.Call) into attributes of the gateway's live spans.
//
// Every value is what the client says about itself: information, never
// verified. The agent type, the managed policy, the user and the session id
// (gen_ai.conversation.id) come from the identity context, in
// pkg/authidentity/identityspan.
package agentspan

import (
	"go.opentelemetry.io/otel/attribute"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
)

// The names are agreed with the agent identity contract. They are for spans
// only: ids must never become metric labels.
const (
	// AttrTurnID is the user prompt the call belongs to: its id, never its
	// text.
	AttrTurnID = "tyk.turn.id"
	// AttrParentSessionID is the client's id of the session that started this
	// one. Its counterpart is gen_ai.conversation.id; tyk.session.id, in the
	// agent trace export, is Studio's own row id.
	AttrParentSessionID = "tyk.session.parent_external_id"
	// AttrSubagentID is the sub-agent within the session. gen_ai.agent.id is
	// a declared agent's row id in the agent trace export.
	AttrSubagentID   = "tyk.subagent.id"
	AttrRequestClass = "tyk.request.class"
	AttrAutonomy     = "tyk.session.autonomy"
)

// maxID bounds an id. agentident already accepts only each harness's own id
// format; this keeps any other writer of a Call to the same limits.
const maxID = 64

// Attributes are c's span attributes. What is unknown, or is not a value we
// define, is left out. c may be nil.
func Attributes(c *agentident.Call) []attribute.KeyValue {
	if c == nil {
		return nil
	}
	out := make([]attribute.KeyValue, 0, 5)
	id := func(key, v string) {
		if validID(v) {
			out = append(out, attribute.String(key, v))
		}
	}
	id(AttrTurnID, c.TurnID)
	id(AttrParentSessionID, c.ParentSessionID)
	id(AttrSubagentID, c.SubagentID)
	switch c.RequestClass {
	case agentident.ClassMain, agentident.ClassSubagent, agentident.ClassCompaction, agentident.ClassAuxiliary:
		out = append(out, attribute.String(AttrRequestClass, c.RequestClass))
	}
	switch c.Autonomy {
	case agentident.AutonomyInteractive, agentident.AutonomyAutonomous:
		out = append(out, attribute.String(AttrAutonomy, c.Autonomy))
	}
	return out
}

func validID(v string) bool {
	if v == "" || len(v) > maxID {
		return false
	}
	for i := 0; i < len(v); i++ {
		b := v[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'z') && (b < 'A' || b > 'Z') && b != '-' && b != '_' {
			return false
		}
	}
	return true
}
