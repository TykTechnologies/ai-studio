package services

import (
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// WithAppProject pins an ordinary App to a project for charging only
// (DESIGN D10), or unpins it (nil). Callers check that the actor may
// (apps publish and projects read). A member App never changes project
// (projects.ErrManagedByProject). Without this option an update leaves the
// App's project as it is.
func WithAppProject(projectID *uint) AppOption {
	return func(o *appOptions) {
		o.projectSet = true
		o.projectID = nil
		if projectID != nil {
			v := *projectID
			o.projectID = &v
		}
	}
}

// ValidateAppProject checks that an App in workspaceID may be pinned to
// projectID: projects are Enterprise, the project exists, is active and is
// in the App's Workspace. A Workspace move of a pinned App checks its pin
// against the destination with it.
func (s *Service) ValidateAppProject(workspaceID, projectID uint) error {
	if !s.ProjectsService().Enabled() {
		return projects.ErrEnterpriseFeature
	}
	var p models.Project
	if err := s.DB.Select("id", "workspace_id", "status").First(&p, projectID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return helpers.NewBadRequestError(fmt.Sprintf("project %d does not exist", projectID))
		}
		return err
	}
	if p.IsArchived() {
		return helpers.NewConflictError(fmt.Sprintf("project %d is archived; Apps cannot be pinned to it", projectID))
	}
	def, err := s.DefaultWorkspaceID()
	if err != nil {
		return err
	}
	if models.EffectiveWorkspaceID(p.WorkspaceID, def) != models.EffectiveWorkspaceID(workspaceID, def) {
		return helpers.NewBadRequestError("an App can only be pinned to a project in its own Workspace")
	}
	return nil
}

// attributeNewAppProject sets a new App's project from the options, and
// refuses an unpinned ordinary App while require_project is on. Self-service
// creates (portal, plugin SDK) are let through: their Apps wait for an
// administrator's approval, and approval needs the pin (requireAppProject).
func (s *Service) attributeNewAppProject(app *models.App, o appOptions) error {
	if app.ManagedByProject {
		return nil // a member App carries its project from its insert
	}
	if o.projectSet && o.projectID != nil {
		if err := s.ValidateAppProject(app.WorkspaceID, *o.projectID); err != nil {
			return err
		}
		v := *o.projectID
		app.ProjectID = &v
		return nil
	}
	if !o.selfService && !o.awaitsProjectPin && app.ProjectID == nil && s.ProjectsService().RequireProject() {
		return projects.ErrProjectRequired.WithMessage("a project is required: pin the App to a project (project_id)")
	}
	return nil
}

// checkAppProjectChange validates a pin change of an existing App before
// anything is written. It reports whether the App's project changes.
func (s *Service) checkAppProjectChange(app *models.App, o appOptions) (bool, error) {
	if !o.projectSet || SameProject(app.ProjectID, o.projectID) {
		return false, nil
	}
	if app.ManagedByProject {
		return false, projects.ErrManagedByProject
	}
	if o.projectID != nil {
		if err := s.ValidateAppProject(app.WorkspaceID, *o.projectID); err != nil {
			return false, err
		}
	} else if !s.ProjectsService().Enabled() {
		return false, projects.ErrEnterpriseFeature
	}
	return true, nil
}

// AppsRequireProject reports whether require_project is on: an unpinned
// ordinary App cannot be created by an administrator or approved. Token
// auto-provisioning (Enterprise) reads it through an optional interface:
// under it, a provisioned App is created unpinned (WithAwaitingProjectPin)
// and waits for an administrator to pin and approve it (DESIGN D16).
func (s *Service) AppsRequireProject() bool { return s.ProjectsService().RequireProject() }

// requireAppProject refuses approving (activating) an unpinned ordinary App
// while require_project is on.
func (s *Service) requireAppProject(app *models.App) error {
	if app == nil || app.ProjectID != nil || app.ManagedByProject || !s.ProjectsService().RequireProject() {
		return nil
	}
	return projects.ErrProjectRequired.WithMessage("a project is required: pin the App to a project (project_id) before approving it")
}

// SameProject reports whether two optional project IDs are equal.
func SameProject(a, b *uint) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}
