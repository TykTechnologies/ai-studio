package models

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Projects are billable budget codes with their own assets, members, keys
// and budget (Enterprise; TAS-78/79/80, features/Projects.md). The tables
// exist in Community Edition, where they stay empty: records carry no
// project and every project endpoint answers 402.

// Project statuses.
const (
	ProjectStatusActive   = "active"
	ProjectStatusArchived = "archived"
)

// Project budget enforcement modes, the same strings and meaning as team
// budgets (TeamBudgetAlertOnly, TeamBudgetHardBlock).
const (
	ProjectEnforcementAlertOnly = TeamBudgetAlertOnly
	ProjectEnforcementHardBlock = TeamBudgetHardBlock
)

// What a project does with a request whose agent type it does not expect.
const (
	ProjectAgentTypeFlag   = "flag"   // allow it, and flag its chat record
	ProjectAgentTypeRefuse = "refuse" // refuse it if its type is verified, else flag it
)

// Project is one billable project: a budget code with its asset set,
// budget ceiling and default member allocation. It belongs to one
// Workspace (stamped like every other Workspace object, and kept out of
// ordinary updates by the BeforeUpdate guard).
//
// MonthlyBudget follows the App, LLM and team budget semantics: nil is no
// ceiling, 0 refuses at once (when hard-blocking), > 0 is the ceiling per
// BudgetPeriod.
type Project struct {
	gorm.Model

	// WorkspaceID is the Workspace that owns the project; 0 reads as the
	// Default workspace (EffectiveWorkspaceID).
	WorkspaceID uint `json:"workspace_id" gorm:"not null;default:0;index"`

	// ExternalRef: the caller-defined external_id and managed_by
	// (external_ref.go); Project is in ExternalRefModels, whose partial
	// unique index on external_id EnsureExternalIDIndexes creates.
	ExternalRef

	Name string `json:"name" gorm:"size:255;not null"`
	// BudgetCode is the charge number, as entered (trimmed). It is unique
	// among live projects without regard to case (CodeKey) and is copied
	// onto every spend record, so changing it never rewrites history.
	BudgetCode string `json:"budget_code" gorm:"size:64;not null"`
	// CodeKey is BudgetCodeKey(BudgetCode), kept in step on every save. The
	// partial unique index idx_projects_code_key covers the live rows.
	CodeKey     string `json:"-" gorm:"size:64;not null"`
	Description string `json:"description" gorm:"size:1024"`
	Status      string `json:"status" gorm:"size:16;not null;default:'active';index"`

	MonthlyBudget *float64 `json:"monthly_budget"`
	// BudgetPeriod is how often the ceiling renews (budget.PeriodKind):
	// "" (monthly), "monthly", "weekly" or "daily".
	BudgetPeriod    string     `json:"budget_period" gorm:"size:16;not null;default:''"`
	BudgetStartDate *time.Time `json:"budget_start_date"`
	Enforcement     string     `json:"enforcement" gorm:"size:16;not null;default:'alert_only'"`
	// DefaultMemberAllocation is the monthly budget of a member App whose
	// member has no override; nil is no limit of its own.
	DefaultMemberAllocation *float64 `json:"default_member_allocation"`

	// ExpectedAgentTypes are the agent types (CatalogAgentType.ID) the
	// project's requests should come from; empty expects nothing.
	// AgentTypeMismatchAction is what happens to a request of another type.
	// Only a verified type (authidentity.AgentType.Verified: from a token or
	// the registry) is ever refused; a declared, detected or missing one is
	// flagged whatever the action.
	ExpectedAgentTypes      []string `json:"expected_agent_types" gorm:"type:text;serializer:json"`
	AgentTypeMismatchAction string   `json:"agent_type_mismatch_action" gorm:"size:16;not null;default:'flag'"`
}

// TableName pins the table name.
func (Project) TableName() string { return "projects" }

// IsManaged reports whether the project has a budget ceiling.
func (p *Project) IsManaged() bool { return p != nil && p.MonthlyBudget != nil }

// HardBlocks reports whether reaching the ceiling refuses the project's
// member and pinned Apps.
func (p *Project) HardBlocks() bool {
	return p.IsManaged() && p.Enforcement == ProjectEnforcementHardBlock
}

// IsArchived reports whether the project is archived.
func (p *Project) IsArchived() bool { return p != nil && p.Status == ProjectStatusArchived }

// BeforeCreate validates the budget code, sets CodeKey from it, stamps the
// Workspace and validates the external reference.
func (p *Project) BeforeCreate(tx *gorm.DB) error {
	code, err := NormalizeBudgetCode(p.BudgetCode)
	if err != nil {
		return err
	}
	p.BudgetCode = code
	p.CodeKey = BudgetCodeKey(code)
	return stampRefOnCreate(tx, &p.WorkspaceID, p.ExternalRef)
}

// BeforeUpdate keeps the Workspace stamp and the external_id rules
// (keepOnUpdate). An update that writes budget_code has it validated and
// normalised and writes code_key with it (syncCodeKeyOnUpdate); one that
// does not write it is not checked.
func (p *Project) BeforeUpdate(tx *gorm.DB) error {
	if err := syncCodeKeyOnUpdate(tx); err != nil {
		return err
	}
	return keepOnUpdate(tx)
}

// AfterDelete removes the caps of the project's sessions, which an id used
// again must not have.
func (p *Project) AfterDelete(tx *gorm.DB) error {
	return DeleteSessionCaps(tx, SessionCapProject, strconv.FormatUint(uint64(p.ID), 10))
}

// syncCodeKeyOnUpdate validates and normalises the budget code an update
// writes, and writes code_key with it, so idx_projects_code_key always
// guards the stored code. An update writes budget_code when it is a Save
// (the hooked model is the destination), a map naming the column, or a
// struct Updates whose BudgetCode is set or selected by name; an omitted or
// unselected column is not written.
func syncCodeKeyOnUpdate(tx *gorm.DB) error {
	stmt := tx.Statement
	cols, restricted := stmt.SelectAndOmitColumns(false, true)
	selected, listed := cols["budget_code"]
	if listed && !selected {
		return nil // omitted
	}
	var raw string
	switch dest := stmt.Dest.(type) {
	case map[string]interface{}:
		key := ""
		for _, k := range []string{"budget_code", "BudgetCode"} {
			if _, ok := dest[k]; ok {
				key = k
			}
		}
		if key == "" || (restricted && !listed) {
			return nil
		}
		s, ok := dest[key].(string)
		if !ok {
			return ErrInvalidBudgetCode
		}
		raw = s
		delete(dest, key)
	default:
		if restricted && !listed {
			return nil
		}
		dv := reflect.ValueOf(stmt.Dest)
		for dv.Kind() == reflect.Pointer {
			dv = dv.Elem()
		}
		if dv.Kind() != reflect.Struct {
			return nil
		}
		f := dv.FieldByName("BudgetCode")
		if !f.IsValid() || f.Kind() != reflect.String {
			return nil
		}
		raw = f.String()
		isSave := dv == stmt.ReflectValue
		if raw == "" && !isSave && !(listed && selected) {
			return nil // a zero field of a struct Updates is not written
		}
	}
	code, err := NormalizeBudgetCode(raw)
	if err != nil {
		return err
	}
	stmt.SetColumn("budget_code", code)
	stmt.SetColumn("code_key", BudgetCodeKey(code))
	if restricted {
		if _, ok := cols["code_key"]; !ok {
			stmt.Selects = append(stmt.Selects, "code_key")
		}
	}
	return stmt.Error
}

// budgetCodePattern is the header-safe form of a budget code (it travels in
// X-Tyk-Project): a letter or digit, then up to 63 letters, digits, dots,
// underscores, slashes or hyphens.
var budgetCodePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,63}$`)

// ErrInvalidBudgetCode is returned for a budget code that is empty, too long
// or not header-safe.
var ErrInvalidBudgetCode = errors.New("a budget code is 1 to 64 letters, digits, '.', '_', '/' or '-', starting with a letter or digit")

// NormalizeBudgetCode trims code and checks it against the budget code
// rules, returning the stored form.
func NormalizeBudgetCode(code string) (string, error) {
	code = strings.TrimSpace(code)
	if !budgetCodePattern.MatchString(code) {
		return "", ErrInvalidBudgetCode
	}
	return code, nil
}

// BudgetCodeKey is the form budget codes are unique and matched by: trimmed
// and lower-cased. X-Tyk-Project values are compared by it too.
func BudgetCodeKey(code string) string {
	return strings.ToLower(strings.TrimSpace(code))
}

// Project asset types: what a project's asset set may hold. AssetID is the
// object's numeric id as a string, except for plugin resources
// ("<plugin_id>:<slug>:<instance>").
const (
	ProjectAssetLLM            = "llm"
	ProjectAssetTool           = "tool"
	ProjectAssetDatasource     = "datasource"
	ProjectAssetMCPServer      = "mcp_server"
	ProjectAssetModelRouter    = "model_router"
	ProjectAssetSemanticRouter = "semantic_router"
	ProjectAssetPluginResource = "plugin_resource"
)

// ProjectAssetTypes lists every asset type, in display order.
func ProjectAssetTypes() []string {
	return []string{
		ProjectAssetLLM, ProjectAssetTool, ProjectAssetDatasource, ProjectAssetMCPServer,
		ProjectAssetModelRouter, ProjectAssetSemanticRouter, ProjectAssetPluginResource,
	}
}

// ProjectAsset is one entry of a project's asset set; member Apps get a
// copy (materialised, D5).
type ProjectAsset struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	ProjectID uint      `json:"project_id" gorm:"not null;uniqueIndex:idx_project_assets_unique,priority:1"`
	AssetType string    `json:"asset_type" gorm:"size:32;not null;uniqueIndex:idx_project_assets_unique,priority:2"`
	AssetID   string    `json:"asset_id" gorm:"size:255;not null;uniqueIndex:idx_project_assets_unique,priority:3"`
	CreatedAt time.Time `json:"created_at"`
}

// TableName pins the table name.
func (ProjectAsset) TableName() string { return "project_assets" }

// Project membership statuses. A removed member keeps the row (and their
// member App, deactivated) for history; rejoining reuses both. A pending
// member is an auto-provisioned agent awaiting approval (TAS-51,
// znqr.15): its App's key is off and its token binding pending until an
// approver accepts it.
const (
	ProjectMemberActive    = "active"
	ProjectMemberSuspended = "suspended"
	ProjectMemberRemoved   = "removed"
	ProjectMemberPending   = "pending"
)

// Project member kinds (D1 option D): a user, or an agent, whose member
// App is an App of kind agent.
const (
	ProjectMemberKindUser  = "user"
	ProjectMemberKindAgent = "agent"
)

// ProjectMember is a membership of a project: a user's (one row per
// project and user, whatever its status) or an agent's (one row per
// project and agent App; UserID is 0, there is no user). The unique
// indexes are partial, by kind (ensureProjectIndexes).
type ProjectMember struct {
	ID        uint   `json:"id" gorm:"primaryKey"`
	ProjectID uint   `json:"project_id" gorm:"not null;index"`
	Kind      string `json:"kind" gorm:"size:16;not null;default:'user'"`
	UserID    uint   `json:"user_id" gorm:"not null;index"`
	Status    string `json:"status" gorm:"size:16;not null;default:'active'"`
	// Allocation overrides the project's DefaultMemberAllocation for this
	// member; nil follows the default.
	Allocation *float64 `json:"allocation"`
	// AppID is the member App, created on joining.
	AppID     *uint      `json:"app_id" gorm:"index"`
	JoinedAt  time.Time  `json:"joined_at"`
	RemovedAt *time.Time `json:"removed_at"`
	InvitedBy *uint      `json:"invited_by"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// TableName pins the table name.
func (ProjectMember) TableName() string { return "project_members" }

// BeforeCreate makes a membership without a kind a user's.
func (m *ProjectMember) BeforeCreate(*gorm.DB) error {
	if m.Kind == "" {
		m.Kind = ProjectMemberKindUser
	}
	return nil
}

// Project invite statuses.
const (
	ProjectInvitePending  = "pending"
	ProjectInviteAccepted = "accepted"
	ProjectInviteDeclined = "declined"
	ProjectInviteRevoked  = "revoked"
	ProjectInviteExpired  = "expired"
)

// DefaultProjectInviteTTL is how long an invite stays open by default.
const DefaultProjectInviteTTL = 14 * 24 * time.Hour

// ProjectInvite invites a user, or an email address with no account yet,
// to a project. At most one pending invite per project and user, and per
// project and email (partial unique indexes, ensureProjectIndexes).
type ProjectInvite struct {
	ID        uint  `json:"id" gorm:"primaryKey"`
	ProjectID uint  `json:"project_id" gorm:"not null;index"`
	UserID    *uint `json:"user_id" gorm:"index"`
	// Email is lower-cased and trimmed (NormalizeInviteEmail); empty for an
	// invite addressed to a user only.
	Email  string `json:"email" gorm:"size:255;not null;default:'';index"`
	Status string `json:"status" gorm:"size:16;not null;default:'pending';index"`
	// Allocation, when set, becomes the member's allocation override on
	// accepting.
	Allocation *float64   `json:"allocation"`
	InvitedBy  uint       `json:"invited_by"`
	ExpiresAt  time.Time  `json:"expires_at"`
	AcceptedAt *time.Time `json:"accepted_at"`
	// TokenHash is the hash of the email link's token; never returned.
	TokenHash *string   `json:"-" gorm:"size:80;uniqueIndex"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (ProjectInvite) TableName() string { return "project_invites" }

// NormalizeInviteEmail is the stored and matched form of an invite's email.
func NormalizeInviteEmail(email string) string {
	return strings.ToLower(strings.TrimSpace(email))
}

// Project roles (D13): who holds which fixed per-project role. A Lead has
// everything a Coordinator has (DESIGN section 10).
const (
	ProjectRoleLead        = "lead"
	ProjectRoleCoordinator = "coordinator"
)

// ProjectRole names one user's role on one project (one role per user per
// project).
type ProjectRole struct {
	ID         uint      `json:"id" gorm:"primaryKey"`
	ProjectID  uint      `json:"project_id" gorm:"not null;uniqueIndex:idx_project_roles_unique,priority:1"`
	UserID     uint      `json:"user_id" gorm:"not null;uniqueIndex:idx_project_roles_unique,priority:2;index"`
	Role       string    `json:"role" gorm:"size:16;not null"`
	AssignedBy *uint     `json:"assigned_by"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// TableName pins the table name.
func (ProjectRole) TableName() string { return "project_roles" }

// ProjectRoleInForce keeps the project_roles rows that are in force: the
// one rule for whether a held project role counts (y6b9). A suspended or
// removed membership of the project voids the user's role on it,
// everywhere a role is read for authorization or as a role holder. A role
// held with no membership row is a valid assignment and keeps working:
// suspension and removal are states of a membership row, so they only
// apply where one exists. The query must name the project_roles table.
func ProjectRoleInForce(db *gorm.DB) *gorm.DB {
	// The kind is inlined, not bound, so a cached generic plan can use the
	// partial unique index on (project_id, user_id) WHERE kind = 'user'.
	return db.Where(
		"(NOT EXISTS (SELECT 1 FROM project_members pm WHERE pm.project_id = project_roles.project_id AND pm.user_id = project_roles.user_id AND pm.kind = '"+ProjectMemberKindUser+"')"+
			" OR EXISTS (SELECT 1 FROM project_members pm WHERE pm.project_id = project_roles.project_id AND pm.user_id = project_roles.user_id AND pm.kind = '"+ProjectMemberKindUser+"' AND pm.status = ?))",
		ProjectMemberActive)
}

// MembershipKeepsRole is ProjectRoleInForce for a role whose user's
// membership row of the project is at hand, with status: only an active
// membership keeps the role.
func MembershipKeepsRole(status string) bool {
	return status == ProjectMemberActive
}

// ProjectRoleUserIDs lists the users holding any of roles on a project (both
// Leads and Coordinators when roles is empty), by user id. Only roles in
// force count (ProjectRoleInForce).
func ProjectRoleUserIDs(db *gorm.DB, projectID uint, roles ...string) ([]uint, error) {
	q := db.Model(&ProjectRole{}).Where("project_roles.project_id = ?", projectID).Scopes(ProjectRoleInForce)
	if len(roles) > 0 {
		q = q.Where("project_roles.role IN ?", roles)
	}
	var ids []uint
	if err := q.Order("project_roles.user_id").Pluck("project_roles.user_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list project %d role holders: %w", projectID, err)
	}
	return ids, nil
}

// UserProjectRole is one project role a user holds, with the project's
// identifying fields.
type UserProjectRole struct {
	ProjectID   uint   `json:"project_id"`
	ProjectName string `json:"project_name"`
	BudgetCode  string `json:"budget_code"`
	WorkspaceID uint   `json:"workspace_id"`
	Role        string `json:"role"`
}

// ProjectRolesOfUser lists the project roles a user holds on live (not
// deleted) projects, by project name. A disabled user holds none: the role
// ends the moment the account is disabled, on every replica, whatever a
// session cache still says. Only roles in force count: a suspended or
// removed membership voids the role (ProjectRoleInForce).
func ProjectRolesOfUser(db *gorm.DB, userID uint) ([]UserProjectRole, error) {
	var rows []UserProjectRole
	err := db.Table("project_roles").
		Select("project_roles.project_id, projects.name AS project_name, projects.budget_code, projects.workspace_id, project_roles.role").
		Joins("JOIN projects ON projects.id = project_roles.project_id AND projects.deleted_at IS NULL").
		Joins("JOIN users ON users.id = project_roles.user_id AND users.deleted_at IS NULL AND users.disabled = ?", false).
		Where("project_roles.user_id = ?", userID).
		Scopes(ProjectRoleInForce).
		Order("projects.name ASC, project_roles.project_id ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list project roles of user %d: %w", userID, err)
	}
	return rows, nil
}

// projectSettingsRowID is the one row of project_settings.
const projectSettingsRowID = 1

// ProjectSettings are the global project switches (one row; a missing row
// means the defaults, both off).
type ProjectSettings struct {
	ID uint `json:"-" gorm:"primaryKey;autoIncrement:false"`
	// PersonalKeysEnabled lets users with two or more active memberships
	// create a personal key (D8).
	PersonalKeysEnabled bool `json:"personal_keys_enabled" gorm:"not null;default:false"`
	// RequireProject refuses requests of unpinned ordinary Apps, and their
	// creation or approval without a pin (D10).
	RequireProject bool      `json:"require_project" gorm:"not null;default:false"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// TableName keeps the table name plural, as rate_limit_settings.
func (ProjectSettings) TableName() string { return "project_settings" }

// GetProjectSettings reads the settings row, or the defaults when there is
// none.
func GetProjectSettings(db *gorm.DB) (*ProjectSettings, error) {
	var s ProjectSettings
	err := db.Where("id = ?", projectSettingsRowID).Limit(1).Find(&s).Error
	if err != nil {
		return nil, err
	}
	s.ID = projectSettingsRowID
	return &s, nil
}

// SaveProjectSettings writes the settings row (insert or replace).
func SaveProjectSettings(db *gorm.DB, s *ProjectSettings) error {
	s.ID = projectSettingsRowID
	return db.Save(s).Error
}

// Credential kinds. An App key is the zero value, so every existing row is
// one.
const (
	CredentialKindApp      = ""
	CredentialKindPersonal = "personal"
)

// Credential suspension reasons (Credential.SuspendedReason): why a
// credential is off when nobody revoked it. Empty when it is not suspended.
const (
	CredentialSuspendedPersonalKeysOff   = "personal_keys_disabled"
	CredentialSuspendedTooFewMemberships = "too_few_memberships"
	CredentialSuspendedMembership        = "membership_suspended"
	CredentialSuspendedMembershipRemoved = "membership_removed"
	CredentialSuspendedProjectArchived   = "project_archived"
	// CredentialSuspendedAgent: the agent App is suspended or revoked
	// (services.SetAgentStatus); reactivating it switches the key back on.
	CredentialSuspendedAgent = "agent_suspended"
	// CredentialSuspendedPendingApproval: an auto-provisioned agent member
	// awaits approval (znqr.15); approving it switches the key on.
	CredentialSuspendedPendingApproval = "pending_approval"
	// CredentialSuspendedApproving: an approval of such a member has
	// claimed it and is switching its key on. One left behind longer than
	// the approval lease (a crash) may be claimed again, to finish it, or
	// rejected.
	CredentialSuspendedApproving = "approving"
)

// ErrManagedByProject refuses a change to a member App outside its
// project: its assets, project, owner, Workspace, budget, period and name
// follow the project, and it is removed with the membership.
var ErrManagedByProject = errors.New("this App is managed by its project: change the project or the membership instead")

// appProjectColumns are written only by an explicit statement selecting
// them (SetAppProject, or the member App's insert).
var appProjectColumns = []string{"project_id", "managed_by_project", "kind", "owner_type"}

// ErrImplicitProjectChange is returned for an App update that names
// project_id or managed_by_project in its values without selecting them.
var ErrImplicitProjectChange = errors.New(`apps.project_id is only written by models.SetAppProject`)

// keepProjectOnUpdate is the App's BeforeUpdate guard for project_id and
// managed_by_project, as wsstamp.KeepOnUpdate is for workspace_id: unless
// the statement selects a column by name, the update leaves it alone, so
// a struct rebuilt from a request cannot unpin or re-pin an App. A map
// update naming one without selecting it is refused. Inserts are not
// affected.
func keepProjectOnUpdate(tx *gorm.DB) error {
	selected := map[string]bool{}
	for _, s := range tx.Statement.Selects {
		selected[s] = true
	}
	fields := map[string]string{"project_id": "ProjectID", "managed_by_project": "ManagedByProject", "kind": "Kind", "owner_type": "OwnerType"}
	for _, col := range appProjectColumns {
		if selected[col] || selected[fields[col]] {
			continue
		}
		if values, ok := tx.Statement.Dest.(map[string]interface{}); ok {
			if _, named := values[col]; named {
				return ErrImplicitProjectChange
			}
			if _, named := values[fields[col]]; named {
				return ErrImplicitProjectChange
			}
		}
		tx.Statement.Omits = append(tx.Statement.Omits, col)
	}
	return nil
}

// SetAppProject pins an ordinary App to a project, or unpins it (nil). It
// is the only update that writes apps.project_id. A member App
// (managed_by_project) never changes project: ErrManagedByProject.
func SetAppProject(tx *gorm.DB, appID uint, projectID *uint) error {
	var app App
	if err := tx.Select("id", "managed_by_project", "owner_type").First(&app, appID).Error; err != nil {
		return err
	}
	if app.ManagedByProject {
		return ErrManagedByProject
	}
	if app.OwnerType == AppOwnerProject {
		return ErrProjectOwnedAgent
	}
	return tx.Model(&App{}).Where("id = ?", appID).Select("project_id").
		Updates(map[string]interface{}{"project_id": projectID}).Error
}

// ExcludeMemberApps leaves member Apps out of an App query: the portal's
// Apps are the user's own, a project's member Apps show under Projects
// (D15).
func ExcludeMemberApps(db *gorm.DB) *gorm.DB {
	return db.Where("apps.managed_by_project = ?", false)
}

// KeepProjectID puts original's project_id and managed_by_project back in
// modified (an object hook's result): pinning an App or making it a member
// App is an authorized API operation, never a plugin's side effect. Only
// Apps carry them; anything else, or a pair of different types, is left
// alone.
func KeepProjectID(original, modified any) {
	o, m := reflect.ValueOf(original), reflect.ValueOf(modified)
	if o.Kind() != reflect.Pointer || m.Kind() != reflect.Pointer || o.IsNil() || m.IsNil() ||
		o.Type() != m.Type() || o.Elem().Kind() != reflect.Struct {
		return
	}
	for _, name := range []string{"ProjectID", "ManagedByProject", "Kind", "OwnerType"} {
		of, mf := o.Elem().FieldByName(name), m.Elem().FieldByName(name)
		if !of.IsValid() || !mf.CanSet() || of.Type() != mf.Type() {
			continue
		}
		mf.Set(of)
	}
}

// ensureProjectIndexes creates the partial unique indexes of the project
// tables, and drops the ones they replaced (InitModels; IF [NOT] EXISTS,
// so every start). Postgres and SQLite take the same statements.
func ensureProjectIndexes(db *gorm.DB) error {
	stmts := []struct{ name, sql string }{
		// Budget codes are unique among live projects without regard to case.
		{"idx_projects_code_key", "CREATE UNIQUE INDEX IF NOT EXISTS idx_projects_code_key ON projects (code_key) WHERE deleted_at IS NULL"},
		// One pending invite per project and user, and per project and email.
		{"idx_project_invites_pending_user", "CREATE UNIQUE INDEX IF NOT EXISTS idx_project_invites_pending_user ON project_invites (project_id, user_id) WHERE status = 'pending' AND user_id IS NOT NULL"},
		{"idx_project_invites_pending_email", "CREATE UNIQUE INDEX IF NOT EXISTS idx_project_invites_pending_email ON project_invites (project_id, email) WHERE status = 'pending' AND email <> ''"},
		// One membership per project and user, and per project and agent
		// App. They replace the unique index on (project_id, user_id) of
		// schema 76 and earlier, which agent members (user_id 0) break:
		// created first, so memberships are never without a unique index
		// if a start stops between the statements.
		{"idx_project_members_user", "CREATE UNIQUE INDEX IF NOT EXISTS idx_project_members_user ON project_members (project_id, user_id) WHERE kind = 'user'"},
		{"idx_project_members_agent", "CREATE UNIQUE INDEX IF NOT EXISTS idx_project_members_agent ON project_members (project_id, app_id) WHERE kind = 'agent'"},
		{"idx_project_members_unique", "DROP INDEX IF EXISTS idx_project_members_unique"},
		// One live personal key per user.
		{"idx_credentials_personal_user", "CREATE UNIQUE INDEX IF NOT EXISTS idx_credentials_personal_user ON credentials (user_id) WHERE kind = 'personal' AND deleted_at IS NULL"},
	}
	for _, s := range stmts {
		if err := db.Exec(s.sql).Error; err != nil {
			return fmt.Errorf("creating %s: %w", s.name, err)
		}
	}
	return nil
}

// keepAppOnUpdate is the App's BeforeUpdate: the project columns
// (keepProjectOnUpdate), then the Workspace stamp and external_id rules
// (keepOnUpdate).
func keepAppOnUpdate(tx *gorm.DB) error {
	if err := keepProjectOnUpdate(tx); err != nil {
		return err
	}
	return keepOnUpdate(tx)
}

// ProjectNames maps each of ids that exists to its project's name.
func ProjectNames(db *gorm.DB, ids []uint) (map[uint]string, error) {
	out := map[uint]string{}
	if len(ids) == 0 {
		return out, nil
	}
	var rows []Project
	if err := db.Select("id", "name").Where("id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, p := range rows {
		out[p.ID] = p.Name
	}
	return out, nil
}
