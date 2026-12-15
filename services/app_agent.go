package services

import (
	"fmt"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// AgentSpec makes a new App an agent App (D1 option D) or, on an update,
// changes an agent App's fields (nil keeps the stored value).
type AgentSpec struct {
	// AgentType is a free-form label of the kind of agent ("coding",
	// "support"); agent types as policy objects come later.
	AgentType *string
	// MinAssurance is the least identity assurance a call as the agent
	// must carry ("" = none).
	MinAssurance *string
	// OwnedByProject makes the agent's project (WithAppProject) its owner
	// instead of its user. Create only.
	OwnedByProject bool
}

// WithAgent creates an agent App, or updates an agent App's fields. On an
// App that is not an agent, an update with it is ErrNotAnAgent.
func WithAgent(spec AgentSpec) AppOption {
	return func(o *appOptions) { o.agent = &spec }
}

// ErrNotAnAgent is returned for an agent operation on an App that is not an
// agent.
var ErrNotAnAgent = fmt.Errorf("%w: the App is not an agent", models.ErrInvalidAppKind)

// applyNewAgent sets a new App's kind and agent fields from the options.
func applyNewAgent(app *models.App, o appOptions) error {
	if o.agent == nil {
		return nil
	}
	if app.ManagedByProject {
		// An agent member's App (asMemberApp): owned by its project.
		if !o.agent.OwnedByProject {
			return fmt.Errorf("%w: an agent member App is owned by its project", models.ErrInvalidAppKind)
		}
	}
	app.Kind = models.AppKindAgent
	app.AgentStatus = models.AgentStatusActive
	if o.agent.AgentType != nil {
		app.AgentType = *o.agent.AgentType
	}
	if o.agent.MinAssurance != nil {
		app.MinAssurance = *o.agent.MinAssurance
	}
	if o.agent.OwnedByProject {
		app.OwnerType = models.AppOwnerProject
	}
	return nil
}

// applyAgentUpdate changes an existing agent App's fields from the options.
func applyAgentUpdate(app *models.App, o appOptions) error {
	if o.agent == nil {
		return nil
	}
	if !app.IsAgent() {
		return ErrNotAnAgent
	}
	if o.agent.OwnedByProject {
		return fmt.Errorf("%w: an agent's owner is set when it is created", models.ErrInvalidAppKind)
	}
	if o.agent.AgentType != nil {
		app.AgentType = *o.agent.AgentType
	}
	if o.agent.MinAssurance != nil {
		if err := models.ValidateMinAssurance(*o.agent.MinAssurance); err != nil {
			return err
		}
		app.MinAssurance = *o.agent.MinAssurance
	}
	return nil
}

// errAgentMemberStatus refuses an agent member's status change outside its
// project: the membership sets it.
var errAgentMemberStatus = projects.ErrManagedByProject.WithMessage(
	"this agent is a project member, so its status follows the membership: suspend, reactivate or remove the member instead")

// SetAgentStatus suspends, reactivates or revokes an agent App
// (models.SetAgentStatus) and emits system.app.updated. An agent member's
// App is refused (errAgentMemberStatus).
func (s *Service) SetAgentStatus(appID uint, status string, userID uint) (*models.App, error) {
	var stored models.App
	if err := s.DB.Select("id", "managed_by_project").First(&stored, appID).Error; err != nil {
		return nil, err
	}
	if stored.ManagedByProject {
		return nil, errAgentMemberStatus
	}
	if err := models.SetAgentStatus(s.DB, appID, status); err != nil {
		return nil, err
	}
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, app.ID, userID)
	}
	return app, nil
}

// BindingEditionError refuses an Enterprise binding kind in the Community
// Edition.
type BindingEditionError struct{ Kind string }

func (e *BindingEditionError) Error() string {
	return fmt.Sprintf("%s identity bindings are an Enterprise Edition feature (token, SPIFFE and CIMD bindings need it; key and OAuth client bindings do not) - visit https://tyk.io/ai-studio/pricing for more information", e.Kind)
}

// Status is the HTTP status of the refusal.
func (e *BindingEditionError) Status() int { return http.StatusPaymentRequired }

// EnterpriseBindingsAvailable reports whether Enterprise binding kinds may
// be created: package tokenauth sets it to its IsEnterpriseAvailable (it
// imports this package, so not the other way round).
var EnterpriseBindingsAvailable = func() bool { return false }

// ListAppBindings returns an App's identity bindings.
func (s *Service) ListAppBindings(appID uint) ([]models.AppTokenBinding, error) {
	if _, err := s.GetAppByID(appID); err != nil {
		return nil, err
	}
	return models.ListAppBindings(s.DB, appID)
}

// CreateAppBinding adds an identity binding to an App. A key binding names
// the App's own credential; an oauth_client binding a client of Studio's
// OAuth server; a token binding an existing issuer. Token, SPIFFE and CIMD
// kinds need the Enterprise Edition (BindingEditionError).
func (s *Service) CreateAppBinding(appID uint, b models.AppTokenBinding, userID uint) (*models.AppTokenBinding, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	b.ID, b.AppID = 0, app.ID
	b.ApprovalStatus, b.AutoProvisioned = models.TokenBindingApproved, false
	b.ProvisionedPermissions, b.ProvisionedTemplateIDs = nil, nil
	if err := models.NormalizeAppBinding(&b); err != nil {
		return nil, err
	}
	if b.Kind == models.AppBindingTokenClient {
		// The App's token client has its own route, which runs the
		// enterprise checks (tenant, conflicts, approval).
		return nil, fmt.Errorf("%w: set an App's token client with PUT /apps/{id}/token-binding", models.ErrInvalidBinding)
	}
	if models.AppBindingEnterprise(b.Kind) && !EnterpriseBindingsAvailable() {
		return nil, &BindingEditionError{Kind: b.Kind}
	}
	switch b.Kind {
	case models.AppBindingKey:
		if b.ClientID != fmt.Sprint(app.CredentialID) || app.CredentialID == 0 {
			return nil, fmt.Errorf("%w: a key binding names the App's own credential (%d)", models.ErrInvalidBinding, app.CredentialID)
		}
	case models.AppBindingOAuthClient:
		var n int64
		if err := s.DB.Model(&models.OAuthClient{}).Where("client_id = ?", b.ClientID).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, fmt.Errorf("%w: no OAuth client %q", models.ErrInvalidBinding, b.ClientID)
		}
	case models.AppBindingTokenClient, models.AppBindingTokenSubject, models.AppBindingEntraAgent:
		var n int64
		if err := s.DB.Model(&models.TokenIssuer{}).Where("id = ?", b.IssuerID).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, fmt.Errorf("%w: no token issuer %d", models.ErrInvalidBinding, b.IssuerID)
		}
	}
	if err := models.CreateAppBinding(s.DB, &b); err != nil {
		return nil, err
	}
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, app.ID, userID)
	}
	return &b, nil
}

// DeleteAppBinding removes one identity binding of an App.
func (s *Service) DeleteAppBinding(appID, bindingID, userID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if err := models.DeleteAppBinding(s.DB, appID, bindingID); err != nil {
		return err
	}
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, app.ID, userID)
	}
	return nil
}
