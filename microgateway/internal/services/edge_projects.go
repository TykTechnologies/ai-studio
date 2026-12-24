package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
)

// installedProjectSettings is the projects settings of the snapshot last
// applied (nil: both off).
var installedProjectSettings atomic.Pointer[pb.ProjectSettingsConfig]

// installProjectSettings holds a snapshot's projects settings.
func installProjectSettings(s *pb.ProjectSettingsConfig) {
	installedProjectSettings.Store(s)
}

// EdgeProjects is the projects request path on a Microgateway (TAS-78/79,
// DESIGN sections 7 and 9): the rules the hub applies, over what the edge
// holds. Apps carry their project (id, budget code, archived) in sync; a
// personal key carries its user and default project in the credential
// sync. A user's member App in a project is the user's App with that
// project; its membership is active while the App's own key is. Everything
// off the request path is the Community Edition stub.
type EdgeProjects struct {
	projects.Service
	db *gorm.DB
	// app loads an App as the gateway uses it (grants included).
	app func(id uint) (*models.App, error)
}

// NewEdgeProjects is the projects request path over the edge's database.
func NewEdgeProjects(db *gorm.DB, app func(id uint) (*models.App, error)) *EdgeProjects {
	return &EdgeProjects{Service: projects.NewCommunityService(), db: db, app: app}
}

func (e *EdgeProjects) Enabled() bool { return true }

func (e *EdgeProjects) RequireProject() bool {
	s := installedProjectSettings.Load()
	return s != nil && s.RequireProject
}

func (e *EdgeProjects) PersonalKeysEnabled() bool {
	s := installedProjectSettings.Load()
	return s != nil && s.PersonalKeysEnabled
}

// ProjectForApp is the App's project as synced.
func (e *EdgeProjects) ProjectForApp(appID uint) (projects.AppProject, bool) {
	var a database.App
	if err := e.db.Unscoped().Select("id", "project_id", "project_code", "project_archived", "expected_agent_types", "agent_type_mismatch_action").
		Where("id = ?", appID).Limit(1).Find(&a).Error; err != nil || a.ProjectID == 0 {
		return projects.AppProject{}, false
	}
	return projects.AppProject{ProjectID: a.ProjectID, BudgetCode: a.ProjectCode, Archived: a.ProjectArchived, AgentTypes: agentTypeRule(&a)}, true
}

// agentTypeRule is the project's rule for agent types as synced with the App.
func agentTypeRule(a *database.App) projects.AgentTypeRule {
	rule := projects.AgentTypeRule{Action: a.AgentTypeMismatchAction}
	if len(a.ExpectedAgentTypes) > 0 {
		if err := json.Unmarshal(a.ExpectedAgentTypes, &rule.Expected); err != nil {
			log.Warn().Err(err).Uint("app_id", a.ID).Msg("The stored list of expected agent types of the App's project cannot be read")
		}
	}
	return rule
}

// ResolveRequest applies the hub's rules (enterprise projects service) to
// a request on this edge.
func (e *EdgeProjects) ResolveRequest(ctx context.Context, cred *models.Credential, app *models.App, code string) (*projects.Resolution, error) {
	if cred != nil && cred.Kind == models.CredentialKindPersonal {
		return e.resolvePersonal(ctx, cred, code)
	}
	if app == nil || app.ProjectID == nil || *app.ProjectID == 0 {
		if code != "" {
			return nil, projects.ErrProjectNotApplicable.WithMessage(fmt.Sprintf(
				"this App is not charged to a project, so X-Tyk-Project %s cannot be used with it", quoteCode(code)))
		}
		return nil, nil
	}
	p, ok := e.ProjectForApp(app.ID)
	if !ok {
		return nil, fmt.Errorf("project of App %d is not on this gateway", app.ID)
	}
	// A member App of an archived project is refused, as on the hub: the
	// hub switches its key off, and this fails closed should that not have
	// reached the edge. Other Apps pinned to the project keep working.
	if p.Archived && e.memberApp(app.ID) {
		return nil, projects.ErrProjectArchived.WithMessage(fmt.Sprintf("project %q is archived", p.BudgetCode))
	}
	if code != "" && models.BudgetCodeKey(code) != models.BudgetCodeKey(p.BudgetCode) {
		return nil, projects.ErrProjectMismatch.WithMessage(fmt.Sprintf(
			"this App is charged to project %q, not %s", p.BudgetCode, quoteCode(code)))
	}
	return &projects.Resolution{ProjectID: p.ProjectID, BudgetCode: p.BudgetCode, App: app, AgentTypes: p.AgentTypes}, nil
}

// memberApp reports whether the synced App is a project's member App. A
// failed read counts as one, so the archived refusal fails closed.
func (e *EdgeProjects) memberApp(appID uint) bool {
	var managed []bool
	if err := e.db.Unscoped().Model(&database.App{}).Where("id = ?", appID).
		Limit(1).Pluck("managed_by_project", &managed).Error; err != nil {
		return true
	}
	return len(managed) == 1 && managed[0]
}

// resolvePersonal is the hub's resolvePersonal over the edge's database: the
// user's member App in the project the code names, or in the default
// project. Only member Apps (managed_by_project) serve personal keys: an
// ordinary App the user owns that is pinned to the project does not, so a
// non-member or a suspended member is refused here as on the hub.
func (e *EdgeProjects) resolvePersonal(ctx context.Context, cred *models.Credential, code string) (*projects.Resolution, error) {
	if cred.UserID == nil || *cred.UserID == 0 {
		return nil, projects.ErrProjectNotAllowed
	}
	if !e.PersonalKeysEnabled() {
		return nil, projects.ErrProjectNotAllowed.WithMessage("personal keys are turned off")
	}
	userID := *cred.UserID
	var def uint
	if code == "" {
		// The default project the hub sent with this key.
		var key database.SyncedCredential
		if err := e.db.WithContext(ctx).Where("credential_id = ? AND kind = ? AND user_id = ? AND deleted = ?", cred.ID, models.CredentialKindPersonal, userID, false).
			Limit(1).Find(&key).Error; err != nil {
			return nil, err
		}
		def = key.DefaultProjectID
	}
	a, err := resolveMemberApp(ctx, e.db, userID, def, code, "this personal key has no default project")
	if err != nil {
		return nil, err
	}
	app, err := e.app(a.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, memberNotAllowed(a.ProjectCode)
		}
		return nil, err
	}
	return &projects.Resolution{ProjectID: a.ProjectID, BudgetCode: a.ProjectCode, App: app, AgentTypes: agentTypeRule(a)}, nil
}

func memberNotAllowed(code string) error {
	return projects.ErrProjectNotAllowed.WithMessage(fmt.Sprintf("you are not an active member of project %s", quoteCode(code)))
}

// resolveMemberApp is the user's active member App (a synced App row) in
// the project the code names, or with no code in defaultProjectID: the
// rules of a personal key (DESIGN section 7), which a token that acts as
// its user follows too (TAS-84 znqr.27). noDefault starts the refusal
// when there is no default project to use. A refusal is a
// *projects.Error; anything else is an error reading the database.
func resolveMemberApp(ctx context.Context, db *gorm.DB, userID, defaultProjectID uint, code, noDefault string) (*database.App, error) {
	db = db.WithContext(ctx)
	noDefaultErr := projects.ErrProjectRequired.WithMessage(noDefault + ": send X-Tyk-Project with a budget code")
	q := db.Where("user_id = ? AND project_id <> 0 AND managed_by_project = ?", userID, true)
	if code == "" {
		if defaultProjectID == 0 {
			return nil, noDefaultErr
		}
		q = q.Where("project_id = ?", defaultProjectID)
	} else {
		q = q.Where("LOWER(project_code) = ?", models.BudgetCodeKey(code))
	}
	var found []database.App
	if err := q.Order("id").Limit(1).Find(&found).Error; err != nil {
		return nil, err
	}
	if len(found) == 0 {
		if code == "" {
			return nil, noDefaultErr
		}
		return nil, memberNotAllowed(code)
	}
	a := found[0]
	if a.ProjectArchived {
		return nil, projects.ErrProjectArchived.WithMessage(fmt.Sprintf("project %q is archived", a.ProjectCode))
	}
	// The membership is active while the member App's own key is.
	var live int64
	if err := db.Model(&database.SyncedCredential{}).
		Where("app_id = ? AND active = ? AND deleted = ?", a.ID, true, false).Count(&live).Error; err != nil {
		return nil, err
	}
	if live == 0 {
		return nil, projects.ErrMembershipSuspended.WithMessage(fmt.Sprintf("your membership of project %q is suspended", a.ProjectCode))
	}
	return &a, nil
}

// quoteCode quotes a client's X-Tyk-Project value for a refusal message,
// cut to the longest budget code.
func quoteCode(code string) string {
	const max = 64
	if r := []rune(code); len(r) > max {
		code = string(r[:max]) + "..."
	}
	return fmt.Sprintf("%q", code)
}
