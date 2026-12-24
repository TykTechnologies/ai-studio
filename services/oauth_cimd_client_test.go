package services_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	apitesting "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// A refreshed metadata document replaces the stored one in place, keys
// included, so a key the client dropped is not trusted any longer.
func TestSaveCIMDClient_RefreshReplacesTheDocument(t *testing.T) {
	db := apitesting.SetupTestDB(t)
	svc := services.NewOAuthClientService(db)
	const id = "https://client.example.com/oauth/client.json"
	inline := json.RawMessage(`{"keys":[{"kty":"EC","kid":"k1"}]}`)
	doc := func(name string, jwks json.RawMessage, uri string) *oauthcimd.Document {
		return &oauthcimd.Document{
			ClientID: id, ClientName: name, RedirectURIs: []string{"https://client.example.com/cb"},
			GrantTypes: []string{"authorization_code"}, TokenEndpointAuthMethod: "private_key_jwt",
			JWKS: jwks, JWKSURI: uri,
		}
	}

	first, err := svc.SaveCIMDClient(doc("One", inline, ""), time.Now())
	require.NoError(t, err)
	require.JSONEq(t, string(inline), first.JWKS)
	require.Empty(t, first.JWKSURI)

	// Inline keys to a jwks_uri: the inline keys are gone.
	second, err := svc.SaveCIMDClient(doc("Two", nil, "https://client.example.com/jwks.json"), time.Now())
	require.NoError(t, err)
	require.Equal(t, first.ID, second.ID)
	require.Equal(t, "Two", second.ClientName)
	require.Empty(t, second.JWKS)
	require.Equal(t, "https://client.example.com/jwks.json", second.JWKSURI)

	// And back: the URI is gone.
	third, err := svc.SaveCIMDClient(doc("Three", inline, ""), time.Now())
	require.NoError(t, err)
	require.JSONEq(t, string(inline), third.JWKS)
	require.Empty(t, third.JWKSURI)

	// Deleting the client does not block it: the next save revives the row,
	// with the keys of the document it was saved from.
	require.NoError(t, db.Delete(third).Error)
	_, err = svc.GetClient(id)
	require.Error(t, err)
	revived, err := svc.SaveCIMDClient(doc("Four", nil, "https://client.example.com/jwks2.json"), time.Now())
	require.NoError(t, err)
	require.Equal(t, first.ID, revived.ID)
	require.False(t, revived.DeletedAt.Valid)
	require.Empty(t, revived.JWKS)
	require.Equal(t, "https://client.example.com/jwks2.json", revived.JWKSURI)

	var rows int64
	require.NoError(t, db.Unscoped().Model(&models.OAuthClient{}).Where("client_id = ?", id).Count(&rows).Error)
	require.EqualValues(t, 1, rows)
}

func TestCIMDClientFresh(t *testing.T) {
	now := time.Now()
	at := func(d time.Duration) *models.OAuthClient {
		c := &models.OAuthClient{}
		c.UpdatedAt = now.Add(d)
		return c
	}
	require.False(t, services.CIMDClientFresh(nil, now))
	require.False(t, services.CIMDClientFresh(&models.OAuthClient{}, now), "never stored")
	require.True(t, services.CIMDClientFresh(at(0), now))
	require.True(t, services.CIMDClientFresh(at(time.Second-services.CIMDClientTTL), now))
	require.False(t, services.CIMDClientFresh(at(-services.CIMDClientTTL), now))
	require.False(t, services.CIMDClientFresh(at(time.Minute), now), "stored in the future")
}
