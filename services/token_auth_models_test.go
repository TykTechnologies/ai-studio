package services

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Deleting a custom-endpoint plugin deletes its endpoint's token auth row.
func TestDeletePlugin_RemovesEndpointTokenAuth(t *testing.T) {
	_, db, pluginID := setupPluginKVTest(t)
	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypePlugin, ObjectID: pluginID, Enabled: true}))
	require.NoError(t, models.SaveEndpointTokenAuth(db, &models.EndpointTokenAuth{ObjectType: models.EndpointTypeTool, ObjectID: pluginID, Enabled: true}))

	require.NoError(t, NewPluginService(db).DeletePlugin(pluginID))

	_, err := models.GetEndpointTokenAuth(db, models.EndpointTypePlugin, pluginID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = models.GetEndpointTokenAuth(db, models.EndpointTypeTool, pluginID)
	assert.NoError(t, err, "a tool with the same id keeps its row")
}

// A secret a token issuer references cannot be deleted, renamed or moved
// (SecretHoldersOf), also after the startup backfill; once the issuer is
// gone it can.
func TestTokenIssuerHoldsSecret(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "test-encryption-key-for-secrets")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, studiodb.Migrate(db))
	svc := NewService(db)

	secret := &secrets.Secret{VarName: "JWKS_TOKEN", Value: "private"}
	require.NoError(t, svc.CreateSecret(secret))
	issuer := &models.TokenIssuer{Name: "Private IdP", Slug: "private-idp", IssuerURL: "https://idp.example.com", Enabled: true,
		RequestHeaders: map[string]string{"Authorization": "$SECRET/JWKS_TOKEN"}}
	require.NoError(t, db.Create(issuer).Error)
	require.NoError(t, models.BackfillSecretReferences(db))

	holders, err := svc.SecretHoldersOf("JWKS_TOKEN")
	require.NoError(t, err)
	require.Len(t, holders, 1)
	assert.Equal(t, SecretHolder{Type: models.SecretRefObjectTokenIssuer, ID: issuer.ID, Name: "Private IdP"}, holders[0])

	var refused *SecretReferencedError
	assert.ErrorAs(t, svc.DeleteSecret(secret.ID), &refused)
	renamed := *secret
	renamed.VarName = "OTHER_NAME"
	assert.ErrorAs(t, svc.UpdateSecret(&renamed, "JWKS_TOKEN", 0, false), &refused)

	require.NoError(t, db.Delete(issuer).Error)
	holders, err = svc.SecretHoldersOf("JWKS_TOKEN")
	require.NoError(t, err)
	assert.Empty(t, holders)
	assert.NoError(t, svc.DeleteSecret(secret.ID))
}
