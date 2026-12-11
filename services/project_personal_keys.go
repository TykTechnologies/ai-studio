package services

import (
	"context"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// Personal keys (DESIGN D8, section 9): a user's gateway credential that
// belongs to no App and resolves per request to one of the user's member
// Apps. The projects service decides when one exists and whether it is on;
// these calls (projects.PersonalKeyStore) write it and tell the edges and
// the other replicas, as every App key change does. The credentials API
// refuses personal keys (refuseMemberCredential).

// errPersonalKey refuses a change to a personal key through the
// credentials API or service: its owner rotates or revokes it, and it is
// switched on and off by the personal key setting and the owner's
// memberships.
var errPersonalKey = projects.ErrManagedByProject.WithMessage(
	"this is a personal project key: its owner rotates or revokes it, and it is switched on and off with the personal key setting and the owner's memberships")

// personalCredential reads a live personal key by id.
func (s *Service) personalCredential(id uint) (*models.Credential, error) {
	cred, err := s.GetCredentialByID(id)
	if err != nil {
		return nil, err
	}
	if cred.Kind != models.CredentialKindPersonal {
		return nil, fmt.Errorf("%w: credential %d is not a personal key", projects.ErrConflict, id)
	}
	return cred, nil
}

// CreatePersonalCredential issues a user's personal key, active unless a
// suspension reason is given.
func (s *Service) CreatePersonalCredential(_ context.Context, userID uint, reason string) (*models.Credential, error) {
	if userID == 0 {
		return nil, fmt.Errorf("%w: a personal key needs its user", projects.ErrValidation)
	}
	cred, err := models.NewCredential()
	if err != nil {
		return nil, err
	}
	uid := userID
	cred.Kind = models.CredentialKindPersonal
	cred.UserID = &uid
	cred.Active = reason == ""
	cred.SuspendedReason = reason
	if err := cred.Create(s.DB); err != nil {
		if models.IsUniqueViolation(err) {
			return nil, fmt.Errorf("%w: the user already has a personal key", projects.ErrConflict)
		}
		return nil, err
	}
	s.credentialChanged(cred)
	return s.GetCredentialByID(cred.ID)
}

// RotatePersonalCredential gives a personal key a new secret; the old key
// stops working at once (the edges are told about it).
func (s *Service) RotatePersonalCredential(_ context.Context, credentialID uint) (*models.Credential, error) {
	cred, err := s.personalCredential(credentialID)
	if err != nil {
		return nil, err
	}
	fresh, err := models.NewCredential()
	if err != nil {
		return nil, err
	}
	cred.Secret = fresh.Secret
	if err := s.updateCredential(cred); err != nil {
		return nil, err
	}
	return s.GetCredentialByID(cred.ID)
}

// SetPersonalCredentialActive switches a personal key on (clearing its
// suspension reason) or off with reason.
func (s *Service) SetPersonalCredentialActive(_ context.Context, credentialID uint, active bool, reason string) error {
	cred, err := s.personalCredential(credentialID)
	if err != nil {
		return err
	}
	if active {
		reason = ""
	}
	if cred.Active == active && cred.SuspendedReason == reason {
		return nil
	}
	if err := s.DB.Model(&models.Credential{}).Where("id = ?", cred.ID).
		Updates(map[string]interface{}{"active": active, "suspended_reason": reason}).Error; err != nil {
		return err
	}
	if cred.Active != active {
		s.credentialChanged(cred)
	}
	return nil
}

// DeletePersonalCredential revokes a personal key.
func (s *Service) DeletePersonalCredential(_ context.Context, credentialID uint) error {
	if _, err := s.personalCredential(credentialID); err != nil {
		return err
	}
	return s.deleteCredential(credentialID)
}
