package secrets

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Upgrade from a build that ran without TYK_AI_SECRET_KEY: CreateSecret
// "encrypted" under the empty key. Once the key is set, the sweep
// re-encrypts those rows under it and they still read; rows under the key,
// and rows under another key, are left alone.
func TestReencryptLegacySecrets_EmptyKeyRows(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Secret{}))

	underEmpty, err := encrypt("", "openai-key-from-keyless-days")
	require.NoError(t, err)
	emptyValue, err := encrypt("", "")
	require.NoError(t, err)
	underKey, err := encrypt("the-real-key", "current")
	require.NoError(t, err)
	underOther, err := encrypt("some-other-key", "foreign")
	require.NoError(t, err)
	for name, v := range map[string]string{"KEYLESS": underEmpty, "KEYLESS_EMPTY": emptyValue, "CURRENT": underKey, "FOREIGN": underOther} {
		require.NoError(t, db.Create(&Secret{VarName: name, Value: v}).Error)
	}

	t.Setenv(midsommarSecret, "the-real-key")
	migrated, err := ReencryptLegacySecrets(db)
	require.NoError(t, err)
	assert.Equal(t, 2, migrated, "the two rows under the empty key")

	for name, want := range map[string]string{"KEYLESS": "openai-key-from-keyless-days", "KEYLESS_EMPTY": "", "CURRENT": "current"} {
		got, err := GetSecretByVarName(db, name, false)
		require.NoError(t, err, name)
		assert.Equal(t, want, got.Value, name)
	}
	stored := func(name string) string {
		var row Secret
		require.NoError(t, db.Where("var_name = ?", name).First(&row).Error, name)
		return row.Value
	}
	_, err = decrypt("", stored("KEYLESS"))
	assert.Error(t, err, "no longer readable with the empty key")
	assert.Equal(t, underKey, stored("CURRENT"), "a row under the key is untouched")
	assert.Equal(t, underOther, stored("FOREIGN"), "a row under another key is untouched")

	again, err := ReencryptLegacySecrets(db)
	require.NoError(t, err)
	assert.Zero(t, again)
}

// CreateSecret and UpdateSecret never encrypt under an empty key.
func TestCreateSecretRequiresKey(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Secret{}))
	t.Setenv(midsommarSecret, "")
	assert.ErrorIs(t, CreateSecret(db, &Secret{VarName: "X", Value: "v"}), ErrEncryptionKeyRequired)
	assert.ErrorIs(t, UpdateSecret(db, &Secret{ID: 1, VarName: "X", Value: "v"}, true), ErrEncryptionKeyRequired)
	var n int64
	require.NoError(t, db.Model(&Secret{}).Count(&n).Error)
	assert.Zero(t, n)
}
