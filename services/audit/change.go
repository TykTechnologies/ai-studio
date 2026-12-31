package audit

import "github.com/gin-gonic/gin"

// Change is what a request did to one object. A handler reports it when the
// middleware cannot look the object up itself, because neither the route nor
// the response names it, or because the record needs what the handler's own
// transaction saw.
type Change struct {
	// ID is the object's id.
	ID string
	// Names name the object together, such as a server and its tool, if its row
	// does not say what it is. Empty ones are left out.
	Names []string
	// Old and New are the object's row before and after, pointers to its
	// model. Nil is none: Old of a new object, New of one that was removed.
	// With both nil the record has the object that the route names.
	Old, New any
	// Confirmed are the agent types that the request confirmed
	// (confirmed_agent_types), for a policy that they do not fully keep to.
	Confirmed []string
}

const changeKey = "audit_change"

// ReportChange puts the change on the request's audit record. Call it only
// after the change is committed.
func ReportChange(c *gin.Context, change Change) { c.Set(changeKey, change) }

// ReportedChange is the change the handler of c reported.
func ReportedChange(c *gin.Context) (Change, bool) {
	v, _ := c.Get(changeKey)
	change, ok := v.(Change)
	return change, ok
}
