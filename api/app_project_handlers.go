package api

import (
	"encoding/json"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// authorizeAppProject: pinning an ordinary App to a project, or unpinning
// it, is an administrator's charging decision (DESIGN D10): apps:publish and
// projects:read in the App's Workspace (a pin stays inside the Workspace,
// services.validateAppProject). It writes the 403 and returns false when
// refused.
func (a *API) authorizeAppProject(c *gin.Context, workspaceID uint) bool {
	for _, p := range []authz.Permission{authz.Publish("apps"), authz.Read("projects")} {
		if !a.holdsIn(c, workspaceID, p) {
			c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(p))
			return false
		}
	}
	return true
}

// writeProjectError answers a project refusal (*projects.Error, or the
// models layer's ErrManagedByProject) with its status and code. It reports
// false, having written nothing, for any other error.
func writeProjectError(c *gin.Context, err error) bool {
	if err == nil {
		return false
	}
	pe, ok := projects.AsError(err)
	if !ok {
		return false
	}
	helpers.SendErrorResponse(c, helpers.ErrorResponse{
		StatusCode: pe.Status,
		Title:      http.StatusText(pe.Status),
		Message:    pe.Message,
		Code:       string(pe.Code),
	})
	return true
}

// checkPinnedMove refuses a Workspace move that would leave an ordinary App
// pinned to a project outside its Workspace: the request must unpin it
// (project_id: null) or pin it to a project in the destination. It writes
// the response and returns false when refused.
func (a *API) checkPinnedMove(c *gin.Context, stored *models.App, dest uint, input *AppInput, present map[string]json.RawMessage) bool {
	if stored.ManagedByProject {
		return true // a member App's Workspace is its project's
	}
	final := stored.ProjectID
	if _, set := present["project_id"]; set {
		final = input.Data.Attributes.ProjectID
	}
	if final == nil {
		return true
	}
	err := a.service.ValidateAppProject(dest, *final)
	if err == nil {
		return true
	}
	if writeProjectError(c, err) {
		return false
	}
	if he, ok := asHelperError(err); ok {
		if he.StatusCode == http.StatusBadRequest && services.SameProject(final, stored.ProjectID) {
			he.Message = "the App is pinned to a project in another Workspace: unpin it (project_id: null) or pin it to a project in the destination Workspace in the same request"
		}
		helpers.SendErrorResponse(c, he)
		return false
	}
	helpers.SendErrorResponse(c, helpers.NewInternalServerError(err.Error()))
	return false
}

// addBudgetCodes fills budget_code on App responses charged to a project,
// in one query (archived and deleted projects keep their code).
func (a *API) addBudgetCodes(resps ...*AppResponse) {
	var ids []uint
	seen := map[uint]bool{}
	for _, r := range resps {
		if r == nil || r.Attributes.ProjectID == nil || seen[*r.Attributes.ProjectID] {
			continue
		}
		seen[*r.Attributes.ProjectID] = true
		ids = append(ids, *r.Attributes.ProjectID)
	}
	if len(ids) == 0 || a.service == nil || a.service.DB == nil {
		return
	}
	var rows []models.Project
	if err := a.service.DB.Unscoped().Select("id", "budget_code").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return
	}
	codes := make(map[uint]string, len(rows))
	for _, p := range rows {
		codes[p.ID] = p.BudgetCode
	}
	for _, r := range resps {
		if r != nil && r.Attributes.ProjectID != nil {
			r.Attributes.BudgetCode = codes[*r.Attributes.ProjectID]
		}
	}
}
