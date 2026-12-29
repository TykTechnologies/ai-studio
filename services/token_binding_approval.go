package services

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Approval of Apps auto-provisioned for a token client (TAS-51). An App
// provisioned while approval is required is created inactive, flagged
// TokenClientPendingApprovalFlag, and its binding is pending: its client
// authenticates nothing until an approver accepts it (ApproveTokenBinding,
// or activating the App: SetAppActive) or rejects it (RejectTokenBinding,
// which deletes it).
//
// An agent provisioned from a Workload Authorization Grant (a binding with
// Origin models.TokenBindingOriginWAG, TAS-154) is approved by an
// administrator only (ErrWAGApprovalNeedsAdmin), whichever route activates
// it; so is any agent with a client of an issuer that accepts WAGs, as its
// grants are accepted once it is approved (RequireWAGApprover). A rejected one
// is kept, revoked, with its binding rejected, else it would register again
// with its next grant; removing the binding, or its App, lets it.
//
// An auto-provisioned agent member awaiting approval (a mapping that names
// a project, znqr.15) is held by its project instead: its App stays active
// with its key off, and approve and reject go through the projects
// service (projects.PendingAgentMembers). A rejected one keeps its App,
// revoked, and its binding, rejected, so the client is refused and never
// provisioned again.
//
// An agent registered in the portal with a SPIFFE ID, or in a project with a
// generated key, has no token client: PortalAgentRegisteredFlag marks it,
// and it is approved and rejected the same way (znqr.275).

// TokenClientPendingApprovalFlag is the governance flag an auto-provisioned
// App carries while it awaits an approver.
const TokenClientPendingApprovalFlag = "oauth2_pending_approval"

// TokenClientPendingApprovalValue is the flag's value, as auto-provisioning
// sets it.
const TokenClientPendingApprovalValue = "awaiting approval"

// tokenClientFlagSetter names the token auth approval in the governance
// flags' set_by.
const tokenClientFlagSetter = "token-auth"

// ErrTokenBindingNotPending: the App has no binding awaiting approval.
var ErrTokenBindingNotPending = errors.New("the App is not awaiting approval")

// ErrIdentityAddedMeanwhile: a binding of the App became pending while it was
// being approved, so the approver has not seen it (checkApproved).
var ErrIdentityAddedMeanwhile = errors.New("another identity of this App started to await approval meanwhile, so nothing was approved: check the App's identities, then approve it again")

// ErrAgentInUse: the agent serves already, so it is not deleted by a rejection.
var ErrAgentInUse = errors.New("this agent is in use already, so it cannot be rejected: switch its key off, then reject it")

// ErrWAGApprovalNeedsAdmin refuses the approval of a client whose Workload
// Authorization Grants would then be accepted (RequireWAGApprover,
// CheckTokenBinder) by anyone but an enabled administrator.
var ErrWAGApprovalNeedsAdmin = errors.New("an administrator must bind or approve a client that may use Workload Authorization Grants")

// RequireWAGApprover answers ErrWAGApprovalNeedsAdmin when approving bindings,
// token clients of app, lets a client use Workload Authorization Grants and
// approverID (0: nobody) is no enabled administrator: one that registered with
// a grant, or, app being an agent, one whose issuer accepts them, however it
// was bound. bindings need their Origin and IssuerID, app its Kind. An approval
// passes the bindings it is about to approve, read and locked in its
// transaction tx, and approves only those by id: provisioning adds a binding,
// and an administrator changes one, without holding the App's row. It also
// passes those approved already when it finishes an approval that stopped
// halfway, as that is what switches the agent on. The Enterprise projects
// service uses it too, for an agent member.
func RequireWAGApprover(tx *gorm.DB, app *models.App, bindings []models.AppTokenBinding, approverID uint) error {
	var issuers []uint
	for _, b := range bindings {
		if b.Origin == models.TokenBindingOriginWAG {
			return requireAdminApprover(tx, approverID, ErrWAGApprovalNeedsAdmin)
		}
		issuers = append(issuers, b.IssuerID)
	}
	if !app.IsAgent() {
		return nil
	}
	return requireAdminForWAGIssuer(tx, issuers, approverID)
}

// requireAdminForWAGIssuer answers ErrWAGApprovalNeedsAdmin when one of the
// issuers accepts Workload Authorization Grants and userID is no enabled
// administrator.
func requireAdminForWAGIssuer(db *gorm.DB, issuers []uint, userID uint) error {
	if len(issuers) == 0 {
		return nil
	}
	var n int64
	if err := db.Model(&models.TokenIssuer{}).Where("id IN ? AND accept_wag = ?", issuers, true).Count(&n).Error; err != nil || n == 0 {
		return err
	}
	return requireAdminApprover(db, userID, ErrWAGApprovalNeedsAdmin)
}

// CheckTokenBinder answers ErrWAGApprovalNeedsAdmin when userID may not bind
// an App to a client of the issuer by hand (tokenauth.Service.SetBinding),
// which approves the client: when the issuer accepts Workload Authorization
// Grants it takes an enabled administrator.
func (s *Service) CheckTokenBinder(issuerID, userID uint) error {
	return requireAdminForWAGIssuer(s.DB, []uint{issuerID}, userID)
}

// bindingsToApprove are the App's bindings that its approval decides about:
// its pending SPIFFE IDs, and the token clients its approver is checked for
// (RequireWAGApprover). Those are the pending ones and, for an agent that
// still has the awaiting-approval flag, the approved ones too: an approval
// that stopped before the App was activated left them so, and finishing it
// takes the same approver. An agent in service has no flag, so it is switched
// off and on as before. db locks the rows when it has a locking clause.
func bindingsToApprove(db *gorm.DB, app *models.App) (clients, spiffe []models.AppTokenBinding, err error) {
	var bindings []models.AppTokenBinding
	if err := approvalBindings(db, app).Where("approval_status <> ?", models.TokenBindingRejected).
		Select("id", "kind", "origin", "issuer_id", "approval_status").Order("id").Find(&bindings).Error; err != nil {
		return nil, nil, err
	}
	finishing := app.IsAgent() && tokenClientFlagged(app)
	for _, b := range bindings {
		pending := b.ApprovalStatus == models.TokenBindingPending
		if b.Kind == models.AppBindingSPIFFE {
			if pending {
				spiffe = append(spiffe, b)
			}
		} else if pending || finishing {
			clients = append(clients, b)
		}
	}
	return clients, spiffe, nil
}

// pendingIDs are the ids of the pending ones of bindings.
func pendingIDs(bindings []models.AppTokenBinding) []uint {
	var ids []uint
	for _, b := range bindings {
		if b.ApprovalStatus == models.TokenBindingPending {
			ids = append(ids, b.ID)
		}
	}
	return ids
}

// approvalBindings are the App's bindings its approval decides about: its
// token client and, for an agent registered in the portal without one, its
// SPIFFE IDs (with a token client an administrator gave it meanwhile, both).
// Its other bindings are left alone.
func approvalBindings(db *gorm.DB, app *models.App) *gorm.DB {
	kinds := models.ApprovalBindingKinds()
	if !IsPortalAgentRegistered(app) {
		kinds = slices.DeleteFunc(kinds, func(kind string) bool { return kind == models.AppBindingSPIFFE })
	}
	return db.Model(&models.AppTokenBinding{}).Where("app_id = ? AND kind IN ?", app.ID, kinds)
}

// approvePendingBindings approves the App's pending bindings
// (approvalBindings) for userID and returns their ids, for a failed approval
// to put back; none when nothing was pending, or another approval took them.
// A SPIFFE ID (ApproveSPIFFEBindings) and a WAG's client
// (RequireWAGApprover) need an administrator. tx is a
// transaction that holds the App's row; the caller rolls it back on an error,
// so either all are approved or none. The bindings are locked, so they are
// approved as they were when the approver was checked (SQLite has one writer
// at a time).
func approvePendingBindings(tx *gorm.DB, app *models.App, userID uint) ([]uint, error) {
	toCheck, pendingSPIFFE, err := bindingsToApprove(tx.Clauses(clause.Locking{Strength: "UPDATE"}), app)
	if err != nil {
		return nil, err
	}
	if err := RequireWAGApprover(tx, app, toCheck, userID); err != nil {
		return nil, err
	}
	clients, spiffe := pendingIDs(toCheck), pendingIDs(pendingSPIFFE)
	if len(clients) > 0 {
		res := tx.Model(&models.AppTokenBinding{}).Where("id IN ? AND approval_status = ?", clients, models.TokenBindingPending).
			Update("approval_status", models.TokenBindingApproved)
		if res.Error != nil {
			return nil, res.Error
		}
		if res.RowsAffected == 0 {
			clients = nil
		}
	}
	if err := ApproveSPIFFEBindings(tx, spiffe, userID); err != nil {
		return nil, err
	}
	return append(clients, spiffe...), nil
}

// approveBindings approves an App's bindings, or not, for userID when it is
// activated, and returns the ids of those it approved. tx holds the App's row.
type approveBindings func(tx *gorm.DB, app *models.App, userID uint) ([]uint, error)

// checkApproved is the approveBindings of ApproveTokenBinding's second
// transaction, which activates the App: it approves nothing. An App is created
// and flagged before its binding is written, so one can turn up after the
// first transaction decided. That is ErrIdentityAddedMeanwhile, whatever its
// kind and whoever approves. The approver is checked again for the clients
// approved already.
func checkApproved(tx *gorm.DB, app *models.App, userID uint) ([]uint, error) {
	clients, spiffe, err := bindingsToApprove(tx.Clauses(clause.Locking{Strength: "UPDATE"}), app)
	if err != nil {
		return nil, err
	}
	if len(pendingIDs(clients))+len(pendingIDs(spiffe)) > 0 {
		return nil, ErrIdentityAddedMeanwhile
	}
	return nil, RequireWAGApprover(tx, app, clients, userID)
}

// awaitsWithoutPendingBinding reports whether app is an agent outside a
// project that still awaits its approval although no binding of it is pending:
// the pending one was removed or replaced, or an approval stopped halfway. It
// is flagged and awaits approval by the shared rule
// (models.AgentsAwaitingApproval), so it is still approved or rejected
// (znqr.641). Activating the App clears the flag (clearAwaitingApproval), so
// this is never so for an agent that has served. One whose App was never on is
// not approved, also when its key was on for a while. The flag alone is not
// enough: an agent suspended before its approval has it too. app is as lockApp
// reads it in tx.
func awaitsWithoutPendingBinding(tx *gorm.DB, app *models.App) (bool, error) {
	if app.ManagedByProject || !tokenClientFlagged(app) {
		return false, nil
	}
	awaiting, err := models.AgentsAwaitingApproval(tx, []models.App{*app})
	return awaiting[app.ID], err
}

// CheckAppActivation answers ErrSPIFFEApprovalNeedsAdmin or
// ErrWAGApprovalNeedsAdmin when activating the App would approve a pending
// SPIFFE ID or a client that may use WAGs, or finish such an approval, and
// userID is no administrator, for a caller that writes something else before
// SetAppActive, which refuses it too.
func (s *Service) CheckAppActivation(app *models.App, userID uint) error {
	if app.IsActive {
		return nil
	}
	clients, spiffe, err := bindingsToApprove(s.DB, app)
	if err != nil {
		return err
	}
	if err := RequireWAGApprover(s.DB, app, clients, userID); err != nil || len(spiffe) == 0 {
		return err
	}
	return requireAdminApprover(s.DB, userID, ErrSPIFFEApprovalNeedsAdmin)
}

// ApproveTokenBinding accepts an App awaiting approval: its binding is
// approved, the flag cleared, and the App and its key activated, so its
// client authenticates within the binding push. The binding is approved
// first and the App activated after, so the App is never live while
// pending. It is all or nothing: if any step fails, the binding is pending
// again and the App inactive and flagged, so it stays in the approvals list.
// A SPIFFE ID needs userID to be an administrator
// (ErrSPIFFEApprovalNeedsAdmin), and so does a client that may use WAGs
// (ErrWAGApprovalNeedsAdmin); without one nothing changes. An identity that
// turns up while it runs is not approved: the approval fails
// (ErrIdentityAddedMeanwhile). An agent whose
// pending binding is gone is approved too (awaitsWithoutPendingBinding).
func (s *Service) ApproveTokenBinding(appID, userID uint) (*models.App, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	if pm, ok, err := s.pendingAgentMember(app); err != nil {
		return nil, err
	} else if ok {
		return s.approvePendingAgentMember(pm, app, userID)
	}
	if done, err := s.finishProjectAgentApproval(app, userID); err != nil || done {
		if err != nil {
			return nil, err
		}
		return s.GetAppByID(appID)
	}
	var approved []uint
	stillAwaits := false
	if err := s.DB.Transaction(func(tx *gorm.DB) error {
		stored, err := lockApp(tx, appID)
		if err != nil {
			return err
		}
		app.Metadata = stored.Metadata // its flags as they are now
		if stillAwaits, err = awaitsWithoutPendingBinding(tx, stored); err != nil {
			return err
		}
		approved, err = approvePendingBindings(tx, stored, userID)
		return err
	}); err != nil {
		return nil, err
	}
	if len(approved) == 0 && !stillAwaits {
		return nil, ErrTokenBindingNotPending
	}
	activated, err := s.activateApprovedTokenClient(context.Background(), appID, true, userID)
	if err != nil {
		// The binding first, so the client authenticates nothing, then the
		// App as it was: activation may have stopped after clearing the flag
		// or activating the App.
		if rerr := s.DB.Model(&models.AppTokenBinding{}).Where("id IN ? AND approval_status = ?", approved, models.TokenBindingApproved).
			Update("approval_status", models.TokenBindingPending).Error; rerr != nil {
			logger.Error(fmt.Sprintf("App %d could not be marked pending again after a failed approval: %v", appID, rerr))
		}
		inactive := false
		flags := map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue}
		if IsPortalAgentRegistered(app) {
			flags[PortalAgentRegisteredFlag] = portalAgentRegisteredValue
		}
		if _, _, rerr := s.setAppGovernanceState(appID, &inactive, flags,
			"Approval failed; still awaiting approval", tokenClientFlagSetter); rerr != nil {
			logger.Error(fmt.Sprintf("App %d could not be made inactive and flagged again after a failed approval: %v", appID, rerr))
		}
		return nil, fmt.Errorf("activating App %d: %w", appID, err)
	}
	s.emitTokenBindingChanged(appID, userID)
	return activated, nil
}

// activateApprovedTokenClient clears the pending flag and activates the
// App's key and, when activate is set, the App, for the approver userID, who
// is checked again (checkApproved).
func (s *Service) activateApprovedTokenClient(ctx context.Context, appID uint, activate bool, userID uint) (*models.App, error) {
	var active *bool
	if activate {
		t := true
		active = &t
	}
	app, _, err := s.setAppGovernanceStateAs(appID, active, map[string]string{TokenClientPendingApprovalFlag: ""}, "Approved", tokenClientFlagSetter, userID, checkApproved)
	if err != nil {
		return nil, err
	}
	if app.Credential.ID != 0 && !app.Credential.Active {
		if err := s.activateAppCredential(ctx, appID, false, approvesAnyAgent); err != nil {
			return nil, err
		}
		if app, err = s.GetAppByID(appID); err != nil {
			return nil, err
		}
	}
	return app, nil
}

// clearAwaitingApproval clears the awaiting-approval flag of an agent that is
// activated, in the transaction that does so: the activation approved its
// pending identities, or none was left to approve. From then on only its key
// awaits approval, as that of an agent with a generated key does, so rejecting
// it revokes it and never deletes it. app is as lockApp reads it in tx.
func clearAwaitingApproval(tx *gorm.DB, app *models.App) error {
	if !app.IsAgent() || !tokenClientFlagged(app) {
		return nil
	}
	for flag := range clearPortalAgentRegistered(map[string]string{TokenClientPendingApprovalFlag: ""}) {
		writeGovernanceFlag(app, flag, "", "Activated", tokenClientFlagSetter)
	}
	return saveGovernanceFlags(tx, app)
}

// finishApprovalOnActivation is SetAppActive's: an approver may accept an
// App awaiting approval by activating it in the Apps UI. approved are the
// bindings that approved, with the activation.
func (s *Service) finishApprovalOnActivation(ctx context.Context, app *models.App, approved []uint, userID uint) {
	appID := app.ID
	if len(approved) == 0 {
		return
	}
	logger.Info(fmt.Sprintf("App %d was activated while awaiting approval; its token binding is approved", appID))
	if _, err := s.activateApprovedTokenClient(ctx, appID, false, userID); err != nil {
		logger.Error(fmt.Sprintf("App %d was approved by activation, but its key could not be activated: %v", appID, err))
	}
	s.emitTokenBindingChanged(appID, userID)
}

// RejectTokenBinding refuses an App awaiting approval of its identity:
// it is deleted, with its bindings. So is an agent whose pending binding is
// gone (awaitsWithoutPendingBinding). An agent provisioned from a WAG is
// kept instead, revoked (rejectWAGAgent).
func (s *Service) RejectTokenBinding(appID, userID uint) error {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return err
	}
	if pm, ok, err := s.pendingAgentMember(app); err != nil {
		return err
	} else if ok {
		return s.rejectPendingAgentMember(pm, appID, userID)
	}
	if done, err := s.finishProjectAgentRejection(app, userID); err != nil || done {
		return err
	}
	deleted, err := s.deleteAppIf(context.Background(), appID, true, false, func(tx *gorm.DB, app *models.App) error {
		if err := refuseRejection(tx, app); err != nil {
			return err
		}
		if app.ManagedByProject {
			return nil // its project decides: the deletion is refused
		}
		var wag int64
		if err := approvalBindings(tx, app).Where("origin = ? AND approval_status = ?", models.TokenBindingOriginWAG, models.TokenBindingPending).
			Count(&wag).Error; err != nil {
			return err
		}
		if wag > 0 {
			return errKeepRejected
		}
		return nil
	})
	if errors.Is(err, errKeepRejected) {
		return s.rejectWAGAgent(app, userID)
	}
	if deleted {
		s.emitTokenBindingChanged(appID, userID)
	}
	return err
}

// errKeepRejected stops the deletion of a rejected App that is to be kept
// (rejectWAGAgent).
var errKeepRejected = errors.New("the rejected agent is kept")

// rejectWAGAgent rejects an agent outside a project that was provisioned from
// a Workload Authorization Grant: in one transaction its binding is rejected,
// the agent revoked, its key switched off and the awaiting-approval flag
// cleared. The binding stays, so the client is refused and not provisioned
// again, until the binding, or the App, is removed.
func (s *Service) rejectWAGAgent(app *models.App, userID uint) error {
	appID, previous := app.ID, ""
	if err := s.changeAppKey(appID, func(tx *gorm.DB, app *models.App, key *models.Credential) (_ *appKeyState, err error) {
		if err := refuseRejection(tx, app); err != nil {
			return nil, err
		}
		if err := approvalBindings(tx, app).Where("approval_status = ?", models.TokenBindingPending).
			Update("approval_status", models.TokenBindingRejected).Error; err != nil {
			return nil, err
		}
		if previous, err = writeAgentStatus(tx, app, models.AgentStatusRevoked, true); err != nil {
			return nil, err
		}
		for flag, value := range clearPortalAgentRegistered(map[string]string{TokenClientPendingApprovalFlag: ""}) {
			writeGovernanceFlag(app, flag, value, "Rejected", tokenClientFlagSetter)
		}
		if err := saveGovernanceFlags(tx, app); err != nil {
			return nil, err
		}
		if key != nil && key.Active {
			return &appKeyState{reason: models.CredentialSuspendedAgent}, nil
		}
		return nil, nil
	}); err != nil {
		return err
	}
	s.auditAgentStatus(context.Background(), appID, previous, models.AgentStatusRevoked, userID, false)
	defer s.syncAppMCPGrants(appID)
	err := s.afterAppKeyChange(app, true)
	stored, lerr := s.GetAppByID(appID)
	if lerr == nil && s.SystemEvents != nil {
		s.SystemEvents.EmitAppUpdated(stored, appID, userID)
	}
	s.emitTokenBindingChanged(appID, userID)
	if err = errors.Join(err, lerr); err != nil {
		return fmt.Errorf("App %d was rejected, but not everything that follows from it was done: %w", appID, err)
	}
	return nil
}

// refuseRejection refuses rejecting an App that awaits no approval
// (ErrTokenBindingNotPending), and an agent that is in use already, though a
// binding is still pending (ErrAgentInUse): one that is served, or would be if
// its owner were not disabled. Someone approved that one too, and a rejection
// would delete it for good. A suspended or revoked agent whose binding is still
// pending was never approved, so it can be rejected. app is as lockApp reads it
// in tx.
func refuseRejection(tx *gorm.DB, app *models.App) error {
	var pending int64
	if err := approvalBindings(tx, app).Where("approval_status = ?", models.TokenBindingPending).Count(&pending).Error; err != nil {
		return err
	}
	if pending == 0 {
		if awaits, err := awaitsWithoutPendingBinding(tx, app); err != nil {
			return err
		} else if !awaits {
			return ErrTokenBindingNotPending
		}
	}
	if !app.IsAgent() || app.ManagedByProject {
		return nil // refuseAppDeletion refuses a project's, in use or not
	}
	off, err := appNotServed(tx, app.ID)
	if err != nil {
		return err
	}
	if off == "" || off == AppOwnerDisabled {
		return ErrAgentInUse
	}
	return nil
}

// pendingAgentMember reports whether app is a pending agent member's App
// (held by its project), with the projects service that holds it.
func (s *Service) pendingAgentMember(app *models.App) (projects.PendingAgentMembers, bool, error) {
	if !app.ManagedByProject || !app.IsAgent() {
		return nil, false, nil
	}
	// A project-managed agent App needs the projects service to tell
	// whether it awaits approval: without it, fail closed rather than
	// treat it as a plain App.
	pm, err := projects.PendingAgentMembersOf(s.ProjectsService())
	if err != nil {
		return nil, false, fmt.Errorf("App %d is a project's agent: %w", app.ID, err)
	}
	ok, err := pm.PendingAgentApp(context.Background(), app.ID)
	if err != nil {
		return nil, false, err
	}
	return pm, ok, nil
}

// approvePendingAgentMember approves an agent member awaiting approval.
// The projects service claims it (one approval or rejection wins; another
// gets a conflict), approves its binding and makes it active, then
// switches its key on; if that fails it is put back to awaiting approval.
// One left part way by a crash is finished by approving it again once its
// claim has lapsed. If clearing the awaiting-approval flag fails, that is
// reported and approving again clears it (finishProjectAgentApproval).
func (s *Service) approvePendingAgentMember(pm projects.PendingAgentMembers, app *models.App, userID uint) (*models.App, error) {
	// Before anything is claimed. This cannot be the last word: provisioning
	// may write the binding after it. The projects service is to check the
	// binding it approves, in its transaction (RequireWAGApprover).
	clients, _, err := bindingsToApprove(s.DB, app)
	if err != nil {
		return nil, err
	}
	if err := RequireWAGApprover(s.DB, app, clients, userID); err != nil {
		return nil, err
	}
	appID := app.ID
	if err := pm.ApprovePendingAgentMember(projects.WithApprover(audit.WithActingUser(context.Background(), userID), userID), appID); err != nil {
		return nil, fmt.Errorf("approving the agent member of App %d: %w", appID, err)
	}
	_, _, err = s.SetAppGovernanceState(appID, nil, map[string]string{TokenClientPendingApprovalFlag: ""}, "Approved", tokenClientFlagSetter)
	s.emitTokenBindingChanged(appID, userID)
	if err != nil {
		return nil, fmt.Errorf("App %d was approved, but its awaiting-approval flag could not be cleared (approving it again clears it): %w", appID, err)
	}
	return s.GetAppByID(appID)
}

// identityDecided reports whether the identity a project agent was held for
// is in status: its token client or, registered in the portal without one,
// its SPIFFE IDs. A generated key needs no binding: the key and the agent
// themselves, which the callers check, say what was decided. An approval
// needs the registration to be complete; a rejection does not.
func (s *Service) identityDecided(app *models.App, status string) (bool, error) {
	var statuses []string
	if err := approvalBindings(s.DB, app).Pluck("approval_status", &statuses).Error; err != nil {
		return false, err
	}
	if len(statuses) == 0 {
		return status == models.TokenBindingRejected || IsPortalAgentRegistered(app), nil
	}
	return !slices.ContainsFunc(statuses, func(s string) bool { return s != status }), nil
}

// finishProjectAgentApproval finishes an agent member approval that
// stopped after the member and its key were made active but before the
// awaiting-approval flag was cleared (a crash): the binding, if it has one,
// is approved, the key on, the agent active and the App still flagged. The flag is
// cleared and the edges told; true when that was the case. A completed
// approval (no flag) is not touched, and neither is one whose key or
// agent is not on (the caller then answers ErrTokenBindingNotPending).
func (s *Service) finishProjectAgentApproval(app *models.App, userID uint) (bool, error) {
	if !app.ManagedByProject || !app.IsAgent() || !tokenClientFlagged(app) {
		return false, nil
	}
	if !app.Credential.Active || app.AgentStatus != models.AgentStatusActive {
		return false, nil
	}
	approved, err := s.identityDecided(app, models.TokenBindingApproved)
	if err != nil || !approved {
		return false, err
	}
	if _, _, err := s.SetAppGovernanceState(app.ID, nil, map[string]string{TokenClientPendingApprovalFlag: ""}, "Approved", tokenClientFlagSetter); err != nil {
		return false, err
	}
	logger.Info(fmt.Sprintf("App %d: finished an agent member approval that stopped before its flag was cleared", app.ID))
	s.emitTokenBindingChanged(app.ID, userID)
	return true, nil
}

// finishProjectAgentRejection finishes a project agent member's rejection
// that stopped after it was stored and its App revoked, but before the
// awaiting-approval flag was cleared (rejectPendingAgentMember reported
// that failure): the binding, if it has one, is rejected, the agent revoked, its key off and
// the App still flagged. The flag is cleared and the edges told; true when
// that was the case.
func (s *Service) finishProjectAgentRejection(app *models.App, userID uint) (bool, error) {
	if !app.ManagedByProject || !app.IsAgent() || !tokenClientFlagged(app) {
		return false, nil
	}
	if app.Credential.Active || app.AgentStatus != models.AgentStatusRevoked {
		return false, nil
	}
	rejected, err := s.identityDecided(app, models.TokenBindingRejected)
	if err != nil || !rejected {
		return false, err
	}
	if _, _, err := s.SetAppGovernanceState(app.ID, nil, map[string]string{TokenClientPendingApprovalFlag: ""}, "Rejected", tokenClientFlagSetter); err != nil {
		return false, err
	}
	logger.Info(fmt.Sprintf("App %d: finished an agent member rejection that stopped before its flag was cleared", app.ID))
	s.emitTokenBindingChanged(app.ID, userID)
	return true, nil
}

// tokenClientFlagged reports whether the App carries the awaiting-approval
// flag.
func tokenClientFlagged(app *models.App) bool {
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	_, ok := flags[TokenClientPendingApprovalFlag]
	return ok
}

// rejectPendingAgentMember rejects a pending agent member: the projects
// service removes the membership and keeps the binding as rejected (one
// transaction), then revokes its App, so the client is refused and not
// provisioned again. If the revocation failed, the member is still listed
// as awaiting approval, and rejecting it again retries the revocation;
// the flag is cleared once it succeeded. If clearing the flag fails, that
// is reported and rejecting again clears it (finishProjectAgentRejection).
// Removing the rejected binding (DELETE
// /apps/{id}/token-binding) lets the client be provisioned anew, as a new
// pending agent member; the revoked App stays with the project's history.
func (s *Service) rejectPendingAgentMember(pm projects.PendingAgentMembers, appID, userID uint) error {
	if err := pm.RejectPendingAgentMember(audit.WithActingUser(context.Background(), userID), appID); err != nil {
		return err
	}
	_, _, err := s.SetAppGovernanceState(appID, nil, map[string]string{TokenClientPendingApprovalFlag: ""}, "Rejected", tokenClientFlagSetter)
	s.emitTokenBindingChanged(appID, userID)
	if err != nil {
		return fmt.Errorf("App %d was rejected, but its awaiting-approval flag could not be cleared (rejecting it again clears it): %w", appID, err)
	}
	return nil
}

func (s *Service) emitTokenBindingChanged(appID, userID uint) {
	if s.SystemEvents != nil {
		s.SystemEvents.EmitTokenBindingChanged(appID, userID)
	}
}

// NotifyAdmins notifies the administrators, once per notificationID.
func (s *Service) NotifyAdmins(notificationID, title, content string, opts NotifyOptions) error {
	if s.NotificationService == nil {
		return nil
	}
	return s.NotificationService.NotifyWithOptions(notificationID, title, content, models.NotifyAdmins, opts)
}
