package models

import (
	"errors"
	"fmt"
	"maps"
	"slices"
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

// SignInPathPrefix is the path prefix of the sign-in clients. Studio serves
// {prefix}/{slug}/oauth/* and the metadata, a Microgateway
// {prefix}/{slug}/v1/*.
const SignInPathPrefix = "/x"

// The agent types that have a sign-in client. The id is the contract id
// (Sources.AgentType, policy packs); the slug is its path segment under /x/.
const (
	AgentTypeClaudeCode = "claude_code"
	AgentTypeCodex      = "codex"
	AgentTypeOpenCode   = "opencode"
	// AgentTypeGrokBuild is Grok Build, its desktop app and its terminal
	// command grok. The sign-in is tyk-ai's, not Grok Build's own.
	AgentTypeGrokBuild = "grok_build"
	// AgentTypeCopilot is GitHub Copilot, its terminal command and VS Code.
	// The sign-in is tyk-ai's, as it is for Gemini CLI.
	AgentTypeCopilot   = "copilot"
	AgentTypeGeminiCLI = "gemini_cli"
	AgentTypeGeneric   = "generic"
)

// SignInAgentTypes lists the agent types Studio seeds a sign-in client for.
var SignInAgentTypes = []string{AgentTypeClaudeCode, AgentTypeCodex, AgentTypeOpenCode, AgentTypeGrokBuild, AgentTypeCopilot, AgentTypeGeminiCLI, AgentTypeGeneric}

// DefaultSignInTokenTTLSeconds is the access token lifetime of a sign-in
// client that sets none. An agent refreshes it; Claude Code wants at least an
// hour.
const DefaultSignInTokenTTLSeconds = 3600

// signInRedirectPaths are the loopback callback paths each agent's own login
// uses. The port is free (RFC 8252 section 7.3, oauthredirect.LoopbackMatch);
// an admin can change the list per client. Codex's is that of its gateway
// login; /auth/callback is its ChatGPT login's, which does not talk to Studio.
var signInRedirectPaths = map[string][]string{
	AgentTypeClaudeCode: {"/callback"},
	AgentTypeCodex:      {"/callback"},
	AgentTypeOpenCode:   {"/callback", "/mcp/oauth/callback"},
	AgentTypeGrokBuild:  {"/callback"},
	AgentTypeCopilot:    {"/callback"},
	AgentTypeGeminiCLI:  {"/callback"},
	AgentTypeGeneric:    {"/callback"},
}

// signInRedirectPathsBefore are the paths earlier builds seeded, by agent
// type, that its login does not use (updateSignInRedirects).
var signInRedirectPathsBefore = map[string][]string{
	AgentTypeCodex: {"/auth/callback"},
}

// signInClientNames are the names the consent and device pages show.
var signInClientNames = map[string]string{
	AgentTypeClaudeCode: "Claude Code",
	AgentTypeCodex:      "Codex",
	AgentTypeOpenCode:   "OpenCode",
	AgentTypeGrokBuild:  "Grok Build",
	AgentTypeCopilot:    "GitHub Copilot",
	AgentTypeGeminiCLI:  "Gemini CLI",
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
	// PolicyChecksum is that version's PolicyPackVersion.Checksum. It is not
	// stored with the token: the hub adds it for edges (PolicyChecksums), and
	// only a Microgateway sets it here.
	PolicyChecksum string `json:"-" gorm:"-"`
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
	PackID      string    `json:"pack_id" gorm:"type:varchar(255);not null;index"`
	PackVersion string    `json:"pack_version" gorm:"type:varchar(64);not null"`
	Checksum    string    `json:"checksum" gorm:"type:varchar(128);not null;default:''"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Invalid is set in lists when PackID names no published pack
	// (SetCurrentPolicyVersions). Not stored.
	Invalid bool `json:"invalid,omitempty" gorm:"-"`
	// GroupID and Priority are set for a team's assignment, which is a row of
	// another table (AgentPolicyGroupAssignment): ID is that row's. Not stored.
	GroupID  *uint `json:"group_id,omitempty" gorm:"-"`
	Priority int   `json:"priority,omitempty" gorm:"-"`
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
// userID for agentType in projectID, the most specific first: the agent type's
// in the project, the project's for every agent type, the agent type's for one
// of the user's teams (the lowest priority), the agent type's Studio-wide.
// userID 0 is nobody, who is in no team. An empty agentType is not a sign-in
// token and never has one, not even its project's.
//
// PackVersion and Checksum of the result are read from the pack, so they
// are its current version. When the assignment names no published pack the
// error is ErrAgentPolicyNotPublished, also if a less specific assignment
// is fine: falling back would hide the mistake.
func ResolveAgentPolicy(db *gorm.DB, agentType string, projectID *uint, userID uint) (*AgentPolicyAssignment, error) {
	if agentType == "" {
		return nil, ErrAgentPolicyAssignmentNotFound
	}
	q := db.Where("agent_type = ? AND project_id IS NULL", agentType)
	if projectID != nil {
		q = db.Where("(agent_type = ? AND project_id IS NULL) OR (agent_type IN (?, '') AND project_id = ?)", agentType, agentType, *projectID)
	}
	var rows []AgentPolicyAssignment
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	a := applicablePolicy(rows, agentType, projectID, nil)
	// A project's assignment applies before a team's. The key of user_groups
	// starts with group_id: the lookup goes from the few teams with a policy to
	// the user.
	if userID != 0 && (a == nil || a.ProjectID == nil) {
		ofUser, err := TeamPolicyAssignments(db.Where("agent_type = ?", agentType).Where(
			"EXISTS (SELECT 1 FROM user_groups WHERE user_groups.group_id = agent_policy_group_assignments.group_id AND user_groups.user_id = ?)", userID))
		if err != nil {
			return nil, err
		}
		teams := map[uint]bool{}
		for _, r := range ofUser {
			teams[*r.GroupID] = true
		}
		a = applicablePolicy(append(rows, ofUser...), agentType, projectID, teams)
	}
	if a == nil {
		return nil, ErrAgentPolicyAssignmentNotFound
	}
	one := []AgentPolicyAssignment{*a}
	if err := SetCurrentPolicyVersions(db, one); err != nil {
		return nil, err
	}
	if one[0].Invalid {
		return nil, fmt.Errorf("%w (assignment %d, pack %q)", ErrAgentPolicyNotPublished, a.ID, a.PackID)
	}
	return &one[0], nil
}

// TeamPolicyAssignments returns the teams' assignments that db selects, by
// agent type and priority. Their PackVersion is not set: see
// SetCurrentPolicyVersions.
func TeamPolicyAssignments(db *gorm.DB) ([]AgentPolicyAssignment, error) {
	var rows []AgentPolicyGroupAssignment
	if err := db.Order("agent_type, priority").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]AgentPolicyAssignment, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Assignment())
	}
	return out, nil
}

// applicablePolicy picks the row that applies to agentType in projectID
// (nil: outside any project) for a member of teams, nil if none does. This is
// the one place that knows the order.
func applicablePolicy(rows []AgentPolicyAssignment, agentType string, projectID *uint, teams map[uint]bool) *AgentPolicyAssignment {
	var best *AgentPolicyAssignment
	bestRank := 0
	for i := range rows {
		r := &rows[i]
		inProject := r.ProjectID != nil && projectID != nil && *r.ProjectID == *projectID
		rank := 0
		switch {
		case r.GroupID != nil:
			if r.AgentType == agentType && teams[*r.GroupID] {
				rank = 2
			}
		case r.AgentType == agentType && inProject:
			rank = 4
		case r.AgentType == "" && inProject:
			rank = 3
		case r.AgentType == agentType && r.ProjectID == nil:
			rank = 1
		}
		if rank > bestRank || rank == 2 && bestRank == 2 && r.Priority < best.Priority {
			best, bestRank = r, rank
		}
	}
	return best
}

// EffectiveAgentPolicy is the assignment in force for an agent type in one
// project. The assignment's own AgentType, ProjectID and GroupID say where it
// comes from.
type EffectiveAgentPolicy struct {
	// ProjectID nil is every project without an entry of its own. There, a
	// team's assignment applies to its members, and the first one that does
	// counts.
	ProjectID  *uint                 `json:"project_id,omitempty"`
	Assignment AgentPolicyAssignment `json:"assignment"`
}

// EffectiveAgentPolicies lists what applies to agentType, by the same order
// as ResolveAgentPolicy: first for projects in general, if anything does, the
// teams' by priority and then everyone else's, and then for each project with an
// assignment of its own. rows are the assignments of agentType and of the
// projects; others are ignored.
func EffectiveAgentPolicies(rows []AgentPolicyAssignment, agentType string) []EffectiveAgentPolicy {
	out := []EffectiveAgentPolicy{}
	if agentType == "" {
		return out
	}
	for _, r := range rows {
		if r.GroupID != nil && r.AgentType == agentType {
			out = append(out, EffectiveAgentPolicy{Assignment: r})
		}
	}
	slices.SortFunc(out, func(a, b EffectiveAgentPolicy) int { return a.Assignment.Priority - b.Assignment.Priority })
	if a := applicablePolicy(rows, agentType, nil, nil); a != nil {
		out = append(out, EffectiveAgentPolicy{Assignment: *a})
	}
	projects := map[uint]bool{}
	for _, r := range rows {
		if r.ProjectID != nil && (r.AgentType == agentType || r.AgentType == "") {
			projects[*r.ProjectID] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(projects)) {
		out = append(out, EffectiveAgentPolicy{ProjectID: &id, Assignment: *applicablePolicy(rows, agentType, &id, nil)})
	}
	return out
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

// SetCurrentPolicyVersions sets PackVersion and Checksum of the rows to the
// current version of their pack, or Invalid when it has none.
func SetCurrentPolicyVersions(db *gorm.DB, rows []AgentPolicyAssignment) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]string, 0, len(rows))
	for _, a := range rows {
		ids = append(ids, a.PackID)
	}
	slices.Sort(ids)
	current, err := currentPolicyVersions(db, slices.Compact(ids))
	if err != nil {
		return err
	}
	for i := range rows {
		v, ok := current[rows[i].PackID]
		rows[i].Invalid = !ok
		if ok {
			rows[i].PackVersion, rows[i].Checksum = v.Version, v.Checksum
		}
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
// none (runs on every start, under the migration lock). It does not change an
// existing one, which an admin may have edited, except for redirect URIs that
// are exactly an earlier build's default (updateSignInRedirects). A row already holding the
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
	return updateSignInRedirects(db)
}

// updateSignInRedirects gives the sign-in clients whose redirect URIs are
// exactly what an earlier build seeded today's. Any other list is an admin's
// and stays. One conditional update per agent type, so it is idempotent and
// replicas starting together do not disturb each other.
func updateSignInRedirects(db *gorm.DB) error {
	for t, paths := range signInRedirectPathsBefore {
		if err := db.Model(&OAuthClient{}).
			Where("agent_type = ? AND redirect_uris = ?", t, loopbackRedirects(paths)).
			Update("redirect_uris", loopbackRedirects(signInRedirectPaths[t])).Error; err != nil {
			return fmt.Errorf("updating the %s sign-in client's redirect URIs: %w", t, err)
		}
	}
	return nil
}

// loopbackRedirects is paths on both loopback hosts, as RedirectURIs holds
// them.
func loopbackRedirects(paths []string) string {
	var uris []string
	for _, host := range []string{"127.0.0.1", "localhost"} {
		for _, p := range paths {
			uris = append(uris, "http://"+host+p)
		}
	}
	return strings.Join(uris, ",")
}

// NewSignInClient is the seeded sign-in client of agentType: public (no
// secret, auth method none), loopback redirects, the llm scope.
func NewSignInClient(agentType string) *OAuthClient {
	name := signInClientNames[agentType]
	if name == "" {
		name = agentType
	}
	return &OAuthClient{
		ClientID:                SignInClientID(agentType),
		ClientName:              name,
		RedirectURIs:            loopbackRedirects(signInRedirectPaths[agentType]),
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
