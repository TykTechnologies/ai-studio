package models

import (
	"crypto/fips140"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	fakeToolKey      = "tool-fake-unit-test-key"
	fakeConnKey      = "conn-fake-unit-test-key"
	fakeEmbedderKey  = "embed-fake-unit-test-key"
	resourceTestKey  = "credentials-unit-test-key"
	resourceOtherKey = "another-unit-test-key-entirely"
)

// resourceFixtures creates a tool, a datasource and an embedder with literal
// keys.
func resourceFixtures(t *testing.T, db *gorm.DB) (*Tool, *Datasource, *Embedder) {
	t.Helper()
	tool := &Tool{Name: "keyed tool", AuthKey: fakeToolKey}
	require.NoError(t, db.Create(tool).Error)
	ds := &Datasource{Name: "keyed datasource", DBConnAPIKey: fakeConnKey}
	require.NoError(t, db.Create(ds).Error)
	emb := &Embedder{Name: "keyed embedder", Vendor: OPENAI, APIKey: fakeEmbedderKey, ModelName: "m"}
	require.NoError(t, db.Create(emb).Error)
	return tool, ds, emb
}

// TAS-92 QA defect 3: with a key, tool auth keys, datasource API keys and
// embedder API keys are stored encrypted, as LLM keys are; every read, and
// the struct after the save, has plaintext; references are stored as
// written; an unchanged save keeps the ciphertext; a column update leaves
// the key alone.
func TestResourceCredentialsEncryptedAtRest(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", resourceTestKey)
	db := setupTestDB(t)
	tool, ds, emb := resourceFixtures(t, db)

	assert.Equal(t, fakeToolKey, tool.AuthKey, "the caller's struct is back in plaintext")
	assert.Equal(t, fakeConnKey, ds.DBConnAPIKey)
	assert.Equal(t, fakeEmbedderKey, emb.APIKey)

	toolCipher := rawColumn(t, db, "tools", "auth_key", tool.ID)
	assert.Equal(t, "v2", encVersion(toolCipher))
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "datasources", "db_conn_api_key", ds.ID)))
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "embedders", "api_key", emb.ID)))

	var gotTool Tool
	require.NoError(t, db.First(&gotTool, tool.ID).Error)
	assert.Equal(t, fakeToolKey, gotTool.AuthKey)
	var gotDS Datasource
	require.NoError(t, db.First(&gotDS, ds.ID).Error)
	assert.Equal(t, fakeConnKey, gotDS.DBConnAPIKey)
	var gotEmb Embedder
	require.NoError(t, db.First(&gotEmb, emb.ID).Error)
	assert.Equal(t, fakeEmbedderKey, gotEmb.APIKey)

	// An unchanged save writes the same ciphertext; a changed key a new one.
	gotTool.Description = "changed"
	require.NoError(t, db.Save(&gotTool).Error)
	assert.Equal(t, toolCipher, rawColumn(t, db, "tools", "auth_key", tool.ID))
	gotTool.AuthKey = "tool-fake-unit-test-key-2"
	require.NoError(t, db.Save(&gotTool).Error)
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "tools", "auth_key", tool.ID)))
	assert.NotEqual(t, toolCipher, rawColumn(t, db, "tools", "auth_key", tool.ID))

	// A column update writes no key.
	before := rawColumn(t, db, "datasources", "db_conn_api_key", ds.ID)
	require.NoError(t, db.Model(&gotDS).Update("active", true).Error)
	assert.Equal(t, before, rawColumn(t, db, "datasources", "db_conn_api_key", ds.ID))

	// References and the redaction placeholder are stored as written.
	ref := &Tool{Name: "ref tool", AuthKey: "$SECRET/TOOL_KEY"}
	require.NoError(t, db.Create(ref).Error)
	assert.Equal(t, "$SECRET/TOOL_KEY", rawColumn(t, db, "tools", "auth_key", ref.ID))
	envEmb := &Embedder{Name: "env embedder", Vendor: OPENAI, APIKey: "$ENV/EMBED_KEY", ModelName: "m"}
	require.NoError(t, db.Create(envEmb).Error)
	assert.Equal(t, "$ENV/EMBED_KEY", rawColumn(t, db, "embedders", "api_key", envEmb.ID))
}

// A key stored under another TYK_AI_SECRET_KEY reads as RefusedCredential,
// never as its ciphertext or plaintext (QA: the tool key worked under a
// wrong key because it was never encrypted).
func TestResourceCredentialsRefusedUnderAnotherKey(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", resourceTestKey)
	db := setupTestDB(t)
	tool, ds, emb := resourceFixtures(t, db)

	t.Setenv("TYK_AI_SECRET_KEY", resourceOtherKey)
	llmCiphers.Range(func(k, _ any) bool { llmCiphers.Delete(k); return true })
	var gotTool Tool
	require.NoError(t, db.First(&gotTool, tool.ID).Error)
	assert.Equal(t, secrets.RefusedCredential, gotTool.AuthKey)
	var gotDS Datasource
	require.NoError(t, db.First(&gotDS, ds.ID).Error)
	assert.Equal(t, secrets.RefusedCredential, gotDS.DBConnAPIKey)
	var gotEmb Embedder
	require.NoError(t, db.First(&gotEmb, emb.ID).Error)
	assert.Equal(t, secrets.RefusedCredential, gotEmb.APIKey)

	// Saving the object unchanged keeps the stored key, never the marker.
	stored := rawColumn(t, db, "tools", "auth_key", tool.ID)
	gotTool.Description = "changed"
	require.NoError(t, db.Save(&gotTool).Error)
	assert.Equal(t, stored, rawColumn(t, db, "tools", "auth_key", tool.ID))
}

// Keys written in plaintext (before 2.4, or while no key was set) are
// encrypted by the start-up backfill; references are left alone, a second
// run changes nothing, and without a key it does nothing.
func TestBackfillResourceCredentialEncryption(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", resourceTestKey)
	db := setupTestDB(t)
	tool, ds, emb := resourceFixtures(t, db)
	ref := &Tool{Name: "ref tool", AuthKey: "$SECRET/TOOL_KEY"}
	require.NoError(t, db.Create(ref).Error)
	// The rows as a keyless 2.3.1 left them.
	require.NoError(t, db.Exec("UPDATE tools SET auth_key = ? WHERE id = ?", fakeToolKey, tool.ID).Error)
	require.NoError(t, db.Exec("UPDATE datasources SET db_conn_api_key = ? WHERE id = ?", fakeConnKey, ds.ID).Error)
	require.NoError(t, db.Exec("UPDATE embedders SET api_key = ? WHERE id = ?", fakeEmbedderKey, emb.ID).Error)
	require.NoError(t, db.Delete(ds).Error)

	t.Setenv("TYK_AI_SECRET_KEY", "")
	n, err := BackfillResourceCredentialEncryption(db)
	require.NoError(t, err)
	assert.Zero(t, n, "nothing without a key")
	assert.Equal(t, fakeToolKey, rawColumn(t, db, "tools", "auth_key", tool.ID))

	t.Setenv("TYK_AI_SECRET_KEY", resourceTestKey)
	n, err = BackfillResourceCredentialEncryption(db)
	require.NoError(t, err)
	assert.Equal(t, 3, n, "the tool, the (soft-deleted) datasource and the embedder")
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "tools", "auth_key", tool.ID)))
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "datasources", "db_conn_api_key", ds.ID)))
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "embedders", "api_key", emb.ID)))
	assert.Equal(t, "$SECRET/TOOL_KEY", rawColumn(t, db, "tools", "auth_key", ref.ID))

	var gotTool Tool
	require.NoError(t, db.First(&gotTool, tool.ID).Error)
	assert.Equal(t, fakeToolKey, gotTool.AuthKey)
	var gotEmb Embedder
	require.NoError(t, db.First(&gotEmb, emb.ID).Error)
	assert.Equal(t, fakeEmbedderKey, gotEmb.APIKey)

	n, err = BackfillResourceCredentialEncryption(db)
	require.NoError(t, err)
	assert.Zero(t, n, "idempotent")
}

// The re-encryption sweep covers the new columns: in FIPS mode it moves
// them from v2 to v3.
func TestReencryptStoredCredentials_ResourceKeys(t *testing.T) {
	if fips140.Enabled() {
		t.Skip("writes v2 fixtures, which needs a standard build")
	}
	t.Setenv("TYK_AI_SECRET_KEY", resourceTestKey)
	db := setupTestDB(t)
	tool, ds, emb := resourceFixtures(t, db)

	secrets.ForceFIPSModeForTest(t)
	n, err := ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "tools", "auth_key", tool.ID)))
	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "datasources", "db_conn_api_key", ds.ID)))
	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "embedders", "api_key", emb.ID)))

	var gotDS Datasource
	require.NoError(t, db.First(&gotDS, ds.ID).Error)
	assert.Equal(t, fakeConnKey, gotDS.DBConnAPIKey)
}
