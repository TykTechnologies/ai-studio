package grpc

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// ProjectsSource is what edges learn about projects (TAS-78/79): the
// settings they enforce and the project each App is charged to. The
// projects service implements it; in Community Edition it reports no
// settings and no projects.
type ProjectsSource interface {
	RequireProject() bool
	PersonalKeysEnabled() bool
	ProjectForApp(appID uint) (projects.AppProject, bool)
}

// SetProjects wires the projects service. Unset, snapshots and synced Apps
// carry no project fields.
func (s *ControlServer) SetProjects(p ProjectsSource) {
	s.projects = p
}

// snapshotProjectSettings is the projects settings for the snapshot: nil
// while both are off, so the default leaves the checksum as it was.
func (s *ControlServer) snapshotProjectSettings() *pb.ProjectSettingsConfig {
	if s.projects == nil {
		return nil
	}
	rp, pk := s.projects.RequireProject(), s.projects.PersonalKeysEnabled()
	if !rp && !pk {
		return nil
	}
	return &pb.ProjectSettingsConfig{RequireProject: rp, PersonalKeysEnabled: pk}
}

// setAppProject fills an App's project fields (none: left zero, so an App
// without a project serialises as before).
func (s *ControlServer) setAppProject(pbApp *pb.AppConfig, app *models.App) {
	if s.projects == nil || app == nil || app.ProjectID == nil {
		return
	}
	if p, ok := s.projects.ProjectForApp(app.ID); ok {
		pbApp.ProjectId = uint32(p.ProjectID)
		pbApp.ProjectCode = p.BudgetCode
		pbApp.ProjectArchived = p.Archived
		pbApp.ManagedByProject = app.ManagedByProject
		if len(p.AgentTypes.Expected) > 0 {
			pbApp.ExpectedAgentTypes = p.AgentTypes.Expected
			pbApp.AgentTypeMismatchAction = p.AgentTypes.Action
		}
	}
}
