package services

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// revokeCredentialOAuthGrants revokes the MCP OAuth tokens issued for the
// Apps that use credential credID, after it was deactivated, given a new
// secret or deleted (TAS-89 QA D2). A token is bound to its App, not to the
// key, so it outlived a switched-off or rotated key until it expired. The
// token endpoint already refuses an inactive credential; this ends what was
// issued before. Edges delete the tokens on oauth.tokens.revoked, or at
// their next snapshot when they miss it.
func (s *Service) revokeCredentialOAuthGrants(credID uint) error {
	if credID == 0 {
		return nil
	}
	var appIDs []uint
	if err := s.DB.Unscoped().Model(&models.App{}).Where("credential_id = ?", credID).Pluck("id", &appIDs).Error; err != nil {
		return fmt.Errorf("find the Apps of credential %d: %w", credID, err)
	}
	if _, err := NewOAuthTokenService(s.DB, 0, 0).WithEvents(s.EventBus).RevokeApps(appIDs); err != nil {
		return fmt.Errorf("revoke the MCP OAuth tokens of credential %d's Apps: %w", credID, err)
	}
	return nil
}

// revokeUserOAuthGrants revokes the MCP OAuth tokens issued to userID once
// the user is disabled or deleted. Studio refuses a disabled user's tokens
// itself, but an edge does not know the user's state and would serve the
// tokens it holds until they expired.
func (s *Service) revokeUserOAuthGrants(userID uint) error {
	if _, err := NewOAuthTokenService(s.DB, 0, 0).WithEvents(s.EventBus).RevokeUser(userID); err != nil {
		return fmt.Errorf("revoke the MCP OAuth tokens of user %d: %w", userID, err)
	}
	return nil
}

// RevokeOAuthClientTokens revokes the tokens issued to the OAuth client
// clientID and tells the edges (OAuthTokenService.RevokeClient).
func (s *Service) RevokeOAuthClientTokens(clientID string) error {
	if _, err := NewOAuthTokenService(s.DB, 0, 0).WithEvents(s.EventBus).RevokeClient(clientID); err != nil {
		return fmt.Errorf("revoke the OAuth tokens of client %s: %w", clientID, err)
	}
	return nil
}

// revokeAppOAuthGrants revokes the MCP OAuth tokens issued for appID once
// the App is deactivated or deleted (midsommar-clean-vhgj.186). Studio
// refuses an inactive App's tokens itself, but an edge serves the tokens it
// holds until oauth.tokens.revoked, its next snapshot or their expiry.
func (s *Service) revokeAppOAuthGrants(appID uint) error {
	if _, err := NewOAuthTokenService(s.DB, 0, 0).WithEvents(s.EventBus).RevokeApps([]uint{appID}); err != nil {
		return fmt.Errorf("revoke the MCP OAuth tokens of App %d: %w", appID, err)
	}
	return nil
}
