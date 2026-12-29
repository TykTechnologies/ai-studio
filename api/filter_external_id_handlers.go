package api

import (
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

// filterExternalIDRoutes are the by-external-id routes of filters, script
// and guardrail kinds alike (TAS-49):
//
//	PUT    /filters/by-external-id/{external_id}  create or update
//	GET    /filters/by-external-id/{external_id}
//	DELETE /filters/by-external-id/{external_id}
//
// Like every filter write, they are Enterprise only (403 in Community
// Edition). The body of PUT is the create input (POST /filters) and
// replaces all of it: an omitted kind is a script filter, an omitted config
// none, an omitted mode enforces. A guardrail config is validated by its provider (built in or
// Enterprise) and compared as stored, so re-applying the same config is a
// no-op. Connection secrets are sent as values or $SECRET/ references; the
// redaction placeholder of responses is refused. A PUT never moves a filter
// to another Workspace (PATCH does).
func (a *API) filterExternalIDRoutes() externalIDRoutes[models.Filter] {
	return externalIDRoutes[models.Filter]{
		resource:  "filters",
		kind:      services.ExternalKindFilter,
		decode:    a.decodeFilterApply,
		authorize: a.authorizeFilterExternalID,
		apply: func(c *gin.Context, extID string, desired *models.Filter, managedBy string) (services.ApplyResult[models.Filter], error) {
			res, err := services.Apply(c.Request.Context(), a.service.DB, a.service.FilterApplyAdapter(), extID, desired,
				services.ApplyOptions[models.Filter]{ManagedBy: managedBy})
			if err != nil && filterErrorStatus(err) == http.StatusBadRequest {
				err = withStatus(http.StatusBadRequest, err)
			}
			return res, err
		},
		load: func(c *gin.Context, id uint) (*models.Filter, error) {
			return a.service.GetFilterByID(id)
		},
		remove: func(c *gin.Context, f *models.Filter) error {
			return a.service.DeleteFilterWithoutEvent(f.ID)
		},
		serializeCtx: func(c *gin.Context, f *models.Filter) interface{} {
			return a.filterResponseWithEdges(c, f)
		},
		idOf:      func(f *models.Filter) uint { return f.ID },
		updatedAt: func(f *models.Filter) time.Time { return f.UpdatedAt },
	}
}

const (
	filterApplyInputKey   = "external_id.filter.input"
	filterApplyDesiredKey = "external_id.filter.desired"
)

// decodeFilterApply binds the body of a PUT by external_id and builds the
// desired filter; the write checks are in authorizeFilterExternalID.
func (a *API) decodeFilterApply(c *gin.Context) (*models.Filter, bool) {
	if !requireFilterEdition(c) {
		return nil, false
	}
	var input FilterInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return nil, false
	}
	attrs := input.Data.Attributes
	desired := &models.Filter{
		Name: attrs.Name, Description: attrs.Description, Script: attrs.Script,
		ResponseFilter: attrs.ResponseFilter, Namespace: attrs.Namespace, Kind: attrs.Kind,
		Config: models.JSONMap(attrs.Config),
		// Replaces the stored mode like the rest: an omitted one enforces.
		Mode: models.FilterModeOrEnforce(attrs.Mode),
	}
	c.Set(filterApplyInputKey, &input)
	c.Set(filterApplyDesiredKey, desired)
	return desired, true
}

// authorizeFilterExternalID runs the checks of POST, PATCH, GET and DELETE
// /filters on a by-external-id request.
func (a *API) authorizeFilterExternalID(c *gin.Context, op externalIDOp, stored *models.Filter) bool {
	switch op {
	case externalIDGet:
		return a.requireVisible(c, "filters", stored.WorkspaceID, nil)
	case externalIDDelete:
		return requireFilterEdition(c) && a.requireOnObject(c, &models.Filter{}, stored.ID, authz.Delete("filters"))
	}
	v, _ := c.Get(filterApplyInputKey)
	input, _ := v.(*FilterInput)
	if input == nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request was not decoded")
		return false
	}
	// A PUT sets connection secrets; a redaction stands for nothing.
	w := filterWrite{Input: &input.Data.Attributes}
	if stored == nil {
		ws, ok := a.resolveCreateFromBody(c, "filters")
		if !ok {
			return false
		}
		w.Workspace = ws
		_, ok = a.checkFilterWrite(c, w)
		if ok {
			if d, _ := c.Get(filterApplyDesiredKey); d != nil {
				d.(*models.Filter).WorkspaceID = ws
			}
		}
		return ok
	}
	if !a.requireVisible(c, "filters", stored.WorkspaceID, nil) ||
		!a.refuseWorkspaceMove(c, stored.WorkspaceID, "filter", "/filters/{id}") {
		return false
	}
	if _, ok := a.checkObjectUpdate(c, "filters", stored.WorkspaceID, nil); !ok {
		return false
	}
	w.Stored, w.Workspace = stored, stored.WorkspaceID
	_, ok := a.checkFilterWrite(c, w)
	return ok
}
