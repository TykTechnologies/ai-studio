package models

import (
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PortalAgentFilter narrows the agents a portal user can see (znqr.69,
// GET /common/agent-identities). The zero value is every agent they see.
type PortalAgentFilter struct {
	// ID keeps one agent App (0: any).
	ID uint
	// OwnOnly keeps the agent Apps the user owns; ProjectOnly keeps the
	// agents in their projects. At most one is set.
	OwnOnly     bool
	ProjectOnly bool
	// ProjectID keeps the agents charged to, or members of, one project
	// (0: any); for a project not among projectIDs, only the user's own.
	ProjectID uint
	// Status and AgentType keep one agent status and one agent type ("":
	// any).
	Status    string
	AgentType string
}

// agentMemberApps is the subquery of the agent Apps that are members of
// one of projectIDs: a project_members row of kind agent, whatever its
// status (a removed member's App stays in the project's records).
func agentMemberApps(db *gorm.DB, projectIDs []uint) *gorm.DB {
	return db.Session(&gorm.Session{NewDB: true}).Model(&ProjectMember{}).Select("app_id").
		Where("kind = ? AND app_id IS NOT NULL AND project_id IN ?", ProjectMemberKindAgent, projectIDs)
}

// PortalAgentApps lists, newest first, the agent Apps a portal user can see:
// the agent Apps they own (OwnedBy), and the agents in one of projectIDs
// (the projects they are an active member of or hold a role on). An agent
// is in a project when the project owns it or it is one of the project's
// agent members. Another user's agent that only has its spend charged to
// the project (project_id, no membership) is not in it and is never
// listed. offset and limit page the result (limit <= 0: no limit); total
// counts every match.
func PortalAgentApps(db *gorm.DB, userID uint, projectIDs []uint, f PortalAgentFilter, offset, limit int) ([]App, int64, error) {
	fresh := func() *gorm.DB { return db.Session(&gorm.Session{NewDB: true}) }
	own := fresh().Where("apps.user_id = ? AND apps.owner_type <> ?", userID, AppOwnerProject)
	if userID == 0 {
		// No user owns an App as user 0 (OwnedBy).
		own = fresh().Where("1 = 0")
	}
	var inProjects *gorm.DB
	if len(projectIDs) > 0 {
		inProjects = fresh().Where("apps.owner_type = ? AND apps.project_id IN ?", AppOwnerProject, projectIDs).
			Or("apps.id IN (?)", agentMemberApps(db, projectIDs))
	}

	q := db.Model(&App{}).Where("apps.kind = ?", AppKindAgent)
	switch {
	case f.OwnOnly:
		q = q.Where(own)
	case f.ProjectOnly:
		if inProjects == nil {
			return []App{}, 0, nil
		}
		q = q.Where(inProjects)
	case inProjects != nil:
		q = q.Where(fresh().Where(own).Or(inProjects))
	default:
		q = q.Where(own)
	}
	if f.ID != 0 {
		q = q.Where("apps.id = ?", f.ID)
	}
	if f.ProjectID != 0 {
		inProject := fresh().Where("apps.project_id = ?", f.ProjectID).
			Or("apps.id IN (?)", agentMemberApps(db, []uint{f.ProjectID}))
		mine := false
		for _, id := range projectIDs {
			mine = mine || id == f.ProjectID
		}
		if !mine {
			// Not one of the user's projects: only their own agents charged
			// to it, so another user's agent never reveals a tie to it.
			inProject = fresh().Where(own).Where(inProject)
		}
		q = q.Where(inProject)
	}
	if f.Status != "" {
		q = q.Where("apps.agent_status = ?", f.Status)
	}
	if f.AgentType != "" {
		q = q.Where("apps.agent_type = ?", f.AgentType)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	q = q.Order("apps.id DESC").Offset(offset)
	if limit > 0 {
		q = q.Limit(limit)
	}
	var out []App
	if err := q.Find(&out).Error; err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// AgentMemberProjects maps each of appIDs that is an agent member of a
// project to those projects (any membership status).
func AgentMemberProjects(db *gorm.DB, appIDs []uint) (map[uint][]uint, error) {
	out := map[uint][]uint{}
	if len(appIDs) == 0 {
		return out, nil
	}
	var rows []ProjectMember
	if err := db.Select("app_id", "project_id").
		Where("kind = ? AND app_id IN ?", ProjectMemberKindAgent, appIDs).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.AppID != nil {
			out[*r.AppID] = append(out[*r.AppID], r.ProjectID)
		}
	}
	return out, nil
}
