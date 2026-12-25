package services

import (
	"context"
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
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

// setTokenBindingStatus moves an App's token_client binding from one
// approval status to another; false when it was not in from (or there is
// none). The App's other bindings are left alone.
func (s *Service) setTokenBindingStatus(appID uint, from, to string) (bool, error) {
	res := s.DB.Model(&models.AppTokenBinding{}).
		Where("app_id = ? AND kind = ? AND approval_status = ?", appID, models.AppBindingTokenClient, from).
		Update("approval_status", to)
	return res.RowsAffected > 0, res.Error
}

// ApproveTokenBinding accepts an App awaiting approval: its binding is
// approved, the flag cleared, and the App and its key activated, so its
// client authenticates within the binding push. The binding is approved
// first and the App activated after, so the App is never live while
// pending. It is all or nothing: if any step fails, the binding is pending
// again and the App inactive and flagged, so it stays in the approvals list.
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
	moved, err := s.setTokenBindingStatus(appID, models.TokenBindingPending, models.TokenBindingApproved)
	if err != nil {
		return nil, err
	}
	if !moved {
		return nil, ErrTokenBindingNotPending
	}
	app, err = s.activateApprovedTokenClient(context.Background(), appID, true)
	if err != nil {
		// The binding first, so the client authenticates nothing, then the
		// App as it was: activation may have stopped after clearing the flag
		// or activating the App.
		if _, rerr := s.setTokenBindingStatus(appID, models.TokenBindingApproved, models.TokenBindingPending); rerr != nil {
			logger.Error(fmt.Sprintf("App %d could not be marked pending again after a failed approval: %v", appID, rerr))
		}
		inactive := false
		if _, _, rerr := s.SetAppGovernanceState(appID, &inactive,
			map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue},
			"Approval failed; still awaiting approval", tokenClientFlagSetter); rerr != nil {
			logger.Error(fmt.Sprintf("App %d could not be made inactive and flagged again after a failed approval: %v", appID, rerr))
		}
		return nil, fmt.Errorf("activating App %d: %w", appID, err)
	}
	s.emitTokenBindingChanged(appID, userID)
	return app, nil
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

// approveTokenBindingOnActivation is SetAppActive's: an approver may accept
// an App awaiting approval by activating it in the Apps UI.
func (s *Service) approveTokenBindingOnActivation(ctx context.Context, appID, userID uint) {
	moved, err := s.setTokenBindingStatus(appID, models.TokenBindingPending, models.TokenBindingApproved)
	if err != nil {
		logger.Error(fmt.Sprintf("App %d was activated, but its token binding could not be approved: %v", appID, err))
		return
	}
	if !moved {
		return
	}
	logger.Info(fmt.Sprintf("App %d was activated while awaiting approval; its token binding is approved", appID))
	if _, err := s.activateApprovedTokenClient(ctx, appID, false); err != nil {
		logger.Error(fmt.Sprintf("App %d was approved by activation, but its key could not be activated: %v", appID, err))
	}
	s.emitTokenBindingChanged(appID, userID)
}

// RejectTokenBinding refuses an App awaiting approval of its token client:
// it is deleted, with its bindings.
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
	var b models.AppTokenBinding
	err = s.DB.Where("app_id = ? AND kind = ? AND approval_status = ?", appID, models.AppBindingTokenClient, models.TokenBindingPending).First(&b).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrTokenBindingNotPending
	}
	if err != nil {
		return err
	}
	if err := s.DeleteApp(appID); err != nil {
		return err
	}
	s.emitTokenBindingChanged(appID, userID)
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
func (s *Service) approvePendingAgentMember(pm projects.PendingAgentMembers, appID, userID uint) (*models.App, error) {
	if err := pm.ApprovePendingAgentMember(projects.WithApprover(context.Background(), userID), appID); err != nil {
		return nil, fmt.Errorf("approving the agent member of App %d: %w", appID, err)
	}
	_, _, err := s.SetAppGovernanceState(appID, nil, map[string]string{TokenClientPendingApprovalFlag: ""}, "Approved", tokenClientFlagSetter)
	s.emitTokenBindingChanged(appID, userID)
	if err != nil {
		return nil, fmt.Errorf("App %d was approved, but its awaiting-approval flag could not be cleared (approving it again clears it): %w", appID, err)
	}
	return s.GetAppByID(appID)
}

// hasTokenBindingStatus reports whether the App's token_client binding is
// in status.
func (s *Service) hasTokenBindingStatus(appID uint, status string) (bool, error) {
	var n int64
	err := s.DB.Model(&models.AppTokenBinding{}).
		Where("app_id = ? AND kind = ? AND approval_status = ?", appID, models.AppBindingTokenClient, status).Count(&n).Error
	return n > 0, err
}

// finishProjectAgentApproval finishes an agent member approval that
// stopped after the member and its key were made active but before the
// awaiting-approval flag was cleared (a crash): the binding is approved,
// the key on, the agent active and the App still flagged. The flag is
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
	approved, err := s.hasTokenBindingStatus(app.ID, models.TokenBindingApproved)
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
// that failure): the binding is rejected, the agent revoked, its key off and
// the App still flagged. The flag is cleared and the edges told; true when
// that was the case.
func (s *Service) finishProjectAgentRejection(app *models.App, userID uint) (bool, error) {
	if !app.ManagedByProject || !app.IsAgent() || !tokenClientFlagged(app) {
		return false, nil
	}
	if app.Credential.Active || app.AgentStatus != models.AgentStatusRevoked {
		return false, nil
	}
	rejected, err := s.hasTokenBindingStatus(app.ID, models.TokenBindingRejected)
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
	if err := pm.RejectPendingAgentMember(context.Background(), appID); err != nil {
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
