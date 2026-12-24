package projects

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Agent members (D1 option D: a project is the template of a fleet).
// Agents join a project as members like users do, each with its own member
// App: an App of kind agent owned by the project, with the project's
// assets, the agent's allocation under the project ceiling and the
// project's period. An agent member has no user (UserID 0); it is named by
// its App. Suspending the membership suspends the agent (agent_status) and
// switches its key off; removing it revokes the agent for good. Agents are
// listed apart from the users (ListMembers lists users only).

// AgentMemberInput adds an agent member: a new agent App.
type AgentMemberInput struct {
	// Name is the agent App's name (required).
	Name string `json:"name"`
	// AgentType and MinAssurance are the agent App's (see models.App).
	AgentType    string `json:"agent_type"`
	MinAssurance string `json:"min_assurance"`
	// Allocation overrides the project's DefaultMemberAllocation.
	Allocation *float64 `json:"allocation"`
}

// AgentMember is one agent membership with what the admin views show
// about it.
type AgentMember struct {
	models.ProjectMember
	// Name, AgentType and AgentStatus are the agent App's.
	Name        string `json:"name"`
	AgentType   string `json:"agent_type"`
	AgentStatus string `json:"agent_status"`
	// OnDefault: the member follows the project's default allocation.
	OnDefault bool `json:"on_default"`
	// EffectiveAllocation is the allocation applied as the agent App's
	// monthly budget (nil: no limit).
	EffectiveAllocation *float64 `json:"effective_allocation"`
}

// AgentMembers manages a project's agent members. The Enterprise service
// implements it; the Community Edition does not (handlers answer
// ErrEnterpriseFeature). Calls take the acting user and the same
// permission matrix as the user members' calls.
type AgentMembers interface {
	// ListAgentMembers lists every agent membership of the project
	// (active, suspended and removed), oldest first.
	ListAgentMembers(ctx context.Context, actor *models.User, projectID uint) ([]AgentMember, error)
	// AddAgentMember creates an agent App in the project and makes it a
	// member. License limits apply, as on joining.
	AddAgentMember(ctx context.Context, actor *models.User, projectID uint, in AgentMemberInput) (*AgentMember, error)
	// UpdateAgentMember suspends or reactivates an agent member, and sets
	// or drops its allocation override.
	UpdateAgentMember(ctx context.Context, actor *models.User, projectID, appID uint, in MemberUpdate) (*AgentMember, error)
	// RemoveAgentMember removes an agent member and revokes its agent App
	// (final); the App and its history stay.
	RemoveAgentMember(ctx context.Context, actor *models.User, projectID, appID uint) error
}

// AgentMembersOf is the service's AgentMembers, or ErrEnterpriseFeature.
func AgentMembersOf(s Service) (AgentMembers, error) {
	if am, ok := s.(AgentMembers); ok && s.Enabled() {
		return am, nil
	}
	return nil, ErrEnterpriseFeature
}

// PendingAgentMembers holds auto-provisioned agents for approval (TAS-51,
// znqr.15): an unknown token client matching a template mapping that names
// a project joins it as an agent member in status pending. Its App has the
// project's assets and allocation but its key is off (suspended_reason
// pending_approval) until an approver accepts it. The token binding
// approve and reject calls route here for such an App. The Enterprise
// service implements it.
type PendingAgentMembers interface {
	// AddPendingAgentMember creates the agent App, key off, and its
	// membership in status pending. actor owns the App (the auto-
	// provisioning system user).
	AddPendingAgentMember(ctx context.Context, actor *models.User, projectID uint, in AgentMemberInput) (*AgentMember, error)
	// PendingAgentApp reports whether appID is the App of a pending agent
	// member.
	PendingAgentApp(ctx context.Context, appID uint) (bool, error)
	// ApprovePendingAgentMember makes a pending agent member active and
	// switches its App's key on. ErrConflict when it is not pending. ctx
	// names who approves it (WithApprover).
	ApprovePendingAgentMember(ctx context.Context, appID uint) error
	// RejectPendingAgentMember removes a pending agent member and revokes
	// its App (final). ErrConflict when it is not pending.
	RejectPendingAgentMember(ctx context.Context, appID uint) error
}

// PendingAgentMembersOf is the service's PendingAgentMembers, or
// ErrEnterpriseFeature.
func PendingAgentMembersOf(s Service) (PendingAgentMembers, error) {
	if pm, ok := s.(PendingAgentMembers); ok && s.Enabled() {
		return pm, nil
	}
	return nil, ErrEnterpriseFeature
}
