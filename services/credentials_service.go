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

// UpdateCredential updates an existing credential. A regenerated secret
// replaces the old key at once: edges are told about the old one (as
// deleted) as well as the new one. The old secret is read and replaced in
// one transaction, with the row locked on PostgreSQL, so the old key the
// event names is the one this write replaced.
//
// A member App's key follows its membership and is rotated by its member:
// refused (projects.ErrManagedByProject) here. A revoked agent's key is
// not switched on (models.ErrAgentRevoked); switching a suspended agent's
// key on by hand clears its agent_suspended reason.
func (s *Service) UpdateCredential(credential *models.Credential) error {
	if err := s.refuseMemberCredential(credential.ID); err != nil {
		return err
	}
	if credential.Active {
		if err := s.refuseRevokedAgentKey(credential.ID); err != nil {
			return err
		}
		if credential.SuspendedReason == models.CredentialSuspendedAgent {
			credential.SuspendedReason = ""
		}
	}
	return s.updateCredential(credential)
}

func (s *Service) updateCredential(credential *models.Credential) error {
	var replaced *eventbridge.CredentialChanged
	rotated := false
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		old := &models.Credential{}
		if err := lockCredential(tx).First(old, credential.ID).Error; err == nil && old.Secret != credential.Secret {
			rotated = true
			if change, ok := credentialChange(old); ok {
				replaced = &change
			}
		}
		return credential.Update(tx)
	})
	if err != nil {
		return err
	}
	defer s.syncMCPGrantsOfCredential(credential.ID)
	if replaced != nil {
		s.publishCredentialChanged(*replaced)
	}
	s.credentialChanged(credential)
	if rotated || !credential.Active {
		return s.revokeCredentialOAuthGrants(credential.ID)
	}
	return nil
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
	var change eventbridge.CredentialChanged
	var ok bool
	err := s.DB.Transaction(func(tx *gorm.DB) error {
		credential := &models.Credential{}
		if err := lockCredential(tx).First(credential, id).Error; err != nil {
			return err
		}
		change, ok = credentialChange(credential)
		return credential.Delete(tx)
	})
	if err != nil {
		return err
	}
	if ok {
		s.publishCredentialChanged(change)
	}
	return s.revokeCredentialOAuthGrants(id)
}

// ActivateCredential activates a credential (not a member App's: its key
// follows its membership; nor a revoked agent's, models.ErrAgentRevoked).
// Switched on by hand, a suspended agent's key loses its agent_suspended
// reason.
func (s *Service) ActivateCredential(id uint) error {
	if err := s.refuseMemberCredential(id); err != nil {
		return err
	}
	if err := s.refuseRevokedAgentKey(id); err != nil {
		return err
	}
	credential, err := s.GetCredentialByID(id)
	if err != nil {
		return err
	}
	if credential.SuspendedReason == models.CredentialSuspendedAgent {
		credential.SuspendedReason = ""
	}
	if err := credential.Activate(s.DB); err != nil {
		return err
	}
	defer s.syncMCPGrantsOfCredential(id)
	s.credentialChanged(credential)
	return nil
}

// refuseRevokedAgentKey refuses switching on the key of a revoked agent
// App (models.ErrAgentRevoked, 409): revoked is final. Every path that
// switches a credential on goes through it: ActivateCredential,
// UpdateCredential and activateApp (the App routes, reactivation, the
// project host and token-client approval).
func (s *Service) refuseRevokedAgentKey(credentialID uint) error {
	var n int64
	if err := s.DB.Model(&models.App{}).
		Where("credential_id = ? AND kind = ? AND agent_status = ?", credentialID, models.AppKindAgent, models.AgentStatusRevoked).
		Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return models.ErrAgentRevoked
	}
	return nil
}

// DeactivateCredential deactivates a credential (not a member App's: its
// key follows its membership).
func (s *Service) DeactivateCredential(id uint) error {
	if err := s.refuseMemberCredential(id); err != nil {
		return err
	}
	credential, err := s.GetCredentialByID(id)
	if err != nil {
		return err
	}
	if err := credential.Deactivate(s.DB); err != nil {
		return err
	}
	defer s.syncMCPGrantsOfCredential(id)
	s.credentialChanged(credential)
	return s.revokeCredentialOAuthGrants(credential.ID)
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
