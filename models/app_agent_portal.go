package models

import (
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PortalAgentFilter narrows the agents a portal user can see (znqr.69,
// GET /common/agent-identities). The zero value is every agent they see.
type PortalAgentFilter struct {
	// OwnOnly keeps the agent Apps the user owns; ProjectOnly keeps the
	// agents their projects own. At most one is set.
	OwnOnly     bool
	ProjectOnly bool
	// ProjectID keeps the agents charged to one project (0: any).
	ProjectID uint
	// Status and AgentType keep one agent status and one agent type ("":
	// any).
	Status    string
	AgentType string
}

// PortalAgentApps lists, newest first, the agent Apps a portal user can see:
// the agent Apps they own (OwnedBy), and the agents owned by one of
// projectIDs (the projects they belong to or hold a role on). Another
// user's agent is never listed, even one charged to a shared project.
// offset and limit page the result (limit <= 0: no limit); total counts
// every match.
func PortalAgentApps(db *gorm.DB, userID uint, projectIDs []uint, f PortalAgentFilter, offset, limit int) ([]App, int64, error) {
	q := db.Model(&App{}).Where("apps.kind = ?", AppKindAgent)
	visible := db.Where("apps.user_id = ? AND apps.owner_type <> ?", userID, AppOwnerProject)
	if len(projectIDs) > 0 {
		visible = visible.Or("apps.owner_type = ? AND apps.project_id IN ?", AppOwnerProject, projectIDs)
	}
	switch {
	case f.OwnOnly:
		q = q.Scopes(UserOwnedApps(userID))
	case f.ProjectOnly:
		if len(projectIDs) == 0 {
			return []App{}, 0, nil
		}
		q = q.Where("apps.owner_type = ? AND apps.project_id IN ?", AppOwnerProject, projectIDs)
	default:
		q = q.Where(visible)
	}
	if userID == 0 {
		// No user owns an App as user 0 (OwnedBy).
		q = q.Where("apps.owner_type = ?", AppOwnerProject)
	}
	if f.ProjectID != 0 {
		q = q.Where("apps.project_id = ?", f.ProjectID)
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

// PortalAgentVisible reports whether a portal user can see the App as one of
// their agents (PortalAgentApps): an agent App they own, or one owned by one
// of projectIDs.
func PortalAgentVisible(app *App, userID uint, projectIDs []uint) bool {
	if app == nil || !app.IsAgent() {
		return false
	}
	if app.OwnedBy(userID) {
		return true
	}
	if app.OwnerType != AppOwnerProject || app.ProjectID == nil {
		return false
	}
	for _, id := range projectIDs {
		if id == *app.ProjectID {
			return true
		}
	}
	return false
}
