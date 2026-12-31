package services

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Portal agent registration (znqr.70, TAS-132): a portal user registers an
// agent identity of their own, or one in a project they lead, with one
// identity: a key generated for it (shown once), an identity provider client
// (an issuer's tenant and client id) or a workload's SPIFFE ID. Nothing registered here
// serves before an administrator approves it: a generated key waits as
// every portal App's key does, and an identity claim waits because a user
// must never claim a client by naming it. There is no setting to skip it.
//
// What waits where:
//   - a standalone agent with a key: its key is off (as every portal App's
//     is) until an administrator activates it;
//   - a standalone agent with an IdP client or a SPIFFE ID: the App is
//     inactive and flagged, its binding pending, in the token approvals
//     (ApproveTokenBinding, RejectTokenBinding);
//   - an agent member, whatever its identity: a pending agent member
//     (projects.PendingAgentMembers), approved the same way. Its key is off
//     until then.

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
	case PortalAgentIdentityIdP, PortalAgentIdentitySPIFFE:
		// The binding's own rules (issuer, tenant, lengths, a SPIFFE ID's
		// form), before anything is created.
		draft := id.binding(0)
		if err := models.NormalizeAppBinding(draft); err != nil {
			return err
		}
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
	switch in.Identity.Kind {
	case PortalAgentIdentityIdP:
		if !EnterpriseBindingsAvailable() || issuers == nil {
			return nil, &BindingEditionError{Kind: models.AppBindingTokenClient}
		}
		if err := checkPortalAgentIssuer(in.Identity, issuers); err != nil {
			return nil, err
		}
	case PortalAgentIdentitySPIFFE:
		if !EnterpriseBindingsAvailable() {
			return nil, &BindingEditionError{Kind: models.AppBindingSPIFFE}
		}
	}
	if err := s.checkPortalAgentIdentityFree(in.Identity); err != nil {
		return nil, err
	}
	if in.ProjectID != nil {
		return s.registerPortalAgentMember(ctx, user, in)
	}
	return s.registerStandalonePortalAgent(user, in)
}

// binding is the identity's binding for appID, pending; nil for a generated
// key, which needs none.
func (id PortalAgentIdentity) binding(appID uint) *models.AppTokenBinding {
	switch id.Kind {
	case PortalAgentIdentityKey:
		return nil
	case PortalAgentIdentitySPIFFE:
		return &models.AppTokenBinding{
			AppID: appID, Kind: models.AppBindingSPIFFE, ClientID: id.SPIFFEID, ApprovalStatus: models.TokenBindingPending,
		}
	}
	return &models.AppTokenBinding{
		AppID: appID, Kind: models.AppBindingTokenClient, IssuerID: id.IssuerID, TenantID: id.TenantID, ClientID: id.ClientID,
		ApprovalStatus: models.TokenBindingPending,
	}
}

// label names the identity in a flag's reason.
func (id PortalAgentIdentity) label() string {
	switch id.Kind {
	case PortalAgentIdentityKey:
		return "a generated key"
	case PortalAgentIdentitySPIFFE:
		return "a SPIFFE ID"
	}
	return "an identity provider client"
}

// checkPortalAgentIssuer refuses, before anything is created, an IdP client
// whose issuer does not exist or is disabled.
func checkPortalAgentIssuer(id PortalAgentIdentity, issuers IssuerLookup) error {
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
	return nil
}

// checkPortalAgentIdentityFree refuses, before anything is created, an
// identity that is already bound to an App (any App: which one is not said).
// The binding's write (models.CreateAppBinding, and the unique index)
// refuses one taken in between.
func (s *Service) checkPortalAgentIdentityFree(id PortalAgentIdentity) error {
	b := id.binding(0)
	if b == nil {
		return nil
	}
	if _, err := models.FindAppBinding(s.DB, b.Kind, b.IssuerID, b.TenantID, b.ClientID); err == nil {
		return models.ErrBindingTaken
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	return nil
}

// pendingPortalBinding writes the agent's binding, if its identity has one,
// pending (models.CreateAppBinding: its rules, one token client per App,
// ErrBindingTaken when another App took the identity first).
func (s *Service) pendingPortalBinding(db *gorm.DB, appID uint, id PortalAgentIdentity) error {
	b := id.binding(appID)
	if b == nil {
		return nil
	}
	return models.CreateAppBinding(db, b)
}

// bindStandalonePortalAgent writes a standalone agent's pending binding and,
// for a SPIFFE ID, marks the registration complete in the same transaction:
// an approval or activation meanwhile finds both or neither. An activation
// before that has switched the App on and cleared its awaiting-approval flag
// (clearAwaitingApproval), so the App is off and flagged again with the
// binding: it is never on while an identity is pending.
func (s *Service) bindStandalonePortalAgent(appID uint, id PortalAgentIdentity, reason string) error {
	wasOn := false
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		app, err := lockApp(tx, appID)
		if err != nil {
			return err
		}
		if err := models.MarkAppGuardrails(tx, appID); err != nil { // while it is still on
			return err
		}
		off := tx.Model(&models.App{}).Where("id = ? AND is_active = ?", appID, true).Update("is_active", false)
		if off.Error != nil {
			return off.Error
		}
		wasOn = off.RowsAffected > 0
		if err := s.pendingPortalBinding(tx, appID, id); err != nil {
			return err
		}
		writeGovernanceFlag(app, TokenClientPendingApprovalFlag, TokenClientPendingApprovalValue, reason, portalAgentApprovalSetter)
		if id.Kind == PortalAgentIdentitySPIFFE {
			writeGovernanceFlag(app, PortalAgentRegisteredFlag, portalAgentRegisteredValue, reason, portalAgentApprovalSetter)
		}
		return saveGovernanceFlags(tx, app)
	})
	if err != nil || !wasOn {
		return err
	}
	// The edges were told that it is on.
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	s.appCredentialChanged(app)
	if s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(app, appID, 0)
	}
	return nil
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
	// A new App's key is off, and stays off until an administrator
	// activates it: a generated key always waits for approval.
	if in.Identity.Kind == PortalAgentIdentityKey {
		key := app.Credential
		return &PortalAgentRegistered{App: app, Key: &key, AwaitingApproval: true}, nil
	}
	// An IdP client or a SPIFFE ID: inactive and flagged before it holds the binding, so
	// it is never live while pending, as an auto-provisioned App is.
	inactive := false
	reason := "Registered in the portal with " + in.Identity.label() + "; an approver must accept it"
	if _, _, err := s.setAppGovernanceState(app.ID, &inactive, map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue},
		reason, portalAgentApprovalSetter); err != nil {
		s.discardPortalAgent(app.ID)
		return nil, fmt.Errorf("the agent could not be held for approval, so it was removed: %w", err)
	}
	if err := s.bindStandalonePortalAgent(app.ID, in.Identity, reason); err != nil {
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
// key off), with its binding pending if its identity has one: the token
// approvals accept or reject it. If a step fails, the member is withdrawn. An
// agent without a token client is marked complete last
// (MarkPortalAgentRegistered): until then it cannot be approved.
func (s *Service) registerPortalAgentMember(ctx context.Context, user *models.User, in PortalAgentRegistration) (*PortalAgentRegistered, error) {
	pm, err := projects.PendingAgentMembersOf(s.ProjectsService())
	if err != nil {
		return nil, err
	}
	// A half-made member is not left by a cancelled request.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), portalAgentMemberTimeout)
	defer cancel()
	// Only the registration is the user's act: a member withdrawn below is
	// not recorded as rejected by them.
	m, err := pm.AddPendingAgentMember(audit.WithActingUser(ctx, user.ID), user, *in.ProjectID, projects.AgentMemberInput{
		Name: in.Name, AgentType: in.AgentType, MinAssurance: in.MinAssurance,
	})
	if err != nil {
		return nil, err
	}
	if m.AppID == nil {
		return nil, fmt.Errorf("the agent member of project %d has no App", *in.ProjectID)
	}
	appID := *m.AppID
	reason := "Registered in the portal into a project with " + in.Identity.label() + "; an approver must accept it"
	if _, _, err := s.SetAppGovernanceState(appID, nil,
		map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue},
		reason, portalAgentApprovalSetter); err != nil {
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
	if err := s.pendingPortalBinding(s.DB, appID, in.Identity); err != nil {
		s.withdrawPortalAgentMember(ctx, pm, appID)
		return nil, err
	}
	if in.Identity.Kind != PortalAgentIdentityIdP {
		if err := s.MarkPortalAgentRegistered(appID, reason, portalAgentApprovalSetter); err != nil {
			// A rejection keeps the bindings: withdrawn, the agent must not
			// keep its SPIFFE ID taken.
			if derr := models.DeleteAppBindings(s.DB, appID); derr != nil {
				logger.Error(fmt.Sprintf("App %d: could not free the identity of an agent whose registration failed: %v", appID, derr))
			}
			s.withdrawPortalAgentMember(ctx, pm, appID)
			return nil, fmt.Errorf("the agent's registration could not be finished, so it was withdrawn: %w", err)
		}
	}
	s.emitTokenBindingChanged(appID, user.ID)
	app, err := s.GetAppByID(appID)
	if err != nil {
		if in.Identity.Kind == PortalAgentIdentityKey {
			// Its key could never be shown.
			s.withdrawPortalAgentMember(ctx, pm, appID)
		}
		return nil, err
	}
	reg := &PortalAgentRegistered{App: app, AwaitingApproval: true}
	if in.Identity.Kind == PortalAgentIdentityKey {
		key := app.Credential
		reg.Key = &key
	}
	return reg, nil
}

// discardPortalAgent removes an agent whose registration could not be
// finished.
func (s *Service) discardPortalAgent(appID uint) {
	if err := s.DeleteApp(appID); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		logger.Error(fmt.Sprintf("App %d: could not remove an agent whose registration failed: %v", appID, err))
	}
}

// portalAgentMemberTimeout bounds adding a pending agent member, and
// withdrawing one: neither stops when the request is cancelled.
const portalAgentMemberTimeout = 30 * time.Second

// withdrawPortalAgentMember undoes a pending agent member whose
// registration could not be finished: it is rejected (removed, its App
// revoked) and its flag cleared. If that fails it stays listed as awaiting
// approval, its key off, for an approver to reject.
func (s *Service) withdrawPortalAgentMember(ctx context.Context, pm projects.PendingAgentMembers, appID uint) {
	// Its own time: the registration may have failed by running out of it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), portalAgentMemberTimeout)
	defer cancel()
	if err := pm.RejectPendingAgentMember(ctx, appID); err != nil {
		logger.Error(fmt.Sprintf("App %d: could not withdraw an agent member whose registration failed; it stays awaiting approval: %v", appID, err))
		return
	}
	if _, _, err := s.SetAppGovernanceState(appID, nil, map[string]string{TokenClientPendingApprovalFlag: ""},
		"Withdrawn: registration failed", portalAgentApprovalSetter); err != nil {
		logger.Error(fmt.Sprintf("App %d: could not clear a withdrawn agent member's awaiting-approval flag: %v", appID, err))
	}
}
