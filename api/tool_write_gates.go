package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// toolWrite is what the write checks of a tool look at: the attributes the
// request asks for, and the tool as stored (nil on create).
type toolWrite struct {
	Stored *models.Tool
	// Workspace is where the secret references of an update are checked
	// (the tool's Workspace, or a move's destination). A create resolves
	// the Workspace it lands in from the body (resolveCreateFromBody).
	Workspace uint
	// AuthKey is the requested auth_key (on update "[redacted]" keeps the
	// stored one).
	AuthKey string
	// OASSpec is the requested spec: its server is the host the tool calls.
	OASSpec string
	// Nil leaves the setting as stored (create: its default).
	TracingContentModeMax *string
	AllowInternalHost     *bool
	Active                *bool
	Namespace             string
	GovernedMetadata      *map[string]interface{}
}

// checkToolWrite runs the checks every write of a tool makes, whichever
// endpoint writes it (POST and PATCH /tools, PUT
// /tools/by-external-id/...), so a check added here applies to all of
// them: governed metadata validation, the $SECRET/ reference in auth_key,
// the tracing cap (traces:write), allow_internal_host (administrators), the
// publish action and gate for the live switch, and the namespace (write
// access). It writes the response and returns false when the write is
// refused. A create also resolves the Workspace it lands in (decision D5)
// and the live state: an omitted active is live for a caller who may
// publish, a draft otherwise.
func (a *API) checkToolWrite(c *gin.Context, w toolWrite) (workspaceID uint, active, ok bool) {
	if w.Stored == nil {
		return a.checkToolCreate(c, w)
	}
	return w.Workspace, true, a.checkToolUpdate(c, w)
}

func (a *API) checkToolCreate(c *gin.Context, w toolWrite) (uint, bool, bool) {
	if !a.validateGovernedMetadataInput(c, models.GovernedObjectTypeTool, w.GovernedMetadata, true) {
		return 0, false, false
	}
	ws, ok := a.resolveCreateFromBody(c, "tools")
	if !ok {
		return 0, false, false
	}
	if !a.requireSecretRefsIn(c, ws, nil, map[string]string{"auth_key": w.AuthKey}) {
		return 0, false, false
	}
	if !validateTracingContentModeMax(c, w.TracingContentModeMax) ||
		!a.requireTracingWrite(c, tracingCapChanged(w.TracingContentModeMax, "")) {
		return 0, false, false
	}
	if _, ok := allowInternalHostUpdate(c, false, w.AllowInternalHost, false); !ok {
		return 0, false, false
	}
	// Tools default to active. Asking for an active tool explicitly needs
	// tools:publish; a caller without it gets a draft (inactive) tool unless
	// they asked for one anyway.
	wantActive := true
	if w.Active != nil {
		wantActive = *w.Active
		if !a.requirePublishToCreateLiveIn(c, "tools", ws, wantActive) {
			return 0, false, false
		}
	} else if !a.holdsIn(c, ws, authz.Publish("tools")) {
		wantActive = false
	}
	if wantActive && !a.publishGateOpen(c, models.GovernedObjectTypeTool, "", w.GovernedMetadata) {
		return 0, false, false
	}
	// A non-empty namespace needs write access in the Workspace. Checked
	// before the create so a refusal leaves no tool behind.
	if w.Namespace != "" {
		user, exists := c.Get("user")
		if !exists {
			simpleError(c, http.StatusUnauthorized, "Unauthorized", "User not found in context")
			return 0, false, false
		}
		if _, ok := user.(*models.User); !ok || !a.holdsIn(c, ws, authz.Write("tools")) {
			simpleError(c, http.StatusForbidden, "Forbidden", "Assigning a namespace requires write access")
			return 0, false, false
		}
	}
	return ws, wantActive, true
}

func (a *API) checkToolUpdate(c *gin.Context, w toolWrite) bool {
	s := w.Stored
	// Flipping the active switch is the publish action on tools; an omitted
	// switch keeps its value.
	if w.Active != nil {
		if !a.requirePublishIfChangedIn(c, "tools", s.WorkspaceID, s.Active, *w.Active) {
			return false
		}
		if !s.Active && *w.Active &&
			!a.publishGateOpen(c, models.GovernedObjectTypeTool, models.BuiltinObjectID(s.ID), w.GovernedMetadata) {
			return false
		}
	}
	if !a.requireSecretRefsIn(c, w.Workspace, map[string]string{"auth_key": s.AuthKey},
		map[string]string{"auth_key": w.AuthKey}) {
		return false
	}
	// A namespace change needs write access.
	if w.Namespace != s.Namespace {
		_, exists := c.Get("user")
		if !exists || !a.holdsIn(c, w.Workspace, authz.Write("tools")) {
			simpleError(c, http.StatusForbidden, "Forbidden", "Only administrators can change namespace")
			return false
		}
	}
	if !a.validateGovernedMetadataInput(c, models.GovernedObjectTypeTool, w.GovernedMetadata, false) {
		return false
	}
	if !validateTracingContentModeMax(c, w.TracingContentModeMax) ||
		!a.requireTracingWrite(c, tracingCapChanged(w.TracingContentModeMax, s.TracingContentModeMax)) {
		return false
	}
	next := *s
	next.OASSpec = w.OASSpec
	_, ok := allowInternalHostUpdate(c, s.AllowInternalHost, w.AllowInternalHost,
		services.InternalHostRetargeted(s, &next))
	return ok
}
