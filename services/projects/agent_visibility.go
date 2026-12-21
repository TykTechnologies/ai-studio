package projects

import (
	"context"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// AgentProjects is the projects whose agents a portal user sees (znqr.69,
// the portal's My agents pages), with the names it knows.
type AgentProjects struct {
	IDs   []uint
	Names map[uint]string
}

// Has reports whether projectID is one of them.
func (p AgentProjects) Has(projectID uint) bool {
	for _, id := range p.IDs {
		if id == projectID {
			return true
		}
	}
	return false
}

// VisibleAgentProjects is the projects whose agents user sees: their active
// memberships (s.MyProjects) and the projects they hold a role on (roleIDs,
// the request's project roles). roleIDs hold only roles in force
// (models.ProjectRoleInForce, the one rule): a suspended or removed
// membership has already voided the role, and a role held with no
// membership row counts. A suspended membership gives nothing by itself.
// The Community Edition has no projects.
func VisibleAgentProjects(ctx context.Context, s Service, user *models.User, roleIDs []uint) (AgentProjects, error) {
	out := AgentProjects{Names: map[uint]string{}}
	seen := map[uint]bool{}
	add := func(id uint) {
		if id != 0 && !seen[id] {
			seen[id] = true
			out.IDs = append(out.IDs, id)
		}
	}
	mine, err := s.MyProjects(ctx, user)
	if err != nil && !errors.Is(err, ErrEnterpriseFeature) {
		return out, err
	}
	for _, mp := range mine {
		if mp.Status != models.ProjectMemberActive {
			continue
		}
		add(mp.Project.ID)
		out.Names[mp.Project.ID] = mp.Project.Name
	}
	for _, id := range roleIDs {
		add(id)
	}
	return out, nil
}
