package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// toolExternalIDRoutes are the by-external-id routes of tools (TAS-49):
//
//	PUT    /tools/by-external-id/{external_id}  create or update
//	GET    /tools/by-external-id/{external_id}
//	DELETE /tools/by-external-id/{external_id}
//
// The body of PUT is the create input (POST /tools) plus the tool's filters
// and dependencies, and replaces all of it: an omitted attribute resets to
// its create default (both gateway access methods off, no tracing cap,
// allow_internal_host off, no filters, no dependencies). The live switch,
// whose default depends on the caller, follows POST when omitted on create
// (live for a caller holding tools:publish, a draft otherwise) and keeps
// the stored value when omitted on update; a change needs tools:publish.
// Filters are given as ids (filters) or external_ids (filter_external_ids),
// dependencies as tool ids (dependencies) or external_ids
// (dependency_external_ids); all are checked before anything is written
// (an unknown one is a 422 naming it). The "[redacted]" placeholder of
// responses is refused as an auth_key. A PUT never moves a tool to another
// Workspace, and two tools whose names give the same slug conflict (409),
// whatever their external_ids.
func (a *API) toolExternalIDRoutes() externalIDRoutes[models.Tool] {
	return externalIDRoutes[models.Tool]{
		resource:  "tools",
		kind:      services.ExternalKindTool,
		decode:    a.decodeToolApply,
		authorize: a.authorizeToolExternalID,
		apply: func(c *gin.Context, extID string, desired *models.Tool, managedBy string) (services.ApplyResult[models.Tool], error) {
			res, err := services.Apply(c.Request.Context(), a.service.DB, a.service.ToolApplyAdapter(), extID, desired,
				services.ApplyOptions[models.Tool]{ManagedBy: managedBy})
			if err != nil {
				return res, toolApplyError(err)
			}
			if in := toolApplyInput(c); in != nil {
				// Governed metadata (Enterprise), only when it differs.
				a.applyGovernedMetadata(c, models.GovernedObjectTypeTool, models.BuiltinObjectID(res.Object.ID), in.Data.Attributes.GovernedMetadata)
			}
			return res, nil
		},
		load: func(c *gin.Context, id uint) (*models.Tool, error) {
			return a.service.GetToolByID(id)
		},
		remove: func(c *gin.Context, t *models.Tool) error {
			if err := a.service.DeleteToolWithoutEvent(t.ID); err != nil {
				return err
			}
			a.removeGovernedMetadata(c, models.GovernedObjectTypeTool, models.BuiltinObjectID(t.ID))
			return nil
		},
		serialize: func(t *models.Tool) interface{} {
			return a.withToolGovernedMetadataOne(serializeTool(t, a.config.DB))
		},
		idOf:      func(t *models.Tool) uint { return t.ID },
		updatedAt: func(t *models.Tool) time.Time { return t.UpdatedAt },
	}
}

const (
	toolApplyInputKey   = "external_id.tool.input"
	toolApplyDesiredKey = "external_id.tool.desired"
)

func toolApplyInput(c *gin.Context) *ToolInput {
	v, ok := c.Get(toolApplyInputKey)
	if !ok {
		return nil
	}
	in, _ := v.(*ToolInput)
	return in
}

// toolApplyError maps the tool create and update errors to the statuses
// POST and PATCH /tools give them.
func toolApplyError(err error) error {
	switch {
	case errors.Is(err, services.ErrInvalidToolSpec), errors.Is(err, services.ErrToolDependency):
		return withStatus(http.StatusBadRequest, err)
	}
	return err
}

// toolRelationIDs reads one relationship of a tool apply body, by id
// (numericAttr) or by external_id (extAttr, of kind).
func (a *API) toolRelationIDs(c *gin.Context, numericAttr, extAttr string, kind services.ExternalKind) ([]uint, bool) {
	ids, numericSent, ok := numericIDsAttr(c, numericAttr)
	if !ok {
		return nil, false
	}
	refIDs, present, ok := a.resolveExternalIDsAttr(c, extAttr, kind, numericSent)
	if !ok {
		return nil, false
	}
	if present {
		return refIDs, true
	}
	// Ids are checked before anything is written too (422 naming them).
	return ids, a.requireLiveIDs(c, kind, ids)
}

// decodeToolApply binds and checks the body of a PUT by external_id and
// builds the desired tool. The checks that need the stored tool are in
// authorizeToolExternalID.
func (a *API) decodeToolApply(c *gin.Context) (*models.Tool, bool) {
	var input ToolInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	attrs := input.Data.Attributes
	switch {
	case attrs.Name == "":
		simpleError(c, http.StatusBadRequest, "Bad Request", "Name is required")
		return nil, false
	case attrs.ToolType == "":
		simpleError(c, http.StatusBadRequest, "Bad Request", "Tool type is required")
		return nil, false
	case attrs.ToolType == models.ToolTypeREST && attrs.OASSpec == "":
		simpleError(c, http.StatusBadRequest, "Bad Request", "OAS spec is required for REST tools")
		return nil, false
	case attrs.AuthKey == services.REDACTED_VALUE:
		simpleError(c, http.StatusBadRequest, "Bad Request", errRedactedCredential("auth_key").Error())
		return nil, false
	}
	if !validatePrivacyScore(c, attrs.PrivacyScore) || !validateTracingContentModeMax(c, attrs.TracingContentModeMax) {
		return nil, false
	}
	filterIDs, ok := a.toolRelationIDs(c, "filters", "filter_external_ids", services.ExternalKindFilter)
	if !ok {
		return nil, false
	}
	depIDs, ok := a.toolRelationIDs(c, "dependencies", "dependency_external_ids", services.ExternalKindTool)
	if !ok {
		return nil, false
	}

	desired := &models.Tool{
		Name: attrs.Name, Description: attrs.Description, ToolType: attrs.ToolType, OASSpec: attrs.OASSpec,
		PrivacyScore: attrs.PrivacyScore, AuthKey: attrs.AuthKey, AuthSchemaName: attrs.AuthSchemaName,
		Namespace: attrs.Namespace,
		// Omitted: the create defaults. An omitted active is settled in
		// authorize: on create POST's rule, on update the stored value.
		Active:             attrs.Active != nil && *attrs.Active,
		RESTAccessDisabled: !models.DefaultToolRESTAccessEnabled,
		MCPAccessDisabled:  !models.DefaultToolMCPAccessEnabled,
		AllowInternalHost:  attrs.AllowInternalHost != nil && *attrs.AllowInternalHost,
	}
	if attrs.TracingContentModeMax != nil {
		desired.TracingContentModeMax = *attrs.TracingContentModeMax
	}
	if err := applyToolAccessInput(desired, attrs.RESTAccessEnabled, attrs.MCPAccessEnabled); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	for _, op := range attrs.Operations {
		desired.AddOperation(op)
	}
	for _, id := range filterIDs {
		desired.Filters = append(desired.Filters, models.Filter{ID: id})
	}
	for _, id := range depIDs {
		desired.Dependencies = append(desired.Dependencies, &models.Tool{ID: id})
	}
	c.Set(toolApplyInputKey, &input)
	c.Set(toolApplyDesiredKey, desired)
	return desired, true
}

// authorizeToolExternalID runs the checks of POST, PATCH, GET and DELETE
// /tools on a by-external-id request.
func (a *API) authorizeToolExternalID(c *gin.Context, op externalIDOp, stored *models.Tool) bool {
	switch op {
	case externalIDGet:
		return a.requireVisible(c, "tools", stored.WorkspaceID, nil)
	case externalIDDelete:
		return a.requireOnObject(c, &models.Tool{}, stored.ID, authz.Delete("tools"))
	}
	input := toolApplyInput(c)
	v, _ := c.Get(toolApplyDesiredKey)
	desired, _ := v.(*models.Tool)
	if input == nil || desired == nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request was not decoded")
		return false
	}
	// Omitted settings were given their static defaults by decode: the
	// checks see what the apply will store. The live switch is the one
	// whose default depends on the caller: omitted, a create follows
	// POST's rule (live for a caller who may publish, a draft otherwise)
	// and an update keeps the stored value.
	tracing := desired.TracingContentModeMax
	w := toolWrite{
		Stored: stored, AuthKey: desired.AuthKey, TracingContentModeMax: &tracing,
		AllowInternalHost: &desired.AllowInternalHost, Active: input.Data.Attributes.Active,
		Namespace: desired.Namespace, GovernedMetadata: input.Data.Attributes.GovernedMetadata,
	}
	if stored == nil {
		ws, active, ok := a.checkToolWrite(c, w)
		desired.WorkspaceID, desired.Active = ws, active
		return ok
	}
	if input.Data.Attributes.Active == nil {
		desired.Active = stored.Active
	}
	// A PUT keeps the tool in its Workspace; a move is PATCH's.
	if !a.requireVisible(c, "tools", stored.WorkspaceID, nil) ||
		!a.refuseWorkspaceMove(c, stored.WorkspaceID, "tool", "/tools/{id}") {
		return false
	}
	if _, ok := a.checkObjectUpdate(c, "tools", stored.WorkspaceID, nil); !ok {
		return false
	}
	w.Workspace = stored.WorkspaceID
	_, _, ok := a.checkToolWrite(c, w)
	return ok
}

// refuseToolRelationRefs answers 400 when a POST or PATCH /tools body sends
// filter_external_ids or dependency_external_ids: those endpoints do not
// set a tool's filters or dependencies (their own endpoints do), so the
// fields would be dropped silently. PUT /tools/by-external-id/... sets
// them. It reports whether the request may go on.
func refuseToolRelationRefs(c *gin.Context) bool {
	var probe externalIDsAttrProbe
	if err := c.ShouldBindBodyWith(&probe, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return false
	}
	for _, attr := range []string{"filter_external_ids", "dependency_external_ids"} {
		if _, ok := probe.Data.Attributes[attr]; ok {
			simpleError(c, http.StatusBadRequest, "Bad Request",
				attr+" is set by PUT /tools/by-external-id/{external_id}; POST and PATCH /tools do not set a tool's filters or dependencies")
			return false
		}
	}
	return true
}
