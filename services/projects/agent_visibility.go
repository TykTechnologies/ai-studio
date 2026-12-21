package projects

import (
	"context"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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
// the request's project roles). A suspended or removed membership gives
// nothing, whatever role the user holds on that project. A role held with no
// membership row is a valid assignment and does count: suspension and
// removal are states of a membership row, so they apply only where one
// exists. The Community Edition has no projects.
func VisibleAgentProjects(ctx context.Context, s Service, db *gorm.DB, user *models.User, roleIDs []uint) (AgentProjects, error) {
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
			seen[mp.Project.ID] = true // not through a role either
			continue
		}
		add(mp.Project.ID)
		out.Names[mp.Project.ID] = mp.Project.Name
	}
	if len(roleIDs) > 0 {
		// MyProjects does not list a removed membership: read the rows.
		cut, err := models.InactiveMemberships(db.WithContext(ctx), user.ID, roleIDs)
		if err != nil {
			return out, err
		}
		for _, id := range cut {
			seen[id] = true
		}
	}
	for _, id := range roleIDs {
		add(id)
	}
	return out, nil
}
