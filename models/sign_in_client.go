package models

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Sign-in clients (znqr.32, TAS-122) are the public OAuth clients a coding
// agent signs in with: one per agent type, seeded by Studio, so a user runs
// the agent's own login (Claude Code's forceLoginGatewayUrl, Codex's
// gateway_oauth) against {studio}/x/{agent-type}/ and gets a token bound to
// that agent type. They are provisioned, not self-registered, so the device
// grant serves them.

// The agent types that have a sign-in client. The id is the contract id
// (Sources.AgentType, policy packs); the slug is its path segment under /x/.
const (
	AgentTypeClaudeCode = "claude_code"
	AgentTypeCodex      = "codex"
	AgentTypeOpenCode   = "opencode"
	AgentTypeGeneric    = "generic"
)

// SignInAgentTypes lists the agent types Studio seeds a sign-in client for.
var SignInAgentTypes = []string{AgentTypeClaudeCode, AgentTypeCodex, AgentTypeOpenCode, AgentTypeGeneric}

// DefaultSignInTokenTTLSeconds is the access token lifetime of a sign-in
// client that sets none. An agent refreshes it; Claude Code wants at least an
// hour.
const DefaultSignInTokenTTLSeconds = 3600

// signInRedirectPaths are the loopback callback paths each agent's own login
// uses. The port is free (RFC 8252 section 7.3, oauthredirect.LoopbackMatch);
// an admin can change the list per client.
var signInRedirectPaths = map[string][]string{
	AgentTypeClaudeCode: {"/callback"},
	AgentTypeCodex:      {"/auth/callback"},
	AgentTypeOpenCode:   {"/callback", "/mcp/oauth/callback"},
	AgentTypeGeneric:    {"/callback"},
}

// signInClientNames are the names the consent and device pages show.
var signInClientNames = map[string]string{
	AgentTypeClaudeCode: "Claude Code",
	AgentTypeCodex:      "Codex",
	AgentTypeOpenCode:   "OpenCode",
	AgentTypeGeneric:    "Coding agent",
}

// SignInScope is the scope a sign-in client registers and is issued: LLM
// access through the gateway (oauthscope.LLM).
const SignInScope = oauthscope.LLM

// SignInGrantTypes are the grants a sign-in client registers.
var SignInGrantTypes = []string{"urn:ietf:params:oauth:grant-type:device_code", "refresh_token", "authorization_code"}

// AgentTypeSlug maps a contract id to its path segment: claude_code is
// claude-code.
func AgentTypeSlug(agentType string) string {
	return strings.ReplaceAll(agentType, "_", "-")
}

// AgentTypeFromSlug maps a path segment back to a contract id. It reports
// false for a segment that names no sign-in agent type (an underscore form
// included, so each type has one path).
func AgentTypeFromSlug(slug string) (string, bool) {
	if strings.Contains(slug, "_") {
		return "", false
	}
	id := strings.ReplaceAll(slug, "-", "_")
	for _, t := range SignInAgentTypes {
		if t == id {
			return id, true
		}
	}
	return "", false
}

// SignInClientID is the client_id of the sign-in client for agentType. It is
// fixed and readable so an agent's config can name it (Codex sends it); a
// dynamically registered client_id is 32 hex characters and never collides.
func SignInClientID(agentType string) string {
	return AgentTypeSlug(agentType)
}

// SignInBinding is what a sign-in token is bound to, recorded on the device
// authorization at approval and copied onto every access and refresh token
// it issues. AgentType comes from the client (the /x/{agent-type}/ path it
// signed in through); ProjectID from the user's choice at approval; PolicyID
// and PolicyVersion from the policy pack that applied to the agent type and
// project (ResolveAgentPolicy) when the token was issued. A refresh re-reads the assignment.
// All empty on a token any other client was issued.
type SignInBinding struct {
	AgentType     string `json:"agent_type,omitempty" gorm:"type:varchar(64);not null;default:''"`
	ProjectID     *uint  `json:"project_id,omitempty" gorm:"column:project_id"`
	PolicyID      string `json:"policy_id,omitempty" gorm:"type:varchar(255);not null;default:''"`
	PolicyVersion string `json:"policy_version,omitempty" gorm:"type:varchar(64);not null;default:''"`
}

// IsSet reports whether b binds a token: a sign-in client issued it. The
// agent type is what makes a token a sign-in token; a binding without one
// binds nothing (the policy and project are only ever set with it).
func (b SignInBinding) IsSet() bool { return b.AgentType != "" }

// AgentPolicyAssignment assigns a policy pack (PolicyPack) to an agent type
// Studio-wide (ProjectID nil), to a project (AgentType ""), or to one agent
// type in one project. ResolveAgentPolicy picks the one that applies.
// PackVersion and Checksum are always the pack's current version: a publish
// or rollback moves them along (services.PolicyPackService, which also
// checks that the references exist). Admin only.
//
// A row whose pack is missing or has no published version is broken, not
// absent: ResolveAgentPolicy returns ErrAgentPolicyNotPublished for it.
type AgentPolicyAssignment struct {
	ID uint `json:"id" gorm:"primaryKey"`
	// AgentType "" is every agent type of the project.
	AgentType string `json:"agent_type" gorm:"type:varchar(64);not null;index"`
	// ProjectID nil is the Studio-wide assignment for the agent type.
	ProjectID   *uint     `json:"project_id,omitempty" gorm:"column:project_id;index"`
	PackID      string    `json:"pack_id" gorm:"type:varchar(255);not null"`
	PackVersion string    `json:"pack_version" gorm:"type:varchar(64);not null"`
	Checksum    string    `json:"checksum" gorm:"type:varchar(128);not null;default:''"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Invalid is set in lists when PackID names no published pack
	// (MarkInvalidPolicyAssignments). Not stored.
	Invalid bool `json:"invalid,omitempty" gorm:"-"`
}

func (AgentPolicyAssignment) TableName() string { return "agent_policy_assignments" }

// ErrAgentPolicyAssignmentNotFound is returned when no assignment applies.
var ErrAgentPolicyAssignmentNotFound = errors.New("no policy pack is assigned to this agent type")

// ErrAgentPolicyNotPublished is returned when the assignment that applies
// names no published policy pack. It is not "no assignment": a policy is
// meant to be in force and cannot be served.
var ErrAgentPolicyNotPublished = errors.New("the policy pack assigned to this agent type does not exist or has no published version")

// ErrAgentPolicyAssignmentTarget refuses an assignment without a target.
var ErrAgentPolicyAssignmentTarget = errors.New("a policy pack is assigned to an agent type, a project or both")

// BeforeCreate refuses a row that names neither an agent type nor a
// project: it would look like a policy for everything and never apply.
func (a *AgentPolicyAssignment) BeforeCreate(*gorm.DB) error {
	if a.AgentType == "" && a.ProjectID == nil {
		return ErrAgentPolicyAssignmentTarget
	}
	return nil
}

// ResolveAgentPolicy returns the pack assignment that applies to a token of
// agentType in projectID, the most specific first: the agent type's in the
// project, the project's for every agent type, the agent type's
// Studio-wide. An empty agentType is not a sign-in token and never has one,
// not even its project's.
//
// PackVersion and Checksum of the result are read from the pack, so they
// are its current version. When the assignment names no published pack the
// error is ErrAgentPolicyNotPublished, also if a less specific assignment
// is fine: falling back would hide the mistake.
func ResolveAgentPolicy(db *gorm.DB, agentType string, projectID *uint) (*AgentPolicyAssignment, error) {
	if agentType == "" {
		return nil, ErrAgentPolicyAssignmentNotFound
	}
	q := db.Where("agent_type = ? AND project_id IS NULL", agentType)
	if projectID != nil {
		q = db.Where("(agent_type = ? AND project_id IS NULL) OR (agent_type IN (?, '') AND project_id = ?)", agentType, agentType, *projectID).
			Order("CASE WHEN project_id IS NULL THEN 2 WHEN agent_type = '' THEN 1 ELSE 0 END")
	}
	var a AgentPolicyAssignment
	err := q.Take(&a).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrAgentPolicyAssignmentNotFound
	}
	if err != nil {
		return nil, err
	}
	current, err := currentPolicyVersions(db, []string{a.PackID})
	if err != nil {
		return nil, err
	}
	v, ok := current[a.PackID]
	if !ok {
		return nil, fmt.Errorf("%w (assignment %d, pack %q)", ErrAgentPolicyNotPublished, a.ID, a.PackID)
	}
	a.PackVersion, a.Checksum = v.Version, v.Checksum
	return &a, nil
}

// currentPolicyVersions returns the current version, without its content,
// of each of the packs that has one.
func currentPolicyVersions(db *gorm.DB, packIDs []string) (map[string]PolicyPackVersion, error) {
	var rows []PolicyPackVersion
	err := db.Model(&PolicyPackVersion{}).
		Select("policy_pack_versions.pack_id, policy_pack_versions.version, policy_pack_versions.checksum").
		Joins("JOIN policy_packs ON policy_packs.id = policy_pack_versions.pack_id AND policy_packs.current_version = policy_pack_versions.version").
		Where("policy_pack_versions.pack_id IN ?", packIDs).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]PolicyPackVersion, len(rows))
	for _, v := range rows {
		out[v.PackID] = v
	}
	return out, nil
}

// MarkInvalidPolicyAssignments sets Invalid on the rows that name no
// published pack.
func MarkInvalidPolicyAssignments(db *gorm.DB, rows []AgentPolicyAssignment) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, a := range rows {
		ids = append(ids, a.PackID)
	}
	current, err := currentPolicyVersions(db, ids)
	if err != nil {
		return err
	}
	for i := range rows {
		_, ok := current[rows[i].PackID]
		rows[i].Invalid = !ok
	}
	return nil
}

// ensureSignInIndexes creates the partial unique indexes: one sign-in client
// per agent type, and one policy assignment per target: agent type and
// project (agent type "" being the project's own), and agent type
// Studio-wide.
func ensureSignInIndexes(db *gorm.DB) error {
	stmts := []struct{ name, sql string }{
		{"idx_o_auth_clients_agent_type", "CREATE UNIQUE INDEX IF NOT EXISTS idx_o_auth_clients_agent_type ON o_auth_clients (agent_type) WHERE agent_type <> '' AND deleted_at IS NULL"},
		{"idx_agent_policy_assignments_project", "CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_policy_assignments_project ON agent_policy_assignments (agent_type, project_id) WHERE project_id IS NOT NULL"},
		{"idx_agent_policy_assignments_default", "CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_policy_assignments_default ON agent_policy_assignments (agent_type) WHERE project_id IS NULL"},
	}
	for _, s := range stmts {
		if err := db.Exec(s.sql).Error; err != nil {
			return fmt.Errorf("creating %s: %w", s.name, err)
		}
	}
	return nil
}

// BackfillSelfRegistered marks every client without an owner, other than a
// sign-in client, as self-registered: the rule SelfRegistered replaced, and
// the one CreateClientWithAuthMethod applies. Idempotent; it runs on every
// start, so no interrupted migration leaves an ownerless client with the
// device grant.
func BackfillSelfRegistered(db *gorm.DB) error {
	return db.Model(&OAuthClient{}).Unscoped().
		Where("user_id IS NULL AND agent_type = '' AND self_registered = ?", false).
		Update("self_registered", true).Error
}

// EnsureSignInClients seeds the sign-in client of every agent type that has
// none (runs on every start, under the migration lock). It never changes an
// existing one: an admin may have edited it. A row already holding the
// client_id or the agent type, a soft-deleted one included, is left as it
// is (ON CONFLICT DO NOTHING), so the start never fails on it.
func EnsureSignInClients(db *gorm.DB) error {
	for _, t := range SignInAgentTypes {
		var n int64
		if err := db.Model(&OAuthClient{}).Where("agent_type = ?", t).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			continue
		}
		if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(NewSignInClient(t)).Error; err != nil {
			return fmt.Errorf("seeding the %s sign-in client: %w", t, err)
		}
	}
	return nil
}

// NewSignInClient is the seeded sign-in client of agentType: public (no
// secret, auth method none), loopback redirects, the llm scope.
func NewSignInClient(agentType string) *OAuthClient {
	var uris []string
	for _, host := range []string{"127.0.0.1", "localhost"} {
		for _, p := range signInRedirectPaths[agentType] {
			uris = append(uris, "http://"+host+p)
		}
	}
	name := signInClientNames[agentType]
	if name == "" {
		name = agentType
	}
	return &OAuthClient{
		ClientID:                SignInClientID(agentType),
		ClientName:              name,
		RedirectURIs:            strings.Join(uris, ","),
		Scope:                   SignInScope,
		TokenEndpointAuthMethod: "none",
		GrantTypes:              strings.Join(SignInGrantTypes, " "),
		AgentType:               agentType,
		TokenTTLSeconds:         DefaultSignInTokenTTLSeconds,
	}
}

// SignInProject is a project a user can bind a sign-in to.
type SignInProject struct {
	ID         uint   `json:"id"`
	Name       string `json:"name"`
	BudgetCode string `json:"budget_code"`
}

// SignInProjectsOfUser lists the live, active projects the user is an
// active member of, by name. Empty in Community Edition (no projects).
func SignInProjectsOfUser(db *gorm.DB, userID uint) ([]SignInProject, error) {
	var rows []SignInProject
	err := db.Table("project_members").
		Select("projects.id, projects.name, projects.budget_code").
		Joins("JOIN projects ON projects.id = project_members.project_id AND projects.deleted_at IS NULL AND projects.status = ?", ProjectStatusActive).
		Where("project_members.user_id = ? AND project_members.status = ?", userID, ProjectMemberActive).
		Order("projects.name ASC, projects.id ASC").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list sign-in projects of user %d: %w", userID, err)
	}
	return rows, nil
}

// ErrSignInProjectRequired: the user is a member of several projects and
// none is the default, so the approval must name one.
var ErrSignInProjectRequired = errors.New("choose the project this sign-in is for")

// ErrSignInProjectNotMember: the chosen project is not one of the user's.
var ErrSignInProjectNotMember = errors.New("you are not an active member of that project")

// DefaultSignInProject is the project a sign-in through client binds to
// when the user names none: the client's default project if the user is a
// member of it, else the user's only project. Nil with no error when the
// user has no project; ErrSignInProjectRequired when the user must choose.
func DefaultSignInProject(client *OAuthClient, projects []SignInProject) (*uint, error) {
	if client.DefaultProjectID != nil {
		for _, p := range projects {
			if p.ID == *client.DefaultProjectID {
				id := p.ID
				return &id, nil
			}
		}
	}
	switch len(projects) {
	case 0:
		return nil, nil
	case 1:
		id := projects[0].ID
		return &id, nil
	}
	return nil, ErrSignInProjectRequired
}

// ResolveSignInProject is the project a sign-in approval binds to: chosen
// when set (it must be one of the user's projects), else
// DefaultSignInProject.
func ResolveSignInProject(db *gorm.DB, client *OAuthClient, userID uint, chosen *uint) (*uint, error) {
	projects, err := SignInProjectsOfUser(db, userID)
	if err != nil {
		return nil, err
	}
	if chosen != nil {
		for _, p := range projects {
			if p.ID == *chosen {
				id := p.ID
				return &id, nil
			}
		}
		return nil, ErrSignInProjectNotMember
	}
	return DefaultSignInProject(client, projects)
}

// IsSignInProjectMember reports whether userID can still be bound to
// projectID: an active member of the live, active project, as
// SignInProjectsOfUser lists. A refresh of a sign-in token bound to a
// project checks it (znqr.32).
func IsSignInProjectMember(db *gorm.DB, userID, projectID uint) (bool, error) {
	var n int64
	err := db.Table("project_members").
		Joins("JOIN projects ON projects.id = project_members.project_id AND projects.deleted_at IS NULL AND projects.status = ?", ProjectStatusActive).
		Where("project_members.user_id = ? AND project_members.project_id = ? AND project_members.status = ?", userID, projectID, ProjectMemberActive).
		Count(&n).Error
	if err != nil {
		return false, fmt.Errorf("check project %d membership of user %d: %w", projectID, userID, err)
	}
	return n > 0, nil
}

// SignInAppRefusal says why a sign-in token (a token with a SignInBinding,
// znqr.32) may not be used as app, or "" (TAS-84 znqr.171, R13). The App
// is fixed when the token is issued: a token bound to a project is valid
// only for its user's own member App in that project (not an agent's
// App, managed by the project, in exactly that project), and a token bound
// to none only for a standalone App of its user, never a member App nor an
// agent App (zcgh). It is self-contained: the App's ownership is checked
// here, for both. The hub's ValidateAccessToken and snapshot and every
// gateway's credential validator apply it. An edge does not sync App
// kinds: an agent member App is always its project's (OwnerType project),
// which an edge sees as no owner, so OwnedBy refuses it there, and the
// edge's agent registry says which Apps are agents' (proxy
// AuthHooks.AgentApp, refused with SignInAgentAppRefusal). Any other token
// gets "".
func SignInAppRefusal(token *AccessToken, app *App) string {
	if token == nil || !token.SignInBinding.IsSet() {
		return ""
	}
	if app == nil {
		return "the sign-in token has no app"
	}
	if !app.OwnedBy(token.UserID) {
		return "the sign-in token's app is not owned by its user"
	}
	if p := token.ProjectID; p != nil {
		if app.IsAgent() || !app.ManagedByProject || app.ProjectID == nil || *app.ProjectID != *p {
			return "the sign-in token's app is not its user's member app in the token's project"
		}
		return ""
	}
	if app.ManagedByProject {
		return "a sign-in token bound to no project may not use a project member app"
	}
	if app.IsAgent() {
		return SignInAgentAppRefusal
	}
	return ""
}

// SignInAgentAppRefusal is SignInAppRefusal's reason for an agent's App
// (zcgh), also given by a gateway that learns it from its agent registry.
const SignInAgentAppRefusal = "a sign-in token may not use an agent's app"

// ErrSignInProjectApp: the sign-in is bound to a project, but the user has
// no member App there to bind it to.
var ErrSignInProjectApp = errors.New("your App in this project is not available; ask the project's administrator")

// ErrSignInAppNotProjects: the approval named an App other than the
// user's member App in the sign-in's project. The App is not chosen when a
// project is bound (znqr.171).
var ErrSignInAppNotProjects = errors.New("this sign-in is bound to a project: it uses your App in that project, so choose no App")

// ErrSignInAppRequired: a sign-in bound to no project needs an App.
var ErrSignInAppRequired = errors.New("choose the App this sign-in is for")

// ErrSignInMemberApp: a sign-in bound to no project named a project member
// App.
var ErrSignInMemberApp = errors.New("a project App can only be used by a sign-in bound to its project")

// ErrSignInAgentApp: a sign-in bound to no project named an agent's App
// (zcgh). A sign-in is a user's, not an agent's.
var ErrSignInAgentApp = errors.New("an agent's App cannot be used for a sign-in; choose one of your own Apps")

// ApprovalOffersApp reports whether an approval page (consent or device)
// offers app: an active App with an active key and, for a coding agent's
// sign-in, not an agent's (zcgh; SignInApp refuses one).
func ApprovalOffersApp(app *App, signIn bool) bool {
	return app.IsActive && app.Credential.Active && !(signIn && app.IsAgent())
}

// SignInApp is the App a sign-in through a sign-in client binds to, given
// the project it resolved to (ResolveSignInProject) and the App the
// approval named (0 for none) (TAS-84 znqr.171, R13). With a project, it
// is the user's active member App there: a different App named is
// ErrSignInAppNotProjects. Without one, it is the App named, which must
// not be a member App nor an agent's App. The caller still checks the App is the user's,
// active, with an active key; the gateways check the same binding
// (SignInAppRefusal).
func SignInApp(db *gorm.DB, userID uint, projectID *uint, requested uint) (uint, error) {
	if projectID == nil {
		if requested == 0 {
			return 0, ErrSignInAppRequired
		}
		var app App
		if err := db.Select("id", "managed_by_project", "kind").Take(&app, requested).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return requested, nil // the caller's App check answers it
			}
			return 0, fmt.Errorf("load app %d: %w", requested, err)
		}
		if app.ManagedByProject {
			return 0, ErrSignInMemberApp
		}
		if app.IsAgent() {
			return 0, ErrSignInAgentApp
		}
		return requested, nil
	}
	var m ProjectMember
	err := db.Where("kind = ? AND user_id = ? AND project_id = ? AND status = ? AND app_id IS NOT NULL", ProjectMemberKindUser, userID, *projectID, ProjectMemberActive).
		Take(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, ErrSignInProjectApp
	}
	if err != nil {
		return 0, fmt.Errorf("find the member app of user %d in project %d: %w", userID, *projectID, err)
	}
	if requested != 0 && requested != *m.AppID {
		return 0, ErrSignInAppNotProjects
	}
	return *m.AppID, nil
}
