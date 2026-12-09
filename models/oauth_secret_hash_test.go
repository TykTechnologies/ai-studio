package models_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestHashOAuthSecret(t *testing.T) {
	sum := sha256.Sum256([]byte("value"))
	assert.Equal(t, "sha256:"+hex.EncodeToString(sum[:]), models.HashOAuthSecret("value"))
	// Always hashes: a stored hash presented as a token is not its own row.
	hashed := models.HashOAuthSecret("value")
	assert.NotEqual(t, hashed, models.HashOAuthSecret(hashed))
}

// Tokens and codes written before hashing: tokens are hashed in place
// (soft-deleted ones too), raw codes are deleted, rows already hashed are
// left alone, and a second run changes nothing.
func TestHashOAuthSecretsAtRest_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		exp := time.Now().Add(time.Hour)
		raw := []models.AccessToken{
			{Token: "raw-token-1", ClientID: "c", UserID: 1, ExpiresAt: exp},
			{Token: "raw-token-2", ClientID: "c", UserID: 1, ExpiresAt: exp},
			{Token: models.HashOAuthSecret("new-token"), ClientID: "c", UserID: 1, ExpiresAt: exp},
		}
		require.NoError(t, db.Create(&raw).Error)
		require.NoError(t, db.Delete(&raw[1]).Error) // soft-deleted rows are hashed too

		codes := []models.AuthCode{
			{Code: "raw-code", ClientID: "c", UserID: 1, RedirectURI: "https://c/cb", ExpiresAt: exp},
			{Code: models.HashOAuthSecret("new-code"), ClientID: "c", UserID: 1, RedirectURI: "https://c/cb", ExpiresAt: exp},
		}
		require.NoError(t, db.Create(&codes).Error)

		for run := 0; run < 2; run++ {
			require.NoError(t, models.HashOAuthSecretsAtRest(db))

			var tokens []models.AccessToken
			require.NoError(t, db.Unscoped().Order("id").Find(&tokens).Error)
			require.Len(t, tokens, 3)
			assert.Equal(t, models.HashOAuthSecret("raw-token-1"), tokens[0].Token, "run %d", run)
			assert.Equal(t, models.HashOAuthSecret("raw-token-2"), tokens[1].Token, "run %d", run)
			assert.Equal(t, models.HashOAuthSecret("new-token"), tokens[2].Token, "run %d: an already hashed token is not hashed again", run)

			var left []models.AuthCode
			require.NoError(t, db.Unscoped().Find(&left).Error)
			require.Len(t, left, 1, "run %d: the raw code is deleted", run)
			assert.Equal(t, models.HashOAuthSecret("new-code"), left[0].Code)
		}
	})
}

// The scan runs only while the recorded schema version predates hashing: a
// database recorded at this build's version is not scanned (a raw row
// written there afterwards is left alone), one recorded at 58 is.
func TestHashOAuthSecretsAtRest_SchemaGate_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		exp := time.Now().Add(time.Hour)
		require.NoError(t, models.RecordSchemaVersion(db, "test"))
		tok := models.AccessToken{Token: "raw-after-record", ClientID: "c", UserID: 1, ExpiresAt: exp}
		require.NoError(t, db.Create(&tok).Error)
		code := models.AuthCode{Code: "raw-code-after-record", ClientID: "c", UserID: 1, RedirectURI: "https://c/cb", ExpiresAt: exp}
		require.NoError(t, db.Create(&code).Error)

		require.NoError(t, models.HashOAuthSecretsAtRest(db))
		var got models.AccessToken
		require.NoError(t, db.First(&got, tok.ID).Error)
		assert.Equal(t, "raw-after-record", got.Token, "no scan once hashing is recorded")
		var codes int64
		require.NoError(t, db.Model(&models.AuthCode{}).Count(&codes).Error)
		assert.Equal(t, int64(1), codes)

		require.NoError(t, db.Model(&models.StudioSchema{}).Where("id = 1").Update("version", 58).Error)
		require.NoError(t, models.HashOAuthSecretsAtRest(db))
		require.NoError(t, db.First(&got, tok.ID).Error)
		assert.Equal(t, models.HashOAuthSecret("raw-after-record"), got.Token, "scanned below the hashing version")
		require.NoError(t, db.Model(&models.AuthCode{}).Count(&codes).Error)
		assert.Equal(t, int64(0), codes)
	})
}
