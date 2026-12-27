package services

import (
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ErrAgentSuspended refuses switching a suspended agent's key on by hand:
// the key follows the agent's status.
var ErrAgentSuspended = errors.New("this agent is suspended, so its key stays off: resume the agent instead")

// errNoAppCredential refuses switching the key of an App without one.
var errNoAppCredential = errors.New("no credential associated with this app")

// refuseInactiveAgentKey refuses switching on the key of an agent that is
// not active (models.ErrAgentRevoked, ErrAgentSuspended; both 409). app is
// read under its lock (lockApp), so the status cannot change before the
// key is written.
func refuseInactiveAgentKey(app *models.App) error {
	switch {
	case app == nil || app.AgentUsable():
		return nil
	case app.AgentStatus == models.AgentStatusRevoked:
		return models.ErrAgentRevoked
	}
	return ErrAgentSuspended
}

// ErrAgentKeyNeedsPublish refuses switching on the key of an agent that awaits
// approval for a caller who may not approve it.
var ErrAgentKeyNeedsPublish = errors.New("this agent awaits approval, and switching its key on approves it")

// errAgentApprovalUnknown refuses switching on an agent's key when it cannot
// be read whether that would approve the agent.
var errAgentApprovalUnknown = errors.New("it could not be read whether this agent awaits approval, so its key was not switched on: try again")

// AgentApprover reports whether a caller may approve the agent app. It is asked
// with the App as it is stored under its lock, inside a transaction, so it
// compares what is known already and reads nothing. nil approves no agent.
type AgentApprover func(app *models.App) bool

// approvesAnyAgent is the AgentApprover of a caller that acts for no user, or
// whose permission to approve is established.
func approvesAnyAgent(*models.App) bool { return true }

// refuseUnapprovedAgentKey refuses switching on key when that would approve
// app and mayApprove does not allow it (ErrAgentKeyNeedsPublish). app and key
// are read under their locks in tx, so an agent suspended and resumed meanwhile
// is still found to await approval. A key that is on already approves nothing.
func refuseUnapprovedAgentKey(tx *gorm.DB, app *models.App, key *models.Credential, mayApprove AgentApprover) error {
	if app == nil || key.Active || (mayApprove != nil && mayApprove(app)) {
		return nil
	}
	awaiting, err := models.AgentsAwaitingApproval(tx, []models.App{*app})
	if err != nil {
		logger.Error(fmt.Sprintf("App %d: whether it awaits approval could not be read: %v", app.ID, err))
		return errAgentApprovalUnknown
	}
	if awaiting[app.ID] {
		return ErrAgentKeyNeedsPublish
	}
	return nil
}

// lockCredentialApp locks the App whose key is credentialID, or returns nil
// when no App has it (a personal key). Take it before the credential's own
// lock, as changeAppKey does.
func lockCredentialApp(tx *gorm.DB, credentialID uint) (*models.App, error) {
	if tx.Dialector.Name() != "postgres" {
		// SQLite: write before the first read, as lockApp does.
		if err := tx.Exec("UPDATE apps SET id = id WHERE credential_id = ?", credentialID).Error; err != nil {
			return nil, err
		}
	}
	var ids []uint
	if err := tx.Model(&models.App{}).Where("credential_id = ?", credentialID).Limit(1).Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return lockApp(tx, ids[0])
}

// appKeyState is what changeAppKey leaves an App's key in: on, or off for a
// reason (Credential.SuspendedReason).
type appKeyState struct {
	active bool
	reason string
}

// changeAppKey changes an App's key, and what goes with it, in one
// transaction with the App's row locked: all of it is stored or none, and
// concurrent changes are ordered. decide sees the App as lockApp reads it
// and the stored key (nil when the App has none), may write in tx, and
// returns the key's new state, or nil to leave the key. It sets
// app.AgentStatus when it changes the status: a key is never switched on
// for an agent that is not active. Side effects follow the commit
// (afterAppKeyChange).
func (s *Service) changeAppKey(appID uint, decide func(tx *gorm.DB, app *models.App, key *models.Credential) (*appKeyState, error)) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		app, err := lockApp(tx, appID)
		if err != nil {
			return err
		}
		var key *models.Credential
		if app.CredentialID != 0 {
			var stored models.Credential
			err := lockCredential(tx).Select("id", "active", "suspended_reason").First(&stored, app.CredentialID).Error
			switch {
			case err == nil:
				key = &stored
			case !errors.Is(err, gorm.ErrRecordNotFound):
				return err
			}
		}
		next, err := decide(tx, app, key)
		if err != nil || next == nil || key == nil {
			return err
		}
		if next.active {
			if err := refuseInactiveAgentKey(app); err != nil {
				return err
			}
		}
		return tx.Model(&models.Credential{}).Where("id = ?", key.ID).
			Updates(map[string]interface{}{"active": next.active, "suspended_reason": next.reason}).Error
	})
}

// afterAppKeyChange tells the edges about an App's key once the change is
// committed: they read the stored state, so whichever of two concurrent
// changes comes last leaves them with it. A key switched off (off) also
// ends the App's MCP OAuth tokens. It does no harm when repeated. The
// callers have the Tyk MCP integration follow last (syncAppMCPGrants, which
// reads the stored state too): Tyk may be slow or not answer, and nothing
// else waits for it.
func (s *Service) afterAppKeyChange(app *models.App, off bool) error {
	s.appCredentialChanged(app)
	if !off {
		return nil
	}
	return s.revokeCredentialOAuthGrants(app.CredentialID)
}
