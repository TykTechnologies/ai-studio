package services

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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
// (models.SetAgentStatus) and emits system.app.updated. It is enforced
// through the App's key: suspend and revoke switch an active key off
// (suspended_reason agent_suspended), and reactivate switches it back on
// only when that is why it is off, so a key an admin switched off stays
// off. The token client leaves the edges' binding table with the status
// (liveTokenBindings). An agent member's App is refused
// (errAgentMemberStatus): the membership sets its status.
//
// This is the administrators' route: a suspension here holds the agent
// (AgentAdminHoldFlag), even one its owner already suspended, until it is
// reactivated here.
func (s *Service) SetAgentStatus(appID uint, status string, userID uint) (*models.App, error) {
	return s.setAgentStatus(appID, status, userID, true)
}

// SetOwnAgentStatus is SetAgentStatus for the agent's owner or its
// project's Lead (the portal; the caller checks which): it never places or
// clears an administrator's hold, and refuses to resume an agent under one
// (ErrAgentAdminHold).
func (s *Service) SetOwnAgentStatus(appID uint, status string, userID uint) (*models.App, error) {
	return s.setAgentStatus(appID, status, userID, false)
}

// AgentAdminHoldFlag is the governance flag of an agent an administrator
// suspended: only an administrator resumes it. App edits cannot write
// governance flags, and plugins are refused this one.
const (
	AgentAdminHoldFlag   = "agent_suspended_by_admin"
	agentAdminHoldValue  = "true"
	agentAdminHoldSetter = "admin"
)

// ErrAgentAdminHold refuses an owner's resume of an agent an administrator
// suspended.
var ErrAgentAdminHold = errors.New("an administrator suspended this agent, so only an administrator can resume it")

// AgentUnderAdminHold reports whether an administrator suspended the agent.
func AgentUnderAdminHold(app *models.App) bool {
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	_, held := flags[AgentAdminHoldFlag]
	return held && app.AgentStatus == models.AgentStatusSuspended
}

// writeAgentStatus writes the status and the administrator's hold in one
// transaction with the App's row locked, so an owner's resume and an
// administrator's suspension are ordered: whichever is second sees the
// first.
func (s *Service) writeAgentStatus(appID uint, status string, admin bool) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		app, err := lockApp(tx, appID)
		if err != nil {
			return err
		}
		if !admin && status == models.AgentStatusActive && AgentUnderAdminHold(app) {
			return ErrAgentAdminHold
		}
		if err := models.SetAgentStatus(tx, appID, status); err != nil {
			return err
		}
		if !admin || status == models.AgentStatusRevoked {
			return nil
		}
		flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
		if _, held := flags[AgentAdminHoldFlag]; held == (status == models.AgentStatusSuspended) {
			return nil
		}
		if status == models.AgentStatusSuspended {
			if flags == nil {
				flags = map[string]interface{}{}
			}
			flags[AgentAdminHoldFlag] = AppGovernanceFlag{Value: agentAdminHoldValue, Reason: "Suspended by an administrator; only an administrator can resume it", SetBy: agentAdminHoldSetter, At: time.Now().UTC()}
		} else {
			delete(flags, AgentAdminHoldFlag)
		}
		if app.Metadata == nil {
			app.Metadata = map[string]interface{}{}
		}
		if len(flags) == 0 {
			delete(app.Metadata, AppGovernanceFlagsKey)
		} else {
			app.Metadata[AppGovernanceFlagsKey] = flags
		}
		return tx.Model(app).Select("metadata").Updates(app).Error
	})
}

func (s *Service) setAgentStatus(appID uint, status string, userID uint, admin bool) (*models.App, error) {
	var stored models.App
	if err := s.DB.Select("id", "managed_by_project").First(&stored, appID).Error; err != nil {
		return nil, err
	}
	if stored.ManagedByProject {
		return nil, errAgentMemberStatus
	}
	// The status goes first (fail closed: if the key switch fails, the
	// token client is already refused).
	if err := s.writeAgentStatus(appID, status, admin); err != nil {
		return nil, err
	}
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	cred := app.Credential
	switched := false
	switch {
	case app.CredentialID == 0 || cred.ID == 0:
	case status != models.AgentStatusActive && cred.Active:
		if err := s.suspendAppCredential(app, models.CredentialSuspendedAgent, false); err != nil {
			return nil, err
		}
		switched = true
	case status == models.AgentStatusActive && !cred.Active && cred.SuspendedReason == models.CredentialSuspendedAgent:
		if err := s.resumeAppCredential(app, false); err != nil {
			return nil, err
		}
		switched = true
		// Suspended again meanwhile: that change found the key still off,
		// so it is switched off here.
		var now models.App
		if err := s.DB.Select("id", "agent_status").First(&now, appID).Error; err != nil {
			return nil, err
		}
		if now.AgentStatus != models.AgentStatusActive {
			if err := s.suspendAppCredential(app, models.CredentialSuspendedAgent, false); err != nil {
				return nil, err
			}
			app.AgentStatus = now.AgentStatus
		}
	}
	if switched {
		// The event carries the key's new state.
		if err := s.DB.First(&app.Credential, app.CredentialID).Error; err != nil {
			return nil, err
		}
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
	if err := s.DB.Select("id").First(&models.App{}, appID).Error; err != nil {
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
		// A binding resolves the client to one App only, so binding a
		// client takes it: only its owner or an admin may.
		var client models.OAuthClient
		err := s.DB.Select("id", "user_id").Where("client_id = ?", b.ClientID).First(&client).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w: no OAuth client %q", models.ErrInvalidBinding, b.ClientID)
		}
		if err != nil {
			return nil, err
		}
		if client.UserID == nil || *client.UserID != userID {
			admin, err := s.callerIsAdmin(userID)
			if err != nil {
				return nil, err
			}
			if !admin {
				return nil, models.ErrBindingNotOwner
			}
		}
	case models.AppBindingSPIFFE, models.AppBindingCIMD:
		// A SPIFFE ID or CIMD URL resolves to one App only and is approved
		// at once: only an admin may claim one.
		if err := s.requireAdminBinding(b.Kind, userID); err != nil {
			return nil, err
		}
	case models.AppBindingTokenSubject, models.AppBindingEntraAgent:
		// A subject or Entra agent binding makes every token of that
		// identity act as the App, approved at once: only an admin may
		// claim one.
		if err := s.requireAdminBinding(b.Kind, userID); err != nil {
			return nil, err
		}
		var n int64
		if err := s.DB.Model(&models.TokenIssuer{}).Where("id = ?", b.IssuerID).Count(&n).Error; err != nil {
			return nil, err
		}
		if n == 0 {
			return nil, fmt.Errorf("%w: no token issuer %d", models.ErrInvalidBinding, b.IssuerID)
		}
		// The identity is the issuer's value whatever the tenant: one
		// bound under another tenant is taken too.
		if err := s.DB.Model(&models.AppTokenBinding{}).
			Where("kind = ? AND issuer_id = ? AND client_id = ?", b.Kind, b.IssuerID, b.ClientID).Count(&n).Error; err != nil {
			return nil, err
		}
		if n > 0 {
			return nil, models.ErrBindingTaken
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

// requireAdminBinding refuses a binding kind that only an admin may add
// (models.ErrBindingNotOwner, 403).
func (s *Service) requireAdminBinding(kind string, userID uint) error {
	admin, err := s.callerIsAdmin(userID)
	if err != nil {
		return err
	}
	if !admin {
		return &adminOnlyBindingError{kind: kind}
	}
	return nil
}

// adminOnlyBindingError refuses a binding kind only an admin may add: a
// models.ErrBindingNotOwner (403) whose message drops that error's "owner
// or an admin", which does not hold for these kinds.
type adminOnlyBindingError struct{ kind string }

func (e *adminOnlyBindingError) Error() string {
	return "only an admin may add " + e.kind + " bindings"
}

func (e *adminOnlyBindingError) Unwrap() error { return models.ErrBindingNotOwner }

// callerIsAdmin reports whether the user is an admin (an unknown user is
// not).
func (s *Service) callerIsAdmin(userID uint) (bool, error) {
	var caller models.User
	err := s.DB.Select("id", "is_admin").First(&caller, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return caller.IsAdmin, nil
}

// DeleteAppBinding removes one identity binding of an App. The token_client
// binding is removed with DELETE /apps/{id}/token-binding only, so its
// approval flow stays the only way to change it.
func (s *Service) DeleteAppBinding(appID, bindingID, userID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	var kind string
	if err := s.DB.Model(&models.AppTokenBinding{}).Where("id = ? AND app_id = ?", bindingID, appID).
		Pluck("kind", &kind).Error; err != nil {
		return err
	}
	if kind == models.AppBindingTokenClient {
		return models.ErrTokenClientRoute
	}
	if err := models.DeleteAppBinding(s.DB, appID, bindingID); err != nil {
		return err
	}
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, app.ID, userID)
	}
	return nil
}
