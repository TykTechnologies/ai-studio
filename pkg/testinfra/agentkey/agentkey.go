// Package agentkey switches on the key of an agent that awaits approval, for
// tests that start from an approved agent. It does not import services, so the
// tests of that package use it too.
package agentkey

import "github.com/TykTechnologies/midsommar/v2/models"

// Activator is the part of *services.Service that Approve uses; A is
// services.AgentApprover.
type Activator[A ~func(*models.App) bool] interface {
	ActivateAppCredentialFor(appID uint, mayApprove A) error
}

// Approve switches on the key of the App appID as a caller who may approve
// every agent. A test of what ordinary callers get uses
// Service.ActivateAppCredential, which approves none.
func Approve[A ~func(*models.App) bool](s Activator[A], appID uint) error {
	return s.ActivateAppCredentialFor(appID, func(*models.App) bool { return true })
}
