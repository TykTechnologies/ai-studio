package services

import (
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// CIMDClientTTL is how long a client metadata document is used before it
// is fetched again (at the next authorization request).
const CIMDClientTTL = time.Hour

// CIMDClientFresh reports whether a client stored from a metadata
// document can be used without fetching the document again.
func CIMDClientFresh(client *models.OAuthClient, now time.Time) bool {
	return client != nil && now.Sub(client.UpdatedAt) < CIMDClientTTL
}

// SaveCIMDClient stores (or refreshes) the client a validated metadata
// document describes, keyed by its client_id URL. The client has no owner
// and no secret: it is public (none), or authenticates with assertions
// under the document's keys (private_key_jwt, kept in jwks or jwks_uri).
// Like a dynamically registered client it is SelfRegistered (its name and
// redirect URIs are whatever it chose).
// Concurrent saves of the same URL leave one row.
func (s *OAuthClientService) SaveCIMDClient(doc *oauthcimd.Document) (*models.OAuthClient, error) {
	client := &models.OAuthClient{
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
	}).Create(client).Error
	if err != nil {
		return nil, err
	}
	return s.GetClient(doc.ClientID)
}
