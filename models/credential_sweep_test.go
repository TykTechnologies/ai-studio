package models

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/fips140"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// legacyCFBValue returns plaintext as a legacy AES-CFB "$ENC/" value under
// key, as releases before the GCM format wrote it (SHA-256 of the key, a
// random IV, then the CFB stream).
func legacyCFBValue(t *testing.T, key, plaintext string) string {
	t.Helper()
	k := sha256.Sum256([]byte(key))
	block, err := aes.NewCipher(k[:])
	require.NoError(t, err)
	out := make([]byte, aes.BlockSize+len(plaintext))
	_, err = rand.Read(out[:aes.BlockSize])
	require.NoError(t, err)
	fips140.WithoutEnforcement(func() {
		cipher.NewCFBEncrypter(block, out[:aes.BlockSize]).XORKeyStream(out[aes.BlockSize:], []byte(plaintext)) //nolint:staticcheck // reproduces the legacy format for upgrade tests
	})
	return "$ENC/" + base64.URLEncoding.EncodeToString(out)
}

func rawColumn(t *testing.T, db *gorm.DB, table, column string, id any) string {
	t.Helper()
	var v string
	require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Table(table).
		Select("CAST("+column+" AS TEXT)").Where("id = ?", id).Row().Scan(&v))
	return v
}

func encVersion(s string) string {
	switch {
	case strings.HasPrefix(s, "$ENC/v3:"):
		return "v3"
	case strings.HasPrefix(s, "$ENC/v2:"):
		return "v2"
	case strings.HasPrefix(s, "$ENC/"):
		return "legacy"
	}
	return "plain"
}

// In FIPS mode the sweep moves the $ENC/ values of other tables (here an
// LLM's api_key and credential metadata, and a webhook's signing secret) to
// v3; reads still return the plaintext, and a second run changes nothing.
func TestReencryptStoredCredentials_FIPSMode(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "credentials-unit-test-key")
	testReencryptStoredCredentials(t, setupTestDB(t))
}

// The same on Postgres (DATABASE_URL), where metadata is a json column.
func TestReencryptStoredCredentials_FIPSMode_PostgreSQL(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "credentials-unit-test-key")
	db := setupPostgreSQLTestDB(t)
	// Rows other tests left behind were written under other keys; start clean.
	require.NoError(t, db.Exec("DELETE FROM llms").Error)
	require.NoError(t, db.Exec("DELETE FROM webhook_targets").Error)
	testReencryptStoredCredentials(t, db)
}

func testReencryptStoredCredentials(t *testing.T, db *gorm.DB) {
	if fips140.Enabled() {
		t.Skip("writes v2 first, as a standard build")
	}

	l := bedrockLLM("Bedrock")
	require.NoError(t, l.Create(db))
	w := &WebhookTarget{Name: "hook", URL: "https://example.com/hook", SigningSecret: "whsec-unit-test-signing"}
	require.NoError(t, db.Create(w).Error)

	require.Equal(t, "v2", encVersion(rawColumn(t, db, "llms", "api_key", l.ID)))
	require.Equal(t, "v2", encVersion(rawColumn(t, db, "webhook_targets", "signing_secret", w.ID)))

	// User text that merely contains "$ENC/" is never touched: a free-text
	// metadata value, and a scalar column holding a token inside longer text.
	const note = "note: $ENC/AAAAAAAAAAAAAAAAAAAAAAAAAAAA end"
	var meta map[string]any
	require.NoError(t, json.Unmarshal([]byte(rawColumn(t, db, "llms", "metadata", l.ID)), &meta))
	meta["note"] = note
	metaJSON, err := json.Marshal(meta)
	require.NoError(t, err)
	require.NoError(t, db.Exec("UPDATE llms SET metadata = ? WHERE id = ?", string(metaJSON), l.ID).Error)
	const header = "X-Note: $ENC/AAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	require.NoError(t, db.Exec("UPDATE webhook_targets SET headers = ? WHERE id = ?", header, w.ID).Error)

	n, err := ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Zero(t, n, "a standard build leaves v2 values alone")

	secrets.ForceFIPSModeForTest(t)
	n, err = ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Equal(t, 5, n, "api_key, two metadata credentials, the LLM's resource signing secret, the webhook signing secret")
	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "llms", "resource_signing_secret", l.ID)))

	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "llms", "api_key", l.ID)))
	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "webhook_targets", "signing_secret", w.ID)))
	raw := rawLLM(t, db, l.ID)
	assert.Equal(t, "v3", encVersion(raw.Metadata["aws_secret_access_key"].(string)))
	assert.Equal(t, "$SECRET/AWS_SESSION", raw.Metadata["aws_session_token"], "references are left alone")
	assert.Equal(t, note, raw.Metadata["note"], "free text containing a token is left alone")
	assert.Equal(t, header, rawColumn(t, db, "webhook_targets", "headers", w.ID), "a token inside longer text is left alone")

	var got LLM
	require.NoError(t, db.First(&got, l.ID).Error)
	assert.Equal(t, fakeAPIKey, got.APIKey)
	assert.Equal(t, fakeSecretKey, got.Metadata["aws_secret_access_key"])
	var gw WebhookTarget
	require.NoError(t, db.First(&gw, w.ID).Error)
	assert.Equal(t, "whsec-unit-test-signing", gw.SigningSecret)

	n, err = ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Zero(t, n, "idempotent")
}

// A value changed between the sweep's read and its write keeps the change.
func TestReencryptStoredCredentials_DoesNotRevertAConcurrentChange(t *testing.T) {
	if fips140.Enabled() {
		t.Skip("writes v2 first, as a standard build")
	}
	t.Setenv("TYK_AI_SECRET_KEY", "credentials-unit-test-key")
	db := setupTestDB(t)
	l := bedrockLLM("Bedrock")
	require.NoError(t, l.Create(db))
	stale := rawColumn(t, db, "llms", "api_key", l.ID)

	changed := secrets.MustEncryptValue(t, "sk-rotated-meanwhile")
	require.NoError(t, db.Session(&gorm.Session{NewDB: true}).Table("llms").Where("id = ?", l.ID).Update("api_key", changed).Error)

	secrets.ForceFIPSModeForTest(t)
	updated, ok := secrets.ReencryptEncValue(stale)
	require.True(t, ok)
	res := db.Exec("UPDATE llms SET api_key = ? WHERE id = ? AND CAST(api_key AS TEXT) = ?", updated, l.ID, stale)
	require.NoError(t, res.Error)
	assert.Zero(t, res.RowsAffected, "the compare-and-swap the sweep uses refuses a stale row")
	assert.Equal(t, changed, rawColumn(t, db, "llms", "api_key", l.ID))
}

// Upgrade from a release that wrote legacy AES-CFB values: a standard build's
// sweeps (the Secret table and every other encrypted column) move them to v2,
// reads return the plaintext, and a legacy value read normally afterwards
// (outside the start-up window) is refused rather than decrypted.
func TestReencryptStoredCredentials_StandardBuildMovesLegacyToV2(t *testing.T) {
	if fips140.Enabled() {
		t.Skip("a standard build")
	}
	t.Setenv("TYK_AI_SECRET_KEY", "credentials-unit-test-key")
	db := setupTestDB(t)
	legacy := func(p string) string { return legacyCFBValue(t, "credentials-unit-test-key", p) }

	l := bedrockLLM("Bedrock")
	require.NoError(t, l.Create(db))
	w := &WebhookTarget{Name: "hook", URL: "https://example.com/hook", SigningSecret: "whsec-unit-test-signing"}
	require.NoError(t, db.Create(w).Error)
	meta, err := json.Marshal(map[string]any{"aws_access_key_id": legacy(fakeAccessKey), "aws_secret_access_key": legacy(fakeSecretKey), "aws_region": "us-east-1"})
	require.NoError(t, err)
	require.NoError(t, db.Exec("UPDATE llms SET api_key = ?, metadata = ?, resource_signing_secret = ? WHERE id = ?",
		legacy(fakeAPIKey), string(meta), legacy("signing-unit-test"), l.ID).Error)
	require.NoError(t, db.Exec("UPDATE webhook_targets SET signing_secret = ? WHERE id = ?", legacy("whsec-unit-test-signing"), w.ID).Error)
	require.NoError(t, db.AutoMigrate(&secrets.Secret{}))
	sec := &secrets.Secret{VarName: "LEGACY_KEY", Value: "placeholder"}
	require.NoError(t, db.Create(sec).Error)
	require.NoError(t, db.Exec("UPDATE secrets SET value = ? WHERE id = ?", strings.TrimPrefix(legacy("sk-legacy-secret"), "$ENC/"), sec.ID).Error)
	require.Equal(t, "legacy", encVersion(rawColumn(t, db, "llms", "api_key", l.ID)))

	n, err := secrets.ReencryptLegacySecrets(db)
	require.NoError(t, err)
	assert.Equal(t, 1, n, "the Secret row")
	n, err = ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Equal(t, 5, n, "api_key, two metadata credentials, the resource signing secret, the webhook signing secret")

	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "llms", "api_key", l.ID)))
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "llms", "resource_signing_secret", l.ID)))
	assert.Equal(t, "v2", encVersion(rawColumn(t, db, "webhook_targets", "signing_secret", w.ID)))
	raw := rawLLM(t, db, l.ID)
	assert.Equal(t, "v2", encVersion(raw.Metadata["aws_secret_access_key"].(string)))
	assert.Equal(t, "v2", encVersion(raw.Metadata["aws_access_key_id"].(string)))
	assert.True(t, strings.HasPrefix(rawColumn(t, db, "secrets", "value", sec.ID), "v2:"))

	var got LLM
	require.NoError(t, db.First(&got, l.ID).Error)
	assert.Equal(t, fakeAPIKey, got.APIKey)
	assert.Equal(t, fakeSecretKey, got.Metadata["aws_secret_access_key"])
	gotSecret, err := secrets.GetSecretByID(db, sec.ID, false)
	require.NoError(t, err)
	assert.Equal(t, "sk-legacy-secret", gotSecret.Value)

	n, err = ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Zero(t, n, "idempotent")

	// A legacy value read normally after the sweep is refused.
	stray := legacy("sk-stray")
	assert.Equal(t, secrets.RefusedCredential, secrets.DecryptValue(stray))
	require.NoError(t, db.Exec("UPDATE secrets SET value = ? WHERE id = ?", strings.TrimPrefix(stray, "$ENC/"), sec.ID).Error)
	_, err = secrets.GetSecretByID(db, sec.ID, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "legacy AES-CFB value is no longer read")
}

// Key ids that older versions stored as they are get encrypted once, whatever
// the state of the credential.
func TestReencryptStoredCredentials_PlainKeyIDs(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "credentials-unit-test-key")
	db := setupTestDB(t)
	raw := map[string]string{
		"live": "org1plain", "revoked": "org1other", "none": "", "lost": secrets.RefusedCredential,
		"encrypted": secrets.MustEncryptValue(t, "org1secret"),
	}
	app := uint(0)
	for id, v := range raw {
		app++
		status := MCPCredentialActive
		if id == "revoked" {
			status = MCPCredentialRevoked
		}
		require.NoError(t, db.Create(&MCPCredential{ID: id, AppID: app, ConnectionID: 1, Status: status}).Error)
		require.NoError(t, db.Exec("UPDATE mcp_credentials SET tyk_key_plain_token = ? WHERE id = ?", v, id).Error)
	}
	n, err := ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	for id, v := range raw {
		got := rawColumn(t, db, "mcp_credentials", "tyk_key_plain_token", id)
		if id == "live" || id == "revoked" {
			assert.True(t, strings.HasPrefix(got, "$ENC/"), id)
			assert.Equal(t, v, secrets.DecryptValue(got), id)
		} else {
			assert.Equal(t, v, got, id)
		}
	}
	n, err = ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Zero(t, n)
}

// The keys of the coding-agent governance tables move with the others.
func TestReencryptStoredCredentials_GovernanceKeys(t *testing.T) {
	if fips140.Enabled() {
		t.Skip("writes v2 first, as a standard build")
	}
	t.Setenv("TYK_AI_SECRET_KEY", "credentials-unit-test-key")
	db := setupTestDB(t)
	_, private, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	key := &PolicySigningKey{ID: "k1"}
	require.NoError(t, key.SetPrivateKey(private))
	require.NoError(t, db.Create(key).Error)
	conn := &VendorConnector{Vendor: "anthropic", Name: "a"}
	require.NoError(t, conn.SetAPIKey("vendor-key"))
	require.NoError(t, db.Create(conn).Error)

	secrets.ForceFIPSModeForTest(t)
	n, err := ReencryptStoredCredentials(db)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "policy_signing_keys", "private_key_encrypted", "k1")))
	assert.Equal(t, "v3", encVersion(rawColumn(t, db, "vendor_connectors", "api_key_encrypted", conn.ID)))
	require.NoError(t, db.First(key, "id = ?", "k1").Error)
	got, err := key.PrivateKey()
	require.NoError(t, err)
	assert.Equal(t, private, got)
	require.NoError(t, db.First(conn, conn.ID).Error)
	apiKey, err := conn.APIKey()
	require.NoError(t, err)
	assert.Equal(t, "vendor-key", apiKey)
}
