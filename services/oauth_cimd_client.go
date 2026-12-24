package services

import (
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// CIMDClientTTL is how long a client metadata document is used before it
// is fetched again (at the next authorization request).
const CIMDClientTTL = time.Hour

// CIMDClientFresh reports whether a client stored from a metadata
// document can be used without fetching the document again. One stored in
// the future (the clock was set back since) is not fresh: its age is
// unknown.
func CIMDClientFresh(client *models.OAuthClient, now time.Time) bool {
	if client == nil {
		return false
	}
	age := now.Sub(client.UpdatedAt)
	return age >= 0 && age < CIMDClientTTL
}

// SaveCIMDClient stores (or refreshes) the client a validated metadata
// document describes, keyed by its client_id URL. The client has no owner
// and no secret: it is public (none), or authenticates with assertions
// under the document's keys (private_key_jwt, kept in jwks or jwks_uri).
// Like a dynamically registered client it is SelfRegistered (its name and
// redirect URIs are whatever it chose).
//
// fetchedAt is when the fetch of doc began; it is stored as updated_at.
// Concurrent saves of the same URL leave one row, and a fetch that began
// before the stored one does not replace it, however late it finishes: the
// client returned is the one in force. A deleted row, or one stored in the
// future (the clock was set back since), is always replaced.
func (s *OAuthClientService) SaveCIMDClient(doc *oauthcimd.Document, fetchedAt time.Time) (*models.OAuthClient, error) {
	fetchedAt = fetchedAt.UTC()
	client := &models.OAuthClient{
		Model:                   gorm.Model{CreatedAt: fetchedAt, UpdatedAt: fetchedAt},
		ClientID:                doc.ClientID,
		ClientSecret:            "",
		ClientName:              doc.ClientName,
		RedirectURIs:            strings.Join(doc.RedirectURIs, ","),
		TokenEndpointAuthMethod: doc.TokenEndpointAuthMethod,
		GrantTypes:              strings.Join(doc.GrantTypes, " "),
		SelfRegistered:          true,
		JWKS:                    string(doc.JWKS),
		JWKSURI:                 doc.JWKSURI,
	}
	err := s.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "client_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"client_secret", "client_name", "redirect_uris", "token_endpoint_auth_method",
			"grant_types", "self_registered", "jwks", "jwks_uri", "updated_at", "deleted_at",
		}),
		Where: clause.Where{Exprs: []clause.Expression{clause.Expr{
			SQL:  "o_auth_clients.updated_at <= excluded.updated_at OR o_auth_clients.updated_at > ? OR o_auth_clients.deleted_at IS NOT NULL",
			Vars: []any{time.Now().UTC()},
		}}},
	}).Create(client).Error
	if err != nil {
		return nil, err
	}
	return s.GetClient(doc.ClientID)
}

// RemoveCIMDClientKeys replaces the stored jwks of a document client with
// kept, what is left of it after its document dropped a key. It does nothing
// when the stored jwks is no longer stored: an authorization has saved the
// document since. updated_at stays: it says how old the rest is.
func (s *OAuthClientService) RemoveCIMDClientKeys(clientID, stored, kept string) error {
	return s.db.Model(&models.OAuthClient{}).Where("client_id = ? AND jwks = ?", clientID, stored).
		UpdateColumn("jwks", kept).Error
}
