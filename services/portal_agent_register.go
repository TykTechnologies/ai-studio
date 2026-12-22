package services

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Portal agent registration (znqr.70, TAS-132): a portal user registers an
// agent identity of their own, or one in a project they lead, with one
// identity: a key generated for it (shown once) or an identity provider
// client (an issuer's tenant and client id). Nothing registered here
// serves before an administrator approves it (approvalRequiredFor), and an
// identity claim always waits for one, whatever approvalRequiredFor says:
// a user must never claim a client by naming it.
//
// What waits where:
//   - a standalone agent with a key: its key is off (as every portal App's
//     is) until an administrator activates it;
//   - a standalone agent with an IdP client: the App is inactive and
//     flagged, its token binding pending, in the token approvals
//     (ApproveTokenBinding, RejectTokenBinding);
//   - an agent member with an IdP client: a pending agent member
//     (projects.PendingAgentMembers), approved the same way.
//
// A SPIFFE ID, and a key on an agent member, are not offered yet
// (ErrPortalAgentNotAvailable; znqr.275): the approvals cannot accept them.

// Portal agent identity kinds.
const (
	PortalAgentIdentityKey      = "key"
	PortalAgentIdentityIdP      = "idp_client"
	PortalAgentIdentitySPIFFE   = "spiffe"
	portalAgentApprovalSetter   = "portal"
	portalAgentMaxNameLen       = 255
	portalAgentMaxAgentTypeLen  = 64
	portalAgentMaxDescriptionLn = 2000
)

// ErrPortalAgentNotAvailable refuses a registration the approvals cannot
// accept yet (znqr.275).
var ErrPortalAgentNotAvailable = errors.New("this registration is not available yet")

// ErrPortalAgentInvalid refuses a registration whose fields do not fit.
var ErrPortalAgentInvalid = errors.New("invalid agent registration")

// PortalAgentIdentity is the one identity an agent is registered with.
type PortalAgentIdentity struct {
	// Kind is key, idp_client or spiffe.
	Kind string `json:"kind"`
	// IssuerID, TenantID and ClientID name an IdP client (idp_client).
	IssuerID uint   `json:"issuer_id,omitempty"`
	TenantID string `json:"tenant_id,omitempty"`
	ClientID string `json:"client_id,omitempty"`
	// SPIFFEID is a workload's SPIFFE ID (spiffe).
	SPIFFEID string `json:"spiffe_id,omitempty"`
}

// PortalAgentRegistration is what a portal user registers.
type PortalAgentRegistration struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	AgentType    string `json:"agent_type"`
	MinAssurance string `json:"min_assurance"`
	// ProjectID makes the agent a member of that project, which the caller
	// leads (the API checks it); nil registers a standalone agent the
	// caller owns.
	ProjectID *uint               `json:"project_id"`
	Identity  PortalAgentIdentity `json:"identity"`
}

// PortalAgentRegistered is a registered agent.
type PortalAgentRegistered struct {
	App *models.App
	// Key is the agent's generated key (key identities only): returned
	// once, here, and never again.
	Key *models.Credential
	// AwaitingApproval: the agent serves nothing until an administrator
	// approves it.
	AwaitingApproval bool
}

// approvalRequiredFor reports whether a portal-registered agent waits for
// an administrator before it serves. Always, for now: where the rule comes
// from (a setting, the project, the token auth approval setting) is still
// to be decided, and an undecided rule fails closed. An identity claim
// waits whatever this says.
func approvalRequiredFor(app *models.App, projectID *uint) bool {
	_, _ = app, projectID
	return true
}

// validate trims and checks a registration.
func (in *PortalAgentRegistration) validate() error {
	in.Name = strings.TrimSpace(in.Name)
	in.Description = strings.TrimSpace(in.Description)
	in.AgentType = strings.TrimSpace(in.AgentType)
	in.MinAssurance = strings.TrimSpace(in.MinAssurance)
	bad := func(format string, args ...interface{}) error {
		return fmt.Errorf("%w: %s", ErrPortalAgentInvalid, fmt.Sprintf(format, args...))
	}
	switch {
	case in.Name == "":
		return bad("name is required")
	case len(in.Name) > portalAgentMaxNameLen:
		return bad("name is at most %d bytes", portalAgentMaxNameLen)
	case len(in.Description) > portalAgentMaxDescriptionLn:
		return bad("description is at most %d bytes", portalAgentMaxDescriptionLn)
	case len(in.AgentType) > portalAgentMaxAgentTypeLen:
		return bad("agent_type is at most %d bytes", portalAgentMaxAgentTypeLen)
	case in.ProjectID != nil && *in.ProjectID == 0:
		return bad("project_id must be a project id")
	}
	if err := models.ValidateMinAssurance(in.MinAssurance); err != nil {
		return fmt.Errorf("%w: %s", ErrPortalAgentInvalid, err.Error())
	}
	id := &in.Identity
	id.TenantID, id.ClientID, id.SPIFFEID = strings.TrimSpace(id.TenantID), strings.TrimSpace(id.ClientID), strings.TrimSpace(id.SPIFFEID)
	switch id.Kind {
	case PortalAgentIdentityKey:
		if in.ProjectID != nil {
			return fmt.Errorf("%w: an agent in a project is registered with an identity provider client for now; a generated key for a project's agent is coming", ErrPortalAgentNotAvailable)
		}
	case PortalAgentIdentityIdP:
		// The binding's own rules (issuer, tenant, lengths), before anything
		// is created.
		draft := id.binding(0)
		if err := models.NormalizeAppBinding(draft); err != nil {
			return err
		}
	case PortalAgentIdentitySPIFFE:
		return fmt.Errorf("%w: registering an agent with a SPIFFE ID is coming; use a generated key or an identity provider client for now", ErrPortalAgentNotAvailable)
	default:
		return bad("identity.kind must be key, idp_client or spiffe")
	}
	return nil
}

// IssuerLookup reads a token issuer: tokenauth.Service.GetIssuer, as the
// App token binding route checks it (the API adapts it: package tokenauth
// imports this one). nil and no error when there is no such issuer.
type IssuerLookup func(id uint) (*models.TokenIssuer, error)

// RegisterPortalAgent registers an agent for user (see the package notes
// above). The caller has checked that user leads in.ProjectID. issuers
// reads the IdP client's issuer (nil: none can be read, so an IdP client
// is refused).
func (s *Service) RegisterPortalAgent(ctx context.Context, user *models.User, in PortalAgentRegistration, issuers IssuerLookup) (*PortalAgentRegistered, error) {
	if err := in.validate(); err != nil {
		return nil, err
	}
	if in.Identity.Kind == PortalAgentIdentityIdP {
		if !EnterpriseBindingsAvailable() || issuers == nil {
			return nil, &BindingEditionError{Kind: models.AppBindingTokenClient}
		}
		if err := s.checkPortalAgentClient(in.Identity, issuers); err != nil {
			return nil, err
		}
	}
	if in.ProjectID != nil {
		return s.registerPortalAgentMember(ctx, user, in)
	}
	return s.registerStandalonePortalAgent(user, in)
}

// binding is the identity's token client binding for appID, pending.
func (id PortalAgentIdentity) binding(appID uint) *models.AppTokenBinding {
	return &models.AppTokenBinding{
		AppID: appID, Kind: models.AppBindingTokenClient, IssuerID: id.IssuerID, TenantID: id.TenantID, ClientID: id.ClientID,
		ApprovalStatus: models.TokenBindingPending,
	}
}

// checkPortalAgentClient refuses, before anything is created, an IdP
// client whose issuer does not exist or is disabled, or that is already
// bound to an App (any App: which one is not said). The binding's write
// (models.CreateAppBinding, and the unique index) refuses a client taken
// in between.
func (s *Service) checkPortalAgentClient(id PortalAgentIdentity, issuers IssuerLookup) error {
	iss, err := issuers(id.IssuerID)
	if err != nil {
		return err
	}
	if iss == nil {
		return fmt.Errorf("%w: issuer %d does not exist", ErrPortalAgentInvalid, id.IssuerID)
	}
	if !iss.Enabled {
		return fmt.Errorf("%w: issuer %d is disabled", ErrPortalAgentInvalid, id.IssuerID)
	}
	if _, err := models.FindAppBinding(s.DB, models.AppBindingTokenClient, id.IssuerID, id.TenantID, id.ClientID); err == nil {
		return models.ErrBindingTaken
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	return nil
}

// pendingPortalClientBinding writes the agent's IdP client binding,
// pending (models.CreateAppBinding: its rules, one token client per App,
// ErrBindingTaken when another App took the client first).
func (s *Service) pendingPortalClientBinding(appID uint, id PortalAgentIdentity) (*models.AppTokenBinding, error) {
	b := id.binding(appID)
	if err := models.CreateAppBinding(s.DB, b); err != nil {
		return nil, err
	}
	return b, nil
}

// registerStandalonePortalAgent creates an agent App the user owns, as a
// portal App is created (their quota, the Default Workspace, the admins
// told), with no assets: an administrator grants them.
func (s *Service) registerStandalonePortalAgent(user *models.User, in PortalAgentRegistration) (*PortalAgentRegistered, error) {
	opts := []AppOption{
		WithAgent(AgentSpec{AgentType: &in.AgentType, MinAssurance: &in.MinAssurance}),
		WithSelfService(),
	}
	if def, err := s.DefaultWorkspaceID(); err == nil {
		opts = append(opts, WithAppWorkspace(def))
	}
	app, err := s.CreateApp(in.Name, in.Description, user.ID, nil, nil, nil, nil, nil, nil, opts...)
	if err != nil {
		return nil, err
	}
	// A new App's key is off: an administrator switches it on, unless no
	// approval is required (a key; an identity claim always waits).
	if in.Identity.Kind == PortalAgentIdentityKey {
		awaiting := approvalRequiredFor(app, nil)
		if !awaiting {
			if err := s.ActivateAppCredential(app.ID); err != nil {
				s.discardPortalAgent(app.ID)
				return nil, fmt.Errorf("activating the agent's key: %w", err)
			}
		}
		if app, err = s.GetAppByID(app.ID); err != nil {
			return nil, err
		}
		key := app.Credential
		return &PortalAgentRegistered{App: app, Key: &key, AwaitingApproval: awaiting}, nil
	}
	// An IdP client: inactive and flagged before it holds the binding, so
	// it is never live while pending, as an auto-provisioned App is.
	inactive := false
	if _, _, err := s.SetAppGovernanceState(app.ID, &inactive,
		map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue},
		"Registered in the portal with an identity provider client; an approver must accept it", portalAgentApprovalSetter); err != nil {
		s.discardPortalAgent(app.ID)
		return nil, fmt.Errorf("the agent could not be held for approval, so it was removed: %w", err)
	}
	if _, err := s.pendingPortalClientBinding(app.ID, in.Identity); err != nil {
		s.discardPortalAgent(app.ID)
		return nil, err
	}
	s.emitTokenBindingChanged(app.ID, user.ID)
	if app, err = s.GetAppByID(app.ID); err != nil {
		return nil, err
	}
	return &PortalAgentRegistered{App: app, AwaitingApproval: true}, nil
}

// registerPortalAgentMember adds a pending agent member of the project
// (projects.PendingAgentMembers: the project's assets and allocation, its
// key off) bound to the IdP client, pending: the token approvals accept or
// reject it. If the binding cannot be written, the member is withdrawn.
func (s *Service) registerPortalAgentMember(ctx context.Context, user *models.User, in PortalAgentRegistration) (*PortalAgentRegistered, error) {
	pm, err := projects.PendingAgentMembersOf(s.ProjectsService())
	if err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx) // a half-made member is not left by a cancelled request
	m, err := pm.AddPendingAgentMember(ctx, user, *in.ProjectID, projects.AgentMemberInput{
		Name: in.Name, AgentType: in.AgentType, MinAssurance: in.MinAssurance,
	})
	if err != nil {
		return nil, err
	}
	if m.AppID == nil {
		return nil, fmt.Errorf("the agent member of project %d has no App", *in.ProjectID)
	}
	appID := *m.AppID
	if _, _, err := s.SetAppGovernanceState(appID, nil,
		map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue},
		"Registered in the portal into a project with an identity provider client; an approver must accept it", portalAgentApprovalSetter); err != nil {
		s.withdrawPortalAgentMember(ctx, pm, appID)
		return nil, fmt.Errorf("the agent could not be held for approval, so it was withdrawn: %w", err)
	}
	// The description is the user's: if it cannot be saved, the member is
	// withdrawn and the registration fails, rather than the agent made
	// without it. Before the binding, so a withdrawn member holds none.
	if in.Description != "" {
		if err := s.DB.Model(&models.App{}).Where("id = ?", appID).Update("description", in.Description).Error; err != nil {
			s.withdrawPortalAgentMember(ctx, pm, appID)
			return nil, fmt.Errorf("saving the agent's description, so it was withdrawn: %w", err)
		}
	}
	if _, err := s.pendingPortalClientBinding(appID, in.Identity); err != nil {
		s.withdrawPortalAgentMember(ctx, pm, appID)
		return nil, err
	}
	s.emitTokenBindingChanged(appID, user.ID)
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	return &PortalAgentRegistered{App: app, AwaitingApproval: true}, nil
}

// discardPortalAgent removes an agent whose registration could not be
// finished.
func (s *Service) discardPortalAgent(appID uint) {
	if err := s.DeleteApp(appID); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		logger.Error(fmt.Sprintf("App %d: could not remove an agent whose registration failed: %v", appID, err))
	}
}

// withdrawPortalAgentMember undoes a pending agent member whose
// registration could not be finished: it is rejected (removed, its App
// revoked) and its flag cleared. If that fails it stays listed as awaiting
// approval, its key off, for an approver to reject.
func (s *Service) withdrawPortalAgentMember(ctx context.Context, pm projects.PendingAgentMembers, appID uint) {
	if err := pm.RejectPendingAgentMember(ctx, appID); err != nil {
		logger.Error(fmt.Sprintf("App %d: could not withdraw an agent member whose registration failed; it stays awaiting approval: %v", appID, err))
		return
	}
	if _, _, err := s.SetAppGovernanceState(appID, nil, map[string]string{TokenClientPendingApprovalFlag: ""},
		"Withdrawn: registration failed", portalAgentApprovalSetter); err != nil {
		logger.Error(fmt.Sprintf("App %d: could not clear a withdrawn agent member's awaiting-approval flag: %v", appID, err))
	}
}
