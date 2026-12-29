// Package projects defines Projects: billable budget codes with their own
// asset set, members, keys, budget and governance views (TAS-78/79/80,
// features/Projects.md).
//
// Community Edition ships a stub: every management call answers
// ErrEnterpriseFeature (402 enterprise_required), the request-path getters
// answer "no projects" (RequireProject and PersonalKeysEnabled are false,
// ProjectForApp finds none), so records carry no project and existing Apps
// behave as before. Enterprise Edition registers the real implementation
// through the factory in this package (enterprise/features/projects).
package projects

import (
	"context"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// HeaderProject names the project (by budget code) a request is charged
// to. It is read and validated by the gateway, always stripped before the
// vendor, and set on the response with the resolved code.
const HeaderProject = "X-Tyk-Project"

// Event topics. The system.project.* topics follow the system CRUD events;
// the budget topics follow the team budget alert path (D17).
const (
	TopicProjectCreated = "system.project.created"
	TopicProjectUpdated = "system.project.updated"
	TopicProjectDeleted = "system.project.deleted"
	// TopicThreshold fires once per period for each alert threshold of the
	// project's ceiling that its spend crosses (by default 80% and 100%).
	TopicThreshold = "budget.project.threshold"
	// TopicMemberThreshold is published beside the member App's own budget
	// alert when a member crosses an alert threshold of their allocation.
	TopicMemberThreshold = "budget.project.member_threshold"
	// TopicOverAllocated fires when a change first leaves the members'
	// allocations above the project's ceiling.
	TopicOverAllocated = "budget.project.over_allocated"
)

// ProjectInput creates or updates a project. On update a nil field is left
// unchanged; ClearMonthlyBudget and ClearDefaultMemberAllocation set those
// to nil (no ceiling, no allocation of its own).
type ProjectInput struct {
	WorkspaceID             *uint      `json:"workspace_id"`
	Name                    *string    `json:"name"`
	BudgetCode              *string    `json:"budget_code"`
	Description             *string    `json:"description"`
	MonthlyBudget           *float64   `json:"monthly_budget"`
	ClearMonthlyBudget      bool       `json:"clear_monthly_budget"`
	BudgetPeriod            *string    `json:"budget_period"`
	BudgetStartDate         *time.Time `json:"budget_start_date"`
	Enforcement             *string    `json:"enforcement"`
	DefaultMemberAllocation *float64   `json:"default_member_allocation"`
	// ClearDefaultMemberAllocation sets the default allocation to nil.
	ClearDefaultMemberAllocation bool `json:"clear_default_member_allocation"`
	// ExpectedAgentTypes replaces the list; an empty one expects nothing.
	ExpectedAgentTypes      *[]string `json:"expected_agent_types"`
	AgentTypeMismatchAction *string   `json:"agent_type_mismatch_action"` // models.ProjectAgentTypeFlag or ProjectAgentTypeRefuse
	// ExternalRef is set only by the external-ID apply.
	ExternalRef *models.ExternalRef `json:"-"`
}

// ListOptions filter and page a project list.
type ListOptions struct {
	// WorkspaceIDs limits the list to those Workspaces; nil lists every
	// Workspace the caller may see.
	WorkspaceIDs []uint
	// IncludeIDs are listed even outside WorkspaceIDs: the projects the
	// caller holds a Lead or Coordinator role on (DESIGN section 10). They
	// still pass the status and search filters.
	IncludeIDs []uint
	// Status filters by status ("" for any).
	Status   string
	Search   string
	Page     int
	PageSize int
}

// Asset is one entry of a project's asset set.
type Asset struct {
	Type string `json:"type"` // models.ProjectAsset*
	ID   string `json:"id"`
	// Name is filled on reads; ignored on writes.
	Name string `json:"name,omitempty"`
	// LeftOut is filled on reads (ignored on writes) when member Apps do not
	// get this asset, with the reason: AssetLeftOutChatOnly.
	LeftOut string `json:"left_out,omitempty"`
}

// AssetLeftOutChatOnly is the LeftOut of a tool with REST and MCP access
// both off: it works in chat only, and no App can hold it.
const AssetLeftOutChatOnly = "chat_only"

// AssetImpact is the preview of an asset change: the member Apps it would
// update and the edges that would need a push.
type AssetImpact struct {
	MemberApps int      `json:"member_apps"`
	EdgeApps   int      `json:"edge_apps"`
	Namespaces []string `json:"namespaces"`
	Added      []Asset  `json:"added"`
	Removed    []Asset  `json:"removed"`
}

// RoleAssignment is one Lead or Coordinator of a project.
type RoleAssignment struct {
	UserID uint   `json:"user_id"`
	Role   string `json:"role"` // models.ProjectRoleLead or ProjectRoleCoordinator
	Name   string `json:"name,omitempty"`
	Email  string `json:"email,omitempty"`
}

// InviteInput invites a user (UserID) or an email address.
type InviteInput struct {
	UserID     *uint    `json:"user_id"`
	Email      string   `json:"email"`
	Allocation *float64 `json:"allocation"`
	// ExpiresIn defaults to models.DefaultProjectInviteTTL.
	ExpiresIn time.Duration `json:"-"`
}

// Member is one membership with what the admin views show about it.
type Member struct {
	models.ProjectMember
	Name  string `json:"name"`
	Email string `json:"email"`
	// OnDefault: the member follows the project's default allocation.
	OnDefault bool `json:"on_default"`
	// EffectiveAllocation is the allocation applied as the member App's
	// monthly budget (nil: no limit).
	EffectiveAllocation *float64   `json:"effective_allocation"`
	KeyLastUsedAt       *time.Time `json:"key_last_used_at"`
}

// MemberUpdate changes one membership. A nil field is left unchanged.
type MemberUpdate struct {
	// Status: models.ProjectMemberActive or ProjectMemberSuspended.
	Status     *string  `json:"status"`
	Allocation *float64 `json:"allocation"`
	// UseDefault drops the member's override (back to the default).
	UseDefault bool `json:"use_default"`
}

// MyProject is a membership as the member sees it in the portal.
type MyProject struct {
	Project  models.Project `json:"project"`
	Status   string         `json:"status"`
	AppID    *uint          `json:"app_id"`
	Assets   []Asset        `json:"assets"`
	Usage    *MemberBudget  `json:"usage,omitempty"`
	JoinedAt time.Time      `json:"joined_at"`
	Role     string         `json:"role,omitempty"`
}

// Key is a credential shown to its owner: the member App's key or a
// personal key. Secret is set only where the credential rules show it.
type Key struct {
	CredentialID uint       `json:"credential_id"`
	KeyID        string     `json:"key_id"`
	Secret       string     `json:"secret,omitempty"`
	Active       bool       `json:"active"`
	Suspended    string     `json:"suspended_reason,omitempty"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

// PersonalKey is a user's personal key with its default project.
type PersonalKey struct {
	Key
	DefaultProjectID *uint `json:"default_project_id"`
	Eligible         bool  `json:"eligible"`
}

// MemberBudget is one member's position in a budget report.
type MemberBudget struct {
	// Kind is user or agent (models.ProjectMemberKind*); an agent member
	// has no user (UserID 0) and its Name is its agent App's.
	Kind   string `json:"kind"`
	UserID uint   `json:"user_id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	AppID  *uint  `json:"app_id"`
	Status string `json:"status"`
	// Allocation is the effective allocation (nil: no limit); OnDefault
	// says whether it is the project's default.
	Allocation *float64 `json:"allocation"`
	OnDefault  bool     `json:"on_default"`
	Spent      float64  `json:"spent"`
	// MemberUsage is Spent as a percent of Allocation (0 without one).
	MemberUsage float64 `json:"member_usage"`
}

// BudgetReport is a project's budget position in its current period.
type BudgetReport struct {
	ProjectID               uint       `json:"project_id"`
	Name                    string     `json:"name"`
	BudgetCode              string     `json:"budget_code"`
	Status                  string     `json:"status"`
	Archived                bool       `json:"archived"`
	Managed                 bool       `json:"managed"`
	MonthlyBudget           *float64   `json:"monthly_budget"`
	BudgetPeriod            string     `json:"budget_period"` // stored value; "" is monthly
	BudgetStartDate         *time.Time `json:"budget_start_date"`
	Enforcement             string     `json:"enforcement"`
	DefaultMemberAllocation *float64   `json:"default_member_allocation"`
	PeriodStart             time.Time  `json:"period_start"`
	PeriodEnd               time.Time  `json:"period_end"`
	// Spent is all spend charged to the project this period (API and chat,
	// deleted Apps included); ChatSpent is the chat part.
	Spent     float64 `json:"spent"`
	ChatSpent float64 `json:"chat_spent"`
	// SpentByCurrency splits Spent by currency; MixedCurrency is set when
	// there is more than one (enforcement then refuses, as team budgets).
	SpentByCurrency map[string]float64 `json:"spent_by_currency"`
	MixedCurrency   bool               `json:"mixed_currency"`
	Usage           float64            `json:"usage"` // percent of MonthlyBudget
	Allocated       float64            `json:"allocated"`
	Unallocated     float64            `json:"unallocated"` // negative when over-allocated
	OverBudget      bool               `json:"over_budget"`
	OverAllocated   bool               `json:"over_allocated"`
	// Blocking: the project hard-blocks and its Apps are being refused.
	Blocking bool           `json:"blocking"`
	Members  []MemberBudget `json:"members"`
}

// Resolution is what a request's project resolved to at authentication.
type Resolution struct {
	ProjectID  uint
	BudgetCode string
	// App is the App the request continues as: the credential's own App,
	// or for a personal key the user's member App in the project.
	App *models.App
	// AgentTypes is the project's rule for the caller's agent type. Only a
	// Microgateway sets it; Studio's embedded gateway does not check it.
	AgentTypes AgentTypeRule
}

// AppProject is the project a spend record of an App is charged to.
type AppProject struct {
	ProjectID  uint
	BudgetCode string
	// Archived: the project is archived (edges refuse personal keys
	// naming it, as the hub does).
	Archived bool
	// AgentTypes is the project's rule for the agent types of its requests.
	AgentTypes AgentTypeRule
}

// Range is a reporting window [Start, End) and the projects the caller may
// read in it. The API sets the scope from the caller's grants and project
// roles; it is fail closed: an empty scope covers no project.
type Range struct {
	Start time.Time
	End   time.Time
	// AllProjects: the caller reads every project, and the organisation
	// overview also shows the unattributed and total spend. Otherwise only
	// ProjectIDs are covered.
	AllProjects bool
	ProjectIDs  []uint
}

// Covers reports whether the range's scope includes the project.
func (r Range) Covers(projectID uint) bool {
	if r.AllProjects {
		return true
	}
	for _, id := range r.ProjectIDs {
		if id == projectID {
			return true
		}
	}
	return false
}

// Governance views (DESIGN section 13; figures in governance.go). Amounts
// are by currency and never added across currencies. Range figures cover
// [Start, End); Period figures are the project's current budget period.

// OrgOverview is the organisation overview: spend in projects against
// unattributed spend, and one row per project.
type OrgOverview struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	// InProjects is the range spend of the projects listed.
	InProjects map[string]float64 `json:"in_projects"`
	// Unattributed (spend charged to no project) and Total (all spend) are
	// shown only to callers who read every project (null otherwise); then
	// InProjects + Unattributed = Total.
	Unattributed map[string]float64 `json:"unattributed"`
	Total        map[string]float64 `json:"total"`
	// OverBudget and Blocking count the listed projects with that flag.
	OverBudget int                  `json:"over_budget"`
	Blocking   int                  `json:"blocking"`
	Projects   []ProjectOverviewRow `json:"projects"`

	// PendingPushes counts the listed projects with an App change no edge
	// has yet (MemberApps.PendingProjectCounts): an administrator's push
	// is pending, and each project's pending-push view lists the Apps.
	PendingPushes int `json:"pending_pushes"`
}

// ProjectOverviewRow is one project's line in the organisation overview.
type ProjectOverviewRow struct {
	ProjectID   uint               `json:"project_id"`
	Name        string             `json:"name"`
	BudgetCode  string             `json:"budget_code"`
	WorkspaceID uint               `json:"workspace_id"`
	Status      string             `json:"status"`
	Archived    bool               `json:"archived"`
	Spent       map[string]float64 `json:"spent"` // range, by currency
	// Range is the range's figures (Spent repeated, tokens, requests).
	Range         Usage         `json:"range"`
	Period        PeriodFigures `json:"period"`
	ActiveMembers int64         `json:"active_members"`
	TotalMembers  int64         `json:"total_members"` // not removed
	Daily         []DailyPoint  `json:"daily"`
}

// ProjectOverview is one project's Overview tab.
type ProjectOverview struct {
	ProjectID uint          `json:"project_id"`
	Start     time.Time     `json:"start"`
	End       time.Time     `json:"end"`
	Budget    *BudgetReport `json:"budget,omitempty"`
	// Period adds the forecast to the budget report's tiles.
	Period        PeriodFigures `json:"period"`
	ActiveMembers int64         `json:"active_members"`
	TotalMembers  int64         `json:"total_members"`
	// CostPerActiveMember is the range spend per active member, by currency
	// (empty without active members).
	CostPerActiveMember map[string]float64 `json:"cost_per_active_member"`
	Range               Usage              `json:"range"`
	Daily               []DailyPoint       `json:"daily"`
	ByModelDaily        []SeriesStack      `json:"by_model_daily"`
	ByMemberDaily       []SeriesStack      `json:"by_member_daily"`
	Members             []MemberRow        `json:"members"`
	Models              []ModelRow         `json:"models"`
	Access              []AccessRow        `json:"access"`
}

// MemberUsage is one member's drill-down in a project: their member App's
// figures.
type MemberUsage struct {
	ProjectID uint      `json:"project_id"`
	UserID    uint      `json:"user_id"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	Status    string    `json:"status"`
	AppID     *uint     `json:"app_id"`
	// Allocation is the effective allocation (nil: no limit); PeriodSpent
	// and PeriodUsage are this period's spend and its percent of it.
	Allocation  *float64     `json:"allocation"`
	OnDefault   bool         `json:"on_default"`
	PeriodStart time.Time    `json:"period_start"`
	PeriodEnd   time.Time    `json:"period_end"`
	PeriodSpent float64      `json:"period_spent"`
	PeriodUsage float64      `json:"period_usage"`
	Range       Usage        `json:"range"`
	Daily       []DailyPoint `json:"daily"`
	Models      []ModelRow   `json:"models"`
}

// UserProjects is one user's spend in each of their projects and outside
// projects.
type UserProjects struct {
	UserID   uint             `json:"user_id"`
	Start    time.Time        `json:"start"`
	End      time.Time        `json:"end"`
	Projects []UserProjectRow `json:"projects"`
	// OutsideSpent is the user's range spend charged to no project (their
	// own Apps and chat), shown only to callers who read every project
	// (null otherwise).
	OutsideSpent map[string]float64 `json:"outside_spent"` // by currency
	Outside      *Usage             `json:"outside"`
}

// UserProjectRow is the user's figures in one project: their member App's
// range figures (pinned Apps they own are the project's, not theirs).
type UserProjectRow struct {
	ProjectID  uint   `json:"project_id"`
	Name       string `json:"name"`
	BudgetCode string `json:"budget_code"`
	Status     string `json:"status"` // the membership's
	AppID      *uint  `json:"app_id"`
	Range      Usage  `json:"range"`
}

// Service is the Projects contract shared by both editions. Management
// calls take the acting user (audited as the actor; nil for the system)
// and enforce the permission matrix of DESIGN section 10 (projects grants
// or the actor's Lead/Coordinator role on that project). Portal calls act
// only on the caller's own invites, memberships and personal key.
type Service interface {
	// Enabled reports whether projects can be used (Enterprise). CE: false.
	Enabled() bool

	// Settings.
	GetSettings(ctx context.Context) (*models.ProjectSettings, error)
	UpdateSettings(ctx context.Context, actor *models.User, s models.ProjectSettings) (*models.ProjectSettings, error)
	// RequireProject and PersonalKeysEnabled are the request-path reads of
	// the settings: cached, invalidated on every replica, never an error.
	// CE: false.
	RequireProject() bool
	PersonalKeysEnabled() bool

	// Projects (CRUD bead).
	List(ctx context.Context, actor *models.User, opts ListOptions) ([]models.Project, int64, error)
	Get(ctx context.Context, actor *models.User, id uint) (*models.Project, error)
	Create(ctx context.Context, actor *models.User, in ProjectInput) (*models.Project, error)
	Update(ctx context.Context, actor *models.User, id uint, in ProjectInput) (*models.Project, error)
	// Delete removes a project with no spend history (ErrConflict otherwise:
	// archive it).
	Delete(ctx context.Context, actor *models.User, id uint) error
	Archive(ctx context.Context, actor *models.User, id uint) (*models.Project, error)
	Unarchive(ctx context.Context, actor *models.User, id uint) (*models.Project, error)
	// ApplyByExternalID creates or updates the project with that external
	// id (Operator/Terraform); created reports which.
	ApplyByExternalID(ctx context.Context, actor *models.User, externalID string, in ProjectInput) (p *models.Project, created bool, err error)

	// Roles (Leads and Coordinators; administrators only).
	GetRoles(ctx context.Context, actor *models.User, projectID uint) ([]RoleAssignment, error)
	SetRoles(ctx context.Context, actor *models.User, projectID uint, roles []RoleAssignment) ([]RoleAssignment, error)
	// RolesOf lists the project roles a user holds (project id → role), for
	// authorization and the effective-permissions view.
	RolesOf(ctx context.Context, userID uint) (map[uint]string, error)

	// Assets (CRUD bead stores the set; fan-out bead applies it to member
	// Apps in one transaction).
	GetAssets(ctx context.Context, actor *models.User, projectID uint) ([]Asset, error)
	SetAssets(ctx context.Context, actor *models.User, projectID uint, assets []Asset) ([]Asset, error)
	PreviewAssets(ctx context.Context, actor *models.User, projectID uint, assets []Asset) (*AssetImpact, error)
	// PendingPush lists the project's Apps with changes no edge has yet.
	PendingPush(ctx context.Context, actor *models.User, projectID uint) (*PendingPush, error)

	// Invites.
	ListInvites(ctx context.Context, actor *models.User, projectID uint, status string) ([]models.ProjectInvite, error)
	Invite(ctx context.Context, actor *models.User, projectID uint, in InviteInput) (*models.ProjectInvite, error)
	ResendInvite(ctx context.Context, actor *models.User, inviteID uint) (*models.ProjectInvite, error)
	RevokeInvite(ctx context.Context, actor *models.User, inviteID uint) error
	// MatchEmailInvites attaches pending email invites to a user whose
	// email Studio trusts (account creation, first login).
	MatchEmailInvites(ctx context.Context, user *models.User) error

	// Membership (admin side).
	ListMembers(ctx context.Context, actor *models.User, projectID uint) ([]Member, error)
	UpdateMember(ctx context.Context, actor *models.User, projectID, userID uint, in MemberUpdate) (*Member, error)
	RemoveMember(ctx context.Context, actor *models.User, projectID, userID uint) error
	// UserDeactivated ends a disabled or deleted user's memberships.
	UserDeactivated(ctx context.Context, userID uint) error

	// Portal: the caller's own invites, memberships and keys.
	MyInvites(ctx context.Context, user *models.User) ([]models.ProjectInvite, error)
	AcceptInvite(ctx context.Context, user *models.User, inviteID uint) (*MyProject, error)
	DeclineInvite(ctx context.Context, user *models.User, inviteID uint) error
	MyProjects(ctx context.Context, user *models.User) ([]MyProject, error)
	MyProject(ctx context.Context, user *models.User, projectID uint) (*MyProject, error)
	Leave(ctx context.Context, user *models.User, projectID uint) error
	MemberKey(ctx context.Context, user *models.User, projectID uint) (*Key, error)
	RotateMemberKey(ctx context.Context, user *models.User, projectID uint) (*Key, error)

	// Personal keys.
	GetPersonalKey(ctx context.Context, user *models.User) (*PersonalKey, error)
	CreatePersonalKey(ctx context.Context, user *models.User, defaultProjectID uint) (*PersonalKey, error)
	RotatePersonalKey(ctx context.Context, user *models.User) (*PersonalKey, error)
	RevokePersonalKey(ctx context.Context, user *models.User) error
	SetDefaultProject(ctx context.Context, user *models.User, projectID *uint) (*PersonalKey, error)

	// Budget (enforcement bead).
	GetBudgetReport(ctx context.Context, actor *models.User, projectID uint) (*BudgetReport, error)
	ResetBudget(ctx context.Context, actor *models.User, projectID uint) error

	// Governance reads (governance bead): projects read, or a Lead or
	// Coordinator role on the project (their projects only in the overview).
	Overview(ctx context.Context, actor *models.User, r Range) (*OrgOverview, error)
	ProjectOverview(ctx context.Context, actor *models.User, projectID uint, r Range) (*ProjectOverview, error)
	MemberUsage(ctx context.Context, actor *models.User, projectID, userID uint, r Range) (*MemberUsage, error)
	UserProjects(ctx context.Context, actor *models.User, userID uint, r Range) (*UserProjects, error)

	// Request path (gateway beads). ResolveRequest resolves the project of a
	// request authenticated with cred (App key or personal key; nil when
	// app was named another way: a token client, an auth plugin, the
	// loopback hand-off) and its X-Tyk-Project value (code, "" when
	// absent), returning the App the request continues as, or one of the
	// *Error refusals. A nil Resolution with a nil error is a request
	// charged to no project. CE: an App with no header resolves to nothing;
	// anything else is refused.
	ResolveRequest(ctx context.Context, cred *models.Credential, app *models.App, code string) (*Resolution, error)
	// ProjectForApp is the project spend of an App is charged to (cached;
	// deleted Apps and archived projects included). ok is false when none.
	ProjectForApp(appID uint) (p AppProject, ok bool)

	// ClearCache drops cached settings and lookups.
	ClearCache()
}
