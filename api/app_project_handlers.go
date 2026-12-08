package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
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

// sameAppProject reports whether two optional project IDs are equal.
func sameAppProject(a, b *uint) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
