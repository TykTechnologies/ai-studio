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
)

// Approval of Apps auto-provisioned for a token client (TAS-51). An App
// provisioned while approval is required is created inactive, flagged
// TokenClientPendingApprovalFlag, and its binding is pending: its client
// authenticates nothing until an approver accepts it (ApproveTokenBinding,
// or activating the App: SetAppActive) or rejects it (RejectTokenBinding,
// which deletes it).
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

// approvalBindings are the App's bindings its approval decides about: its
// token client and, for an agent registered in the portal without one, its
// SPIFFE IDs (with a token client an administrator gave it meanwhile, both).
// Its other bindings are left alone.
func approvalBindings(db *gorm.DB, app *models.App) *gorm.DB {
	kinds := []string{models.AppBindingTokenClient}
	if IsPortalAgentRegistered(app) {
		kinds = append(kinds, models.AppBindingSPIFFE)
	}
	return db.Model(&models.AppTokenBinding{}).Where("app_id = ? AND kind IN ?", app.ID, kinds)
}

// approvePendingBindings approves the App's pending bindings
// (approvalBindings) for userID and returns their ids, for a failed approval
// to put back; none when nothing was pending, or another approval took them.
// A SPIFFE ID needs an administrator (ApproveSPIFFEBindings). tx is a
// transaction that holds the App's row; the caller rolls it back on an error,
// so either all are approved or none.
func approvePendingBindings(tx *gorm.DB, app *models.App, userID uint) ([]uint, error) {
	var pending []models.AppTokenBinding
	if err := approvalBindings(tx, app).Where("approval_status = ?", models.TokenBindingPending).Select("id", "kind").Find(&pending).Error; err != nil {
		return nil, err
	}
	var clients, spiffe []uint
	for _, b := range pending {
		if b.Kind == models.AppBindingSPIFFE {
			spiffe = append(spiffe, b.ID)
		} else {
			clients = append(clients, b.ID)
		}
	}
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

// awaitsWithoutPendingBinding reports whether app is an agent outside a
// project that still awaits its approval although no binding of it is pending:
// the pending one was removed or replaced, or an approval stopped halfway. It
// is flagged and awaits approval by the shared rule
// (models.AgentsAwaitingApproval), so it is still approved or rejected
// (znqr.641). The flag alone is not enough: activating the App and its key can
// leave it on an agent that serves. app is as lockApp reads it in tx.
func awaitsWithoutPendingBinding(tx *gorm.DB, app *models.App) (bool, error) {
	if app.ManagedByProject || !tokenClientFlagged(app) {
		return false, nil
	}
	awaiting, err := models.AgentsAwaitingApproval(tx, []models.App{*app})
	return awaiting[app.ID], err
}

// CheckAppActivation answers ErrSPIFFEApprovalNeedsAdmin when activating the
// App would approve a pending SPIFFE ID and userID is no administrator, for a
// caller that writes something else before SetAppActive, which refuses it
// too.
func (s *Service) CheckAppActivation(app *models.App, userID uint) error {
	if app.IsActive || !IsPortalAgentRegistered(app) {
		return nil
	}
	var n int64
	if err := approvalBindings(s.DB, app).Where("kind = ? AND approval_status = ?", models.AppBindingSPIFFE, models.TokenBindingPending).
		Count(&n).Error; err != nil || n == 0 {
		return err
	}
	return requireSPIFFEApprover(s.DB, userID)
}

// ApproveTokenBinding accepts an App awaiting approval: its binding is
// approved, the flag cleared, and the App and its key activated, so its
// client authenticates within the binding push. The binding is approved
// first and the App activated after, so the App is never live while
// pending. It is all or nothing: if any step fails, the binding is pending
// again and the App inactive and flagged, so it stays in the approvals list.
// A SPIFFE ID needs userID to be an administrator
// (ErrSPIFFEApprovalNeedsAdmin); without one nothing changes. An agent whose
// pending binding is gone is approved too (awaitsWithoutPendingBinding).
func (s *Service) ApproveTokenBinding(appID, userID uint) (*models.App, error) {
	app, err := s.GetAppByID(appID)
	if err != nil {
		return nil, err
	}
	if pm, ok, err := s.pendingAgentMember(app); err != nil {
		return nil, err
	} else if ok {
		return s.approvePendingAgentMember(pm, appID, userID)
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
	activated, err := s.activateApprovedTokenClient(context.Background(), appID, true)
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
// App's key and, when activate is set, the App.
func (s *Service) activateApprovedTokenClient(ctx context.Context, appID uint, activate bool) (*models.App, error) {
	var active *bool
	if activate {
		t := true
		active = &t
	}
	app, _, err := s.SetAppGovernanceState(appID, active, map[string]string{TokenClientPendingApprovalFlag: ""}, "Approved", tokenClientFlagSetter)
	if err != nil {
		return nil, err
	}
	// Being rejected at the same time: its key may be deleted already.
	if app.IsAgent() && app.AgentStatus == models.AgentStatusRevoked {
		return nil, models.ErrAgentRevoked
	}
	if app.Credential.ID != 0 && !app.Credential.Active {
		if err := s.activateAppCredential(ctx, appID, false); err != nil {
			return nil, err
		}
		if app, err = s.GetAppByID(appID); err != nil {
			return nil, err
		}
	}
	return app, nil
}

// finishApprovalOnActivation is SetAppActive's: an approver may accept an
// App awaiting approval by activating it in the Apps UI. approved are the
// bindings that approved, with the activation.
func (s *Service) finishApprovalOnActivation(ctx context.Context, app *models.App, approved []uint, userID uint) {
	appID := app.ID
	if len(approved) == 0 {
		// Its pending SPIFFE ID was deleted: live now, it awaits nothing.
		if IsPortalAgentRegistered(app) {
			if _, _, err := s.SetAppGovernanceState(appID, nil, map[string]string{TokenClientPendingApprovalFlag: ""}, "Activated", tokenClientFlagSetter); err != nil {
				logger.Error(fmt.Sprintf("App %d was activated, but its awaiting-approval flag could not be cleared: %v", appID, err))
			}
		}
		return
	}
	logger.Info(fmt.Sprintf("App %d was activated while awaiting approval; its token binding is approved", appID))
	if _, err := s.activateApprovedTokenClient(ctx, appID, false); err != nil {
		logger.Error(fmt.Sprintf("App %d was approved by activation, but its key could not be activated: %v", appID, err))
	}
	s.emitTokenBindingChanged(appID, userID)
}

// RejectTokenBinding refuses an App awaiting approval of its identity:
// it is deleted, with its bindings. So is an agent whose pending binding is
// gone (awaitsWithoutPendingBinding).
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
	held, err := s.holdForRejection(appID)
	if err != nil {
		return err
	}
	if err := s.DeleteApp(appID); err != nil {
		if held != "" {
			// Not deleted: it awaits a decision again.
			if rerr := s.DB.Model(&models.App{}).Where("id = ? AND agent_status = ?", appID, models.AgentStatusRevoked).
				Update("agent_status", held).Error; rerr != nil {
				logger.Error(fmt.Sprintf("App %d could not be rejected, and its agent is left revoked: %v", appID, rerr))
			}
		}
		return err
	}
	s.emitTokenBindingChanged(appID, userID)
	return nil
}

// holdForRejection decides, with the App's row locked, that the App may be
// rejected: ErrTokenBindingNotPending if it awaits no approval, or is an agent
// that serves already (its App and key are on), whatever is still pending. An
// agent is revoked in the same transaction, so no approval or activation that
// comes before the deletion makes it serve; its status until then is
// returned, for a deletion that fails.
func (s *Service) holdForRejection(appID uint) (held string, err error) {
	err = s.DB.Transaction(func(tx *gorm.DB) error {
		app, err := lockApp(tx, appID)
		if err != nil {
			return err
		}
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
		if !app.IsAgent() {
			return nil
		}
		var live int64
		keysOn := tx.Model(&models.Credential{}).Select("id").Where("active = ?", true)
		if err := tx.Model(&models.App{}).Where("id = ? AND is_active = ? AND credential_id IN (?)", appID, true, keysOn).
			Count(&live).Error; err != nil {
			return err
		}
		if live > 0 {
			return ErrTokenBindingNotPending
		}
		if app.AgentStatus == models.AgentStatusRevoked {
			return nil
		}
		held = app.AgentStatus
		return models.SetAgentStatus(tx, appID, models.AgentStatusRevoked)
	})
	return held, err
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
func (s *Service) approvePendingAgentMember(pm projects.PendingAgentMembers, appID, userID uint) (*models.App, error) {
	if err := pm.ApprovePendingAgentMember(projects.WithApprover(audit.WithActingUser(context.Background(), userID), userID), appID); err != nil {
		return nil, fmt.Errorf("approving the agent member of App %d: %w", appID, err)
	}
	_, _, err := s.SetAppGovernanceState(appID, nil, map[string]string{TokenClientPendingApprovalFlag: ""}, "Approved", tokenClientFlagSetter)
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
