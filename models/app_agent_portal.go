package models

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PortalAgentScope narrows the portal's agents to the user's own
// (PortalAgentsOwn) or their projects' (PortalAgentsInProjects); "" is
// both.
type PortalAgentScope string

const (
	PortalAgentsOwn        PortalAgentScope = "own"
	PortalAgentsInProjects PortalAgentScope = "project"
)

// PortalAgentFilter narrows the agents a portal user can see (znqr.69,
// GET /common/agent-identities). The zero value is every agent they see.
type PortalAgentFilter struct {
	// ID keeps one agent App (0: any).
	ID uint
	// Scope keeps the agent Apps the user owns, or the agents in their
	// projects ("": both).
	Scope PortalAgentScope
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
// counts every match, and is not counted (0) for a filter on one ID.
func PortalAgentApps(db *gorm.DB, userID uint, projectIDs []uint, f PortalAgentFilter, offset, limit int) ([]App, int64, error) {
	fresh := func() *gorm.DB { return db.Session(&gorm.Session{NewDB: true}) }
	// The user's own Apps (UserOwnedApps, as OwnedBy); none for user 0,
	// whom OwnedBy never answers.
	own := UserOwnedApps(userID)(fresh())
	if userID == 0 {
		own = fresh().Where("1 = 0")
	}
	var inProjects *gorm.DB
	if len(projectIDs) > 0 {
		inProjects = fresh().Where("apps.owner_type = ? AND apps.project_id IN ?", AppOwnerProject, projectIDs).
			Or("apps.id IN (?)", agentMemberApps(db, projectIDs))
	}

	q := db.Model(&App{}).Where("apps.kind = ?", AppKindAgent)
	switch f.Scope {
	case PortalAgentsOwn:
		q = q.Where(own)
	case PortalAgentsInProjects:
		if inProjects == nil {
			return []App{}, 0, nil
		}
		q = q.Where(inProjects)
	case "":
		if inProjects != nil {
			q = q.Where(fresh().Where(own).Or(inProjects))
		} else {
			q = q.Where(own)
		}
	default:
		return nil, 0, fmt.Errorf("portal agent scope %q: use %s or %s", f.Scope, PortalAgentsOwn, PortalAgentsInProjects)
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
		q = AgentsWithShownStatus(f.Status)(q)
	}
	if f.AgentType != "" {
		q = q.Where("apps.agent_type = ?", f.AgentType)
	}
	var total int64
	if f.ID == 0 {
		if err := q.Count(&total).Error; err != nil {
			return nil, 0, err
		}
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
// project to those projects, for who manages it: an active membership or a
// suspended one (its Lead resumes it), not one awaiting approval or removed.
func AgentMemberProjects(db *gorm.DB, appIDs []uint) (map[uint][]uint, error) {
	out := map[uint][]uint{}
	if len(appIDs) == 0 {
		return out, nil
	}
	var rows []ProjectMember
	if err := db.Select("app_id", "project_id").
		Where("kind = ? AND app_id IN ? AND status IN ?", ProjectMemberKindAgent, appIDs,
			[]string{ProjectMemberActive, ProjectMemberSuspended}).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.AppID != nil {
			out[*r.AppID] = append(out[*r.AppID], r.ProjectID)
		}
	}
	return out, nil
}

// ApprovalBindingKinds are the kinds of identity an administrator approves or
// rejects for an App: a token client and a SPIFFE ID. Only a pending binding of
// these makes an App await approval, in the approvals list, the shown status
// and the approval itself (services.approvalBindings).
func ApprovalBindingKinds() []string {
	return []string{AppBindingTokenClient, AppBindingSPIFFE}
}

// AppsInTokenApprovals narrows a query of Apps to those an approver decides
// about: a token client or a SPIFFE ID pending approval, or a project's agent
// whose key is held for it, which covers one with a generated key and no
// binding.
func AppsInTokenApprovals(db *gorm.DB) func(*gorm.DB) *gorm.DB {
	return func(q *gorm.DB) *gorm.DB {
		bindings := db.Model(&AppTokenBinding{}).Select("app_id").
			Where("kind IN ? AND approval_status = ?", ApprovalBindingKinds(), TokenBindingPending)
		held := db.Model(&Credential{}).Select("id").
			Where("active = ? AND suspended_reason IN ?", false, []string{CredentialSuspendedPendingApproval, CredentialSuspendedApproving})
		return q.Where("apps.id IN (?) OR apps.credential_id IN (?)", bindings, held)
	}
}

// AgentStatusAwaitingApproval is the status shown for an agent that waits for
// an administrator before it serves. It is not stored: a user's agent waits
// with the stored status active, and an agent member of a project with
// suspended.
const AgentStatusAwaitingApproval = "awaiting_approval"

// ValidateShownAgentStatus checks a status to list agents by: a stored one or
// AgentStatusAwaitingApproval.
func ValidateShownAgentStatus(s string) error {
	if s == AgentStatusAwaitingApproval || ValidateAgentStatus(s) == nil {
		return nil
	}
	return fmt.Errorf("%w: agent status %q: use %s, %s, %s or %s", ErrInvalidAppKind, s,
		AgentStatusActive, AgentStatusSuspended, AgentStatusRevoked, AgentStatusAwaitingApproval)
}

// awaitingApproval is the one rule for which agents wait for an administrator
// before they serve (znqr.70, znqr.631), as a condition on apps: a binding
// pending approval (ApprovalBindingKinds), or a key that was never switched on (off, not for a
// suspension: an App key is created off until an administrator approves it,
// and an agent member awaiting approval holds its key off for it).
//
// A revoked agent awaits nothing. An agent outside a project that is
// suspended reads as suspended: it has to be reactivated before it can be
// approved. An agent member that awaits approval is stored as suspended.
//
// A key an administrator switched off reads the same as one never switched
// on, as the portal's Apps show it. Another approved identity makes no
// difference: approving the agent switches the key on, and the gateways
// refuse an agent whose key is off by every identity (services.AppsNotServed).
func awaitingApproval(db *gorm.DB) (string, []interface{}) {
	fresh := func() *gorm.DB { return db.Session(&gorm.Session{NewDB: true}) }
	bindings := fresh().Model(&AppTokenBinding{}).Select("1").
		Where("app_token_bindings.app_id = apps.id AND app_token_bindings.kind IN ? AND app_token_bindings.approval_status = ?",
			ApprovalBindingKinds(), TokenBindingPending)
	keys := fresh().Model(&Credential{}).Select("1").
		Where("credentials.id = apps.credential_id AND credentials.active = ? AND credentials.suspended_reason IN ?", false,
			[]string{"", CredentialSuspendedPendingApproval, CredentialSuspendedApproving})
	return "(apps.agent_status <> ? AND (apps.agent_status <> ? OR apps.managed_by_project = ?) AND (EXISTS (?) OR EXISTS (?)))",
		[]interface{}{AgentStatusRevoked, AgentStatusSuspended, true, bindings, keys}
}

// AgentsWithShownStatus narrows a query of agent Apps to those shown with
// status: AgentStatusAwaitingApproval, or a stored status of an agent that
// does not await approval.
func AgentsWithShownStatus(status string) func(*gorm.DB) *gorm.DB {
	return func(q *gorm.DB) *gorm.DB {
		if status == AgentStatusRevoked {
			return q.Where("apps.agent_status = ?", status) // awaits nothing
		}
		awaiting, args := awaitingApproval(q)
		if status == AgentStatusAwaitingApproval {
			return q.Where("apps.kind = ?", AppKindAgent).Where(awaiting, args...)
		}
		return q.Where("apps.agent_status = ?", status).Where("NOT "+awaiting, args...)
	}
}

// AgentsAwaitingApproval reports which of apps are agents that wait for an
// administrator before they serve (awaitingApproval).
func AgentsAwaitingApproval(db *gorm.DB, apps []App) (map[uint]bool, error) {
	out := map[uint]bool{}
	ids := make([]uint, 0, len(apps))
	for _, a := range apps {
		if a.IsAgent() {
			ids = append(ids, a.ID)
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	var waiting []uint
	if err := db.Model(&App{}).Where("apps.id IN ?", ids).
		Scopes(AgentsWithShownStatus(AgentStatusAwaitingApproval)).Pluck("apps.id", &waiting).Error; err != nil {
		return nil, err
	}
	for _, id := range waiting {
		out[id] = true
	}
	return out, nil
}
