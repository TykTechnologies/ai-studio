package services

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// CreateCredential creates a new credential
func (s *Service) CreateCredential() (*models.Credential, error) {
	credential, err := models.NewCredential()
	if err != nil {
		return nil, err
	}

	if err := credential.Create(s.DB); err != nil {
		return nil, err
	}
	// An edge may hold a refusal for this key: it drops it.
	s.credentialChanged(credential)

	return credential, nil
}

// GetCredentialByID retrieves a credential by its ID
func (s *Service) GetCredentialByID(id uint) (*models.Credential, error) {
	credential := &models.Credential{}
	if err := credential.Get(s.DB, id); err != nil {
		return nil, err
	}
	return credential, nil
}

// GetCredentialByKeyID retrieves a credential by its KeyID
func (s *Service) GetCredentialByKeyID(keyID string) (*models.Credential, error) {
	credential := &models.Credential{}
	if err := credential.GetByKeyID(s.DB, keyID); err != nil {
		return nil, err
	}
	return credential, nil
}

func (s *Service) GetCredentialBySecret(secret string) (*models.Credential, error) {
	credential := &models.Credential{}
	if err := credential.GetBySecret(s.DB, secret); err != nil {
		return nil, err
	}
	return credential, nil
}

// rotateCredential saves a credential with a new secret, which replaces the
// old key at once: edges are told about the old one (as deleted) as well as
// the new one, and its OAuth grants end.
//
// The old secret is read and replaced in one transaction, with the App's row
// and then the credential's locked, as every change of a key takes them, so
// the old key the event names is the one this write replaced. The switch and
// its reason stay as they are stored: the key may have been switched off since
// the caller read it. ActivateCredential and DeactivateCredential switch it.
func (s *Service) rotateCredential(credential *models.Credential) error {
	var replaced *eventbridge.CredentialChanged
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockCredentialApp(tx, credential.ID); err != nil {
			return err
		}
		stored := &models.Credential{}
		if err := lockCredential(tx).First(stored, credential.ID).Error; err != nil {
			return err
		}
		credential.Active, credential.SuspendedReason = stored.Active, stored.SuspendedReason
		if stored.Secret != credential.Secret {
			if change, ok := credentialChange(stored); ok {
				replaced = &change
			}
		}
		return credential.Update(tx)
	})
	if err != nil {
		return err
	}
	// A new secret changes no MCP access. The access of a key that is off is
	// synced again, as its OAuth grants are ended again below.
	if !credential.Active {
		defer s.syncMCPGrantsOfCredential(credential.ID)
	}
	if replaced != nil {
		s.publishCredentialChanged(*replaced)
	}
	s.credentialChanged(credential)
	return s.revokeCredentialOAuthGrants(credential.ID)
}

// DeleteCredential deletes a credential. The edges' hash is of the secret:
// it is taken from the row in the transaction that deletes it.
//
// A member App's key goes with the App, which only its project removes:
// refused (projects.ErrManagedByProject) here.
func (s *Service) DeleteCredential(id uint) error {
	if err := s.refuseMemberCredential(id); err != nil {
		return err
	}
	defer s.syncMCPGrantsOfCredential(id)
	return s.deleteCredential(id)
}

// deleteCredential leaves the sync of the MCP grants to the caller.
func (s *Service) deleteCredential(id uint) error {
	var change *eventbridge.CredentialChanged
	err := s.DB.Transaction(func(tx *gorm.DB) (err error) {
		change, err = deleteCredentialRow(tx, id)
		return err
	})
	if err != nil {
		return err
	}
	if change != nil {
		s.publishCredentialChanged(*change)
	}
	return s.revokeCredentialOAuthGrants(id)
}

// deleteCredentialRow deletes a credential in tx. It returns the
// credential.changed to raise after the commit, or nil.
func deleteCredentialRow(tx *gorm.DB, id uint) (*eventbridge.CredentialChanged, error) {
	credential := &models.Credential{}
	if err := lockCredential(tx).First(credential, id).Error; err != nil {
		return nil, err
	}
	if err := credential.Delete(tx); err != nil {
		return nil, err
	}
	if change, ok := credentialChange(credential); ok {
		return &change, nil
	}
	return nil, nil
}

// ActivateCredential activates a credential (not a member App's: its key
// follows its membership; nor an agent's that is not active:
// ErrAgentSuspended, models.ErrAgentRevoked).
//
// It approves no agent: the key of one that awaits approval stays off
// (ErrAgentKeyNeedsPublish). A caller that may approve agents uses
// ActivateCredentialFor.
func (s *Service) ActivateCredential(id uint) error {
	return s.ActivateCredentialFor(id, nil)
}

// ActivateCredentialFor is ActivateCredential for a caller that may approve
// the agents mayApprove allows (else ErrAgentKeyNeedsPublish).
func (s *Service) ActivateCredentialFor(id uint, mayApprove AgentApprover) error {
	if err := s.refuseMemberCredential(id); err != nil {
		return err
	}
	if err := s.switchCredential(id, true, mayApprove); err != nil {
		return err
	}
	s.syncMCPGrantsOfCredential(id)
	return nil
}

// switchCredential switches a key on or off by hand, with its App's row
// locked.
func (s *Service) switchCredential(id uint, active bool, mayApprove AgentApprover) error {
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		app, err := lockCredentialApp(tx, id)
		if err != nil {
			return err
		}
		if active {
			if err := refuseInactiveAgentKey(app); err != nil {
				return err
			}
		}
		var key models.Credential
		if err := lockCredential(tx).Select("id", "active", "suspended_reason").First(&key, id).Error; err != nil {
			return err
		}
		if active {
			if err := refuseUnapprovedAgentKey(tx, app, &key, mayApprove); err != nil {
				return err
			}
		}
		next := switchedByHand(&key, active)
		return tx.Model(&models.Credential{}).Where("id = ?", id).
			Updates(map[string]interface{}{"active": next.active, "suspended_reason": next.reason}).Error
	})
	if err != nil {
		return err
	}
	credential, err := s.GetCredentialByID(id)
	if err != nil {
		return err
	}
	s.credentialChanged(credential)
	return nil
}

// DeactivateCredential deactivates a credential (not a member App's: its
// key follows its membership).
func (s *Service) DeactivateCredential(id uint) error {
	if err := s.refuseMemberCredential(id); err != nil {
		return err
	}
	if err := s.switchCredential(id, false, nil); err != nil {
		return err
	}
	defer s.syncMCPGrantsOfCredential(id)
	return s.revokeCredentialOAuthGrants(id)
}

// CompleteCredentialOff repeats what follows switching a key off, for one
// that is off already: the edges are told and its MCP OAuth tokens end, in
// case the switch-off stopped after its commit. The reason it is off stays,
// and a key switched on in the meantime is left alone.
func (s *Service) CompleteCredentialOff(id uint) error {
	if err := s.refuseMemberCredential(id); err != nil {
		return err
	}
	credential, err := s.GetCredentialByID(id)
	if err != nil || credential.Active {
		return err
	}
	defer s.syncMCPGrantsOfCredential(id)
	s.credentialChanged(credential)
	return s.revokeCredentialOAuthGrants(id)
}

// GetAllCredentials retrieves all credentials
// scopes narrow the list (the API's parent-App visibility); counts and
// pages follow them.
func (s *Service) GetAllCredentials(pageSize int, pageNumber int, all bool, scopes ...func(*gorm.DB) *gorm.DB) (models.Credentials, int64, int, error) {
	var credentials models.Credentials
	totalCount, totalPages, err := credentials.GetAll(s.DB.Scopes(scopes...), pageSize, pageNumber, all)
	if err != nil {
		return nil, 0, 0, err
	}
	return credentials, totalCount, totalPages, nil
}

// GetActiveCredentials retrieves all active credentials
func (s *Service) GetActiveCredentials(scopes ...func(*gorm.DB) *gorm.DB) (models.Credentials, error) {
	var credentials models.Credentials
	if err := credentials.GetActive(s.DB.Scopes(scopes...)); err != nil {
		return nil, err
	}
	return credentials, nil
}
