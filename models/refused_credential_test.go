package models

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// C-M4: a stored credential that does not decrypt (TYK_AI_SECRET_KEY
// changed or unset) reads as secrets.RefusedCredential, never as its
// ciphertext, which would otherwise be sent upstream as the credential
// (a webhook's headers and signing secret, an MCP credential's Tyk key, a
// submission's connection credentials). Saving the object then fails
// instead of replacing the stored value with the marker.
func TestUndecryptableCredentialsAreRefused(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "the-key-it-was-stored-with")
	db := setupTestDB(t)

	require.NoError(t, db.Create(&WebhookTarget{ID: "wh", Name: "wh", URL: "https://receiver.example.com/hook",
		Headers: `{"Authorization":"Bearer receiver-token"}`, SigningSecret: "whsec-signing"}).Error)
	require.NoError(t, db.Create(&MCPCredential{ID: "mc", Status: "active", TykKeyPlainToken: "tyk-key-plain"}).Error)
	sub := &Submission{ResourceType: "datasource", ResourcePayload: map[string]interface{}{"db_conn_api_key": "vector-db-key", "name": "kb"}}
	require.NoError(t, db.Create(sub).Error)

	var storedHeaders, storedToken string
	require.NoError(t, db.Table("webhook_targets").Select("headers").Where("id = ?", "wh").Row().Scan(&storedHeaders))
	require.NoError(t, db.Table("mcp_credentials").Select("tyk_key_plain_token").Where("id = ?", "mc").Row().Scan(&storedToken))

	for name, key := range map[string]string{"another key": "a-rotated-key", "no key": ""} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("TYK_AI_SECRET_KEY", key)

			var wh WebhookTarget
			require.NoError(t, db.Where("id = ?", "wh").Take(&wh).Error)
			assert.Equal(t, secrets.RefusedCredential, wh.Headers)
			assert.Equal(t, secrets.RefusedCredential, wh.SigningSecret)
			assert.Equal(t, "https://receiver.example.com/hook", wh.URL, "a plain URL reads as is")

			var mc MCPCredential
			require.NoError(t, db.Where("id = ?", "mc").Take(&mc).Error)
			assert.Equal(t, secrets.RefusedCredential, mc.TykKeyPlainToken)

			var s Submission
			require.NoError(t, db.First(&s, sub.ID).Error)
			assert.Equal(t, secrets.RefusedCredential, s.ResourcePayload["db_conn_api_key"])
			assert.Equal(t, "kb", s.ResourcePayload["name"])

			// Saving back fails; the stored values are kept.
			assert.Error(t, db.Save(&wh).Error)
			assert.Error(t, db.Save(&mc).Error)
			assert.Error(t, db.Save(&s).Error)
			var h, tok string
			require.NoError(t, db.Table("webhook_targets").Select("headers").Where("id = ?", "wh").Row().Scan(&h))
			require.NoError(t, db.Table("mcp_credentials").Select("tyk_key_plain_token").Where("id = ?", "mc").Row().Scan(&tok))
			assert.Equal(t, storedHeaders, h)
			assert.Equal(t, storedToken, tok)
		})
	}

	// With the right key everything reads again.
	t.Setenv("TYK_AI_SECRET_KEY", "the-key-it-was-stored-with")
	var wh WebhookTarget
	require.NoError(t, db.Where("id = ?", "wh").Take(&wh).Error)
	assert.Equal(t, "whsec-signing", wh.SigningSecret)
}

// Nothing is stored unencrypted: without a key, saving a credential fails.
func TestCredentialsNeedAKeyToBeStored(t *testing.T) {
	db := setupTestDB(t)
	t.Setenv("TYK_AI_SECRET_KEY", "")
	assert.ErrorIs(t, db.Create(&WebhookTarget{ID: "wh", Name: "wh", URL: "https://x.example.com", SigningSecret: "s"}).Error, secrets.ErrEncryptionKeyRequired)
	assert.ErrorIs(t, db.Create(&Submission{ResourceType: "tool", ResourcePayload: map[string]interface{}{"auth_key": "k"}}).Error, secrets.ErrEncryptionKeyRequired)
	assert.ErrorIs(t, db.Create(&RateLimitSettings{Namespace: "ns", RedisURL: "redis://:pw@redis:6379"}).Error, secrets.ErrEncryptionKeyRequired)
}

// A save that fails after BeforeSave leaves the struct holding ciphertext
// (AfterSave does not run). Saving that struct again must not encrypt the
// ciphertext a second time: the stored value would then decrypt to the
// inner ciphertext, which would be sent upstream as the credential.
func TestSubmissionSavedAgainAfterAFailedSaveReadsItsCredential(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "the-key-it-was-stored-with")
	db := setupTestDB(t)
	first := &Submission{ResourceType: "datasource", ResourcePayload: map[string]interface{}{"name": "first"}}
	require.NoError(t, db.Create(first).Error)

	sub := &Submission{ID: first.ID, ResourceType: "datasource", ResourcePayload: map[string]interface{}{"db_conn_api_key": "vector-db-key"}}
	require.Error(t, db.Create(sub).Error, "a duplicate primary key fails the insert after BeforeSave")
	sub.ID = 0
	require.NoError(t, db.Create(sub).Error)

	var got Submission
	require.NoError(t, db.First(&got, sub.ID).Error)
	assert.Equal(t, "vector-db-key", got.ResourcePayload["db_conn_api_key"])
}
