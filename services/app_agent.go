package services

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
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
	// MayAssertSubject and AssertSubjectPattern are models.App's: a full
	// administrator's to change (Admin), else ErrSubjectAssertionAdmin.
	MayAssertSubject     *bool
	AssertSubjectPattern *string
	// Admin is the full administrator who makes the change, nil when it is
	// not one. The audit trail names them.
	Admin *AdminActor
	// OwnedByProject makes the agent's project (WithAppProject) its owner
	// instead of its user. Create only.
	OwnedByProject bool
}

// AdminActor is a full administrator who changes an agent, and the audit id
// of their request (audit.RequestIDFrom; "" for none).
type AdminActor struct {
	UserID    uint
	RequestID string
}

// WithAgent creates an agent App, or updates an agent App's fields. On an
// App that is not an agent, an update with it is ErrNotAnAgent.
func WithAgent(spec AgentSpec) AppOption {
	return func(o *appOptions) { o.agent = &spec }
}

// ErrNotAnAgent is returned for an agent operation on an App that is not an
// agent.
var ErrNotAnAgent = fmt.Errorf("%w: the App is not an agent", models.ErrInvalidAppKind)

// ErrSubjectAssertionAdmin refuses a change of which subjects an agent may
// assert by anyone but a full administrator.
var ErrSubjectAssertionAdmin = errors.New("only a full administrator may change may_assert_subject and assert_subject_pattern")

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
	if err := applySubjectAssertion(app, o.agent); err != nil {
		return err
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
	return applySubjectAssertion(app, o.agent)
}

// applySubjectAssertion sets which subjects the agent may assert (R9): a
// full administrator's to change, whoever calls.
func applySubjectAssertion(app *models.App, spec *AgentSpec) error {
	may, pattern := app.MayAssertSubject, app.AssertSubjectPattern
	if spec.MayAssertSubject != nil {
		may = *spec.MayAssertSubject
	}
	if spec.AssertSubjectPattern != nil {
		if err := models.ValidateSubjectPattern(*spec.AssertSubjectPattern); err != nil {
			return err
		}
		pattern, _ = authidentity.NormalizeSubjectPattern(*spec.AssertSubjectPattern)
	}
	if spec.Admin == nil && (may != app.MayAssertSubject || pattern != app.AssertSubjectPattern) {
		return ErrSubjectAssertionAdmin
	}
	app.MayAssertSubject, app.AssertSubjectPattern = may, pattern
	return nil
}

// saveSubjectAssertion writes the values spec names to an existing App, which
// a save of the App leaves out, and records what that changed. Without an Admin
// they are the stored ones, and writing them could undo an administrator's
// change made since.
func (s *Service) saveSubjectAssertion(app *models.App, spec *AgentSpec) error {
	if spec == nil || spec.Admin == nil {
		return nil
	}
	was, is, err := models.SetAppSubjectAssertion(s.DB, app.ID, spec.MayAssertSubject, spec.AssertSubjectPattern)
	if err != nil {
		return err
	}
	s.auditSubjectAssertion(app, spec, was, is)
	return nil
}

// auditNewSubjectAssertion records which subjects an agent just created with
// spec may assert.
func (s *Service) auditNewSubjectAssertion(app *models.App, spec *AgentSpec) {
	s.auditSubjectAssertion(app, spec, models.SubjectAssertion{}, models.SubjectAssertion{May: app.MayAssertSubject, Pattern: app.AssertSubjectPattern})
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
// off. The token client is marked off in the edges' binding table with the
// status (liveTokenBindings). An agent member's App is refused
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
// (ErrAgentAdminHold). They suspend and resume; only an administrator
// revokes.
func (s *Service) SetOwnAgentStatus(appID uint, status string, userID uint) (*models.App, error) {
	if status != models.AgentStatusSuspended && status != models.AgentStatusActive {
		return nil, fmt.Errorf("%w: an agent's owner can suspend or resume it, not make it %q", models.ErrInvalidAppKind, status)
	}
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

// ErrAgentAdminHold refuses anyone but an administrator (the owner, or the
// project's Lead) the resume of an agent an administrator suspended.
var ErrAgentAdminHold = errors.New("an administrator suspended this agent, so only an administrator can resume it")

// ErrAgentAwaitsApproval refuses an administrator's reactivation of an agent
// that is not suspended but awaits approval: there is nothing to reactivate,
// and it serves only once it is approved.
var ErrAgentAwaitsApproval = errors.New("this agent awaits approval: approve or reject it instead")

// AgentUnderAdminHold reports whether an administrator suspended the agent.
func AgentUnderAdminHold(app *models.App) bool {
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	_, held := flags[AgentAdminHoldFlag]
	return held && app.AgentStatus == models.AgentStatusSuspended
}

// writeAgentStatus writes the status and the administrator's hold in tx, on
// an App read with its row locked (lockApp), so an owner's or Lead's resume
// and an administrator's suspension are ordered: whichever is second sees
// the first. It returns the status it replaced.
func writeAgentStatus(tx *gorm.DB, app *models.App, status string, admin bool) (previous string, err error) {
	if !admin && status == models.AgentStatusActive && AgentUnderAdminHold(app) {
		return "", ErrAgentAdminHold
	}
	if previous, err = models.ChangeAgentStatus(tx, app.ID, status); err != nil {
		return "", err
	}
	app.AgentStatus = status
	// Only an administrator places or lifts a hold; revoking ends it,
	// since a revoked agent is never resumed.
	if !admin && status != models.AgentStatusRevoked {
		return previous, nil
	}
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	if _, held := flags[AgentAdminHoldFlag]; held == (status == models.AgentStatusSuspended) {
		return previous, nil
	}
	hold := "" // reactivated or revoked: cleared
	if status == models.AgentStatusSuspended {
		hold = agentAdminHoldValue
	}
	writeGovernanceFlag(app, AgentAdminHoldFlag, hold, "Suspended by an administrator; only an administrator can resume it", agentAdminHoldSetter)
	return previous, saveGovernanceFlags(tx, app)
}

// AgentStatusError is a status change that failed for a reason other than a
// refusal. Outcome says where that left the agent; it is safe to show to
// the agent's owner. The cause is wrapped.
type AgentStatusError struct {
	Outcome string
	cause   error
}

func (e *AgentStatusError) Error() string { return e.Outcome + ": " + e.cause.Error() }

func (e *AgentStatusError) Unwrap() error { return e.cause }

// agentStatusFailure tells what a failed change to status left, from the
// stored status: a commit whose answer was lost may still have been made.
func (s *Service) agentStatusFailure(appID uint, status string, cause error) error {
	var now models.App
	if err := s.DB.Select("id", "agent_status").First(&now, appID).Error; err != nil {
		return &AgentStatusError{"the change could not be confirmed; check the agent's status and try again", cause}
	}
	if now.AgentStatus == status {
		return &AgentStatusError{fmt.Sprintf("the agent is %s, but not everything that follows from it was done; repeat the change to complete it", status), cause}
	}
	return &AgentStatusError{fmt.Sprintf("nothing was changed and the agent is still %s; try again", now.AgentStatus), cause}
}

// agentStatusRefused reports whether err refuses the change, rather than
// being a failure to make it.
func agentStatusRefused(err error) bool {
	return errors.Is(err, ErrAgentAdminHold) || errors.Is(err, ErrAgentAwaitsApproval) || errors.Is(err, models.ErrAgentRevoked) ||
		errors.Is(err, models.ErrInvalidAppKind) || errors.Is(err, projects.ErrProjectRequired) ||
		errors.Is(err, gorm.ErrRecordNotFound)
}

// setAgentStatus stores the status, the hold and the key's switch and
// reason together (changeAppKey). Everything outside the database (the Tyk
// MCP integration, events) follows the commit, so nothing waits for it
// with the App locked.
func (s *Service) setAgentStatus(appID uint, status string, userID uint, admin bool) (*models.App, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	if app.ManagedByProject {
		return nil, errAgentMemberStatus
	}
	// Read before the transaction: it asks the projects service.
	pinErr := s.requireAppProject(app)
	resumed, keyOn, previous := false, false, ""
	err = s.changeAppKey(appID, func(tx *gorm.DB, app *models.App, key *models.Credential) (_ *appKeyState, err error) {
		if admin && status == models.AgentStatusActive && app.AgentStatus == models.AgentStatusActive {
			awaiting, err := models.AgentsAwaitingApproval(tx, []models.App{*app})
			if err != nil {
				return nil, err
			}
			if awaiting[app.ID] {
				return nil, ErrAgentAwaitsApproval
			}
		}
		if previous, err = writeAgentStatus(tx, app, status, admin); err != nil {
			return nil, err
		}
		switch {
		case key == nil:
		case status != models.AgentStatusActive && key.Active:
			return &appKeyState{reason: models.CredentialSuspendedAgent}, nil
		case status == models.AgentStatusActive && !key.Active && key.SuspendedReason == models.CredentialSuspendedAgent:
			if pinErr != nil {
				return nil, pinErr
			}
			resumed = true
			return &appKeyState{active: true}, nil
		case status == models.AgentStatusActive:
			keyOn = key.Active
		}
		return nil, nil
	})
	if agentStatusRefused(err) {
		return nil, err
	}
	if err != nil {
		return nil, s.agentStatusFailure(appID, status, err)
	}
	s.auditAgentStatus(context.Background(), appID, previous, status, userID, false)
	defer s.syncAppMCPGrants(appID)
	switch {
	case resumed:
		err = s.appActivated(appID)
	case keyOn:
		// Resuming again completes a resume that stopped after its commit.
		err = s.afterAppKeyChange(app, false)
	case status != models.AgentStatusActive:
		// Also when the key was off already: suspending again completes a
		// suspension that stopped after its commit.
		err = s.afterAppKeyChange(app, true)
	}
	// The status is stored even if ending the App's tokens failed: the
	// event is sent either way, and it and the caller get the stored state.
	stored, lerr := s.GetAppByID(appID)
	if lerr == nil && s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(stored, appID, userID)
	}
	if err = errors.Join(err, lerr); err != nil {
		return nil, s.agentStatusFailure(appID, status, err)
	}
	return stored, nil
}

// BindingEditionError refuses an Enterprise binding kind in the Community
// Edition.
type BindingEditionError struct{ Kind string }

func (e *BindingEditionError) Error() string {
	what, ok := enterpriseBindingNames[e.Kind]
	if !ok {
		what = e.Kind
	}
	return fmt.Sprintf("Identifying an App by %s is an Enterprise Edition feature; in the Community Edition an App is identified by its key or by a client of AI Studio's own OAuth server - visit https://tyk.io/ai-studio/pricing for more information", what)
}

// enterpriseBindingNames are the Enterprise binding kinds as users know them.
var enterpriseBindingNames = map[string]string{
	models.AppBindingTokenClient:  "an identity provider's client",
	models.AppBindingTokenSubject: "the subject of an identity provider's token",
	models.AppBindingEntraAgent:   "a Microsoft Entra agent identity",
	models.AppBindingSPIFFE:       "a SPIFFE ID",
	models.AppBindingCIMD:         "a client ID metadata document",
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

// AppOwnKey returns the id of an App's own credential, which identifies the
// App without a binding (0: it has none), and whether it is switched on.
func (s *Service) AppOwnKey(appID uint) (credentialID uint, on bool, err error) {
	var app models.App
	if err := s.DB.Select("credential_id").First(&app, appID).Error; err != nil || app.CredentialID == 0 {
		return 0, false, err
	}
	var active int64
	err = s.DB.Model(&models.Credential{}).Where("id = ? AND active = ?", app.CredentialID, true).Count(&active).Error
	return app.CredentialID, active > 0, err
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
