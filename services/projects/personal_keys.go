package projects

import (
	"context"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// PersonalKeyStore writes personal key credentials (DESIGN D8, section 9)
// for the projects service: kind personal, the user's id, no App, hashed
// and sealed like App keys. Every change tells the edges and the other
// replicas (credential.changed), so a rotated, suspended or revoked key
// stops working everywhere at once. *services.Service implements it.
type PersonalKeyStore interface {
	// CreatePersonalCredential issues the user's personal key: active, or
	// off with reason (models.CredentialSuspended*) when reason is set.
	CreatePersonalCredential(ctx context.Context, userID uint, reason string) (*models.Credential, error)
	// RotatePersonalCredential gives the key a new secret; the old one
	// stops working at once.
	RotatePersonalCredential(ctx context.Context, credentialID uint) (*models.Credential, error)
	// SetPersonalCredentialActive switches the key on (clearing its
	// suspension reason) or off with reason.
	SetPersonalCredentialActive(ctx context.Context, credentialID uint, active bool, reason string) error
	// DeletePersonalCredential revokes the key.
	DeletePersonalCredential(ctx context.Context, credentialID uint) error
}
