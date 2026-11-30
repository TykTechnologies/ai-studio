package services

import (
	"context"
	"errors"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Codes of the 422 refusals of the admin password actions.
const (
	// HostUserCode: a host user signs in through the host application
	// Studio is embedded in and has no Studio password.
	HostUserCode = "host_user"
	// UserDisabledCode: a disabled user cannot be sent a reset email.
	UserDisabledCode = "user_disabled"
)

// AdminPasswordTarget loads the user an administrator (actorID) wants to set
// a password for or send a reset email to, and refuses the targets those
// actions do not apply to:
//   - a service account (422 service_account): it has no password;
//   - a host user (422 host_user): it signs in through the host application;
//   - an Owner, unless the actor is that user or an Owner too (403). Without
//     roles (Community Edition, or roles unlicensed) the Super Admin is the
//     Owner, so only the Super Admin changes the Super Admin's password, and
//     in Enterprise no one but the last Owner changes the last Owner's.
//
// SSO-provisioned users are allowed, as through the reset flow.
func (s *Service) AdminPasswordTarget(ctx context.Context, actorID, id uint) (*models.User, error) {
	user, err := s.GetUserByID(id)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, helpers.NewNotFoundError("User not found")
	}
	if err != nil {
		return nil, err
	}
	if user.IsServiceAccount() {
		return nil, serviceAccountRefusal("a service account has no password; it authenticates with its API key")
	}
	if user.AuthSource == models.AuthSourceHost {
		return nil, helpers.NewUnprocessableEntityError(
			"a host user signs in through the host application and has no AI Studio password", HostUserCode)
	}
	if actorID != id {
		owner, err := s.Authz().IsOwner(ctx, id)
		if err != nil {
			return nil, err
		}
		if owner {
			actorOwner, err := s.Authz().IsOwner(ctx, actorID)
			if err != nil {
				return nil, err
			}
			if !actorOwner {
				return nil, helpers.NewForbiddenError("only an Owner can set or reset an Owner's password")
			}
		}
	}
	return user, nil
}

// SetUserPassword stores a new password for the user. The caller has
// checked the target (AdminPasswordTarget) and the password policy (auth
// package; services cannot import it). The user's live session and any
// pending reset token end with the old password; the API key is kept.
func (s *Service) SetUserPassword(actorID, id uint, password string) (*models.User, error) {
	hash, err := models.HashPassword(password)
	if err != nil {
		return nil, err
	}
	if err := models.SetPasswordHash(s.DB, id, hash); err != nil {
		return nil, err
	}
	user, err := s.GetUserByID(id, "Groups")
	if err != nil {
		return nil, err
	}
	if s.SystemEvents != nil {
		s.SystemEvents.EmitUserUpdated(user, user.ID, actorID)
	}
	return user, nil
}
