package toolrules

import (
	"encoding/json"

	"github.com/google/uuid"
)

// OptionalID is an id that the agent gave a call or its turn. It comes from the
// client, so it proves nothing. It is only stored with the decision.
//
// Reading one never fails, or a value that is no string would refuse the whole
// batch: it is "" then.
type OptionalID string

// UnmarshalJSON implements json.Unmarshaler.
func (id *OptionalID) UnmarshalJSON(raw []byte) error {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = ""
	}
	*id = OptionalID(s)
	return nil
}

// toolCallID is the id of a tool call, such as toolu_01A or call_x1: up to 255
// letters, digits and _ . : -, as in the names. Anything else is "".
func (id OptionalID) toolCallID() string { return name(string(id)) }

// turnID is the id of a turn: a UUID, in lower case, as agent tracing stores it
// (models.AgentTraceSpan.ClientTurnID), so that the two can be compared.
// Anything else is "".
func (id OptionalID) turnID() string {
	// Parse also takes other forms, all of another length.
	if u, err := uuid.Parse(string(id)); err == nil && len(id) == 36 {
		return u.String()
	}
	return ""
}
