package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/fips140"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Issue #393: secrets at rest must use authenticated encryption (AES-GCM)
// with a proper KDF (scrypt + per-value salt), while legacy AES-CFB values
// remain readable for migration.

// writtenPrefix is the prefix this process writes: v2, or "v3:<iter>:" in
// FIPS mode (make test-fips).
func writtenPrefix(t *testing.T, enc string) string {
	t.Helper()
	if fipsEnabled() {
		_, encoded, ok := splitV3(enc)
		require.True(t, ok, "FIPS mode writes v3, got %q", enc)
		return strings.TrimSuffix(enc, encoded)
	}
	require.True(t, strings.HasPrefix(enc, encVersionPrefix), "standard builds write v2, got %q", enc)
	return encVersionPrefix
}

func TestEncryptProducesVersionedGCMFormat(t *testing.T) {
	enc, err := encrypt("my-key", "hello world")
	require.NoError(t, err)
	prefix := writtenPrefix(t, enc)

	// Payload must be valid base64 and long enough for salt+nonce+tag
	raw, err := base64.URLEncoding.DecodeString(strings.TrimPrefix(enc, prefix))
	require.NoError(t, err)
	assert.Greater(t, len(raw), saltLength+12, "payload must include salt, nonce, and ciphertext")
}

func TestGCMRoundTrip(t *testing.T) {
	for _, val := range []string{"", "short", "a much longer value with unicode ✓ and symbols $/%\""} {
		enc, err := encrypt("round-trip-key", val)
		require.NoError(t, err)
		dec, err := decrypt("round-trip-key", enc)
		require.NoError(t, err)
		assert.Equal(t, val, dec)
	}
}

func TestGCMWrongKeyFailsAuthentication(t *testing.T) {
	enc, err := encrypt("key-one", "sensitive")
	require.NoError(t, err)

	_, err = decrypt("key-two", enc)
	assert.Error(t, err, "decryption with the wrong key must fail authentication, not return garbage")
}

func TestGCMTamperDetection(t *testing.T) {
	enc, err := encrypt("tamper-key", "sensitive-value")
	require.NoError(t, err)

	prefix := writtenPrefix(t, enc)
	raw, err := base64.URLEncoding.DecodeString(strings.TrimPrefix(enc, prefix))
	require.NoError(t, err)
	raw[len(raw)-1] ^= 0xFF // flip a bit in the ciphertext/tag
	tampered := prefix + base64.URLEncoding.EncodeToString(raw)

	_, err = decrypt("tamper-key", tampered)
	assert.Error(t, err, "tampered ciphertext must fail authentication")
}

func TestUniqueSaltsAndNonces(t *testing.T) {
	a, err := encrypt("same-key", "same-value")
	require.NoError(t, err)
	b, err := encrypt("same-key", "same-value")
	require.NoError(t, err)
	assert.NotEqual(t, a, b, "identical inputs must produce distinct ciphertexts (random salt+nonce)")
}

// legacyCFBEncrypt replicates the pre-#393 encryption scheme
// (sha256 key derivation + AES-CFB) to prove backwards compatibility.
func legacyCFBEncrypt(t *testing.T, keyString, plaintext string) string {
	t.Helper()
	hash := sha256.Sum256([]byte(keyString))
	block, err := aes.NewCipher(hash[:])
	require.NoError(t, err)

	ciphertext := make([]byte, aes.BlockSize+len(plaintext))
	iv := ciphertext[:aes.BlockSize]
	_, err = io.ReadFull(rand.Reader, iv)
	require.NoError(t, err)

	// AES-CFB panics under fips140=only; this builds a legacy fixture.
	fips140.WithoutEnforcement(func() {
		stream := cipher.NewCFBEncrypter(block, iv) //nolint:staticcheck // intentionally reproducing legacy format
		stream.XORKeyStream(ciphertext[aes.BlockSize:], []byte(plaintext))
	})
	return base64.URLEncoding.EncodeToString(ciphertext)
}

// openLegacyReads opens a legacy read window for the test.
func openLegacyReads(t *testing.T) {
	t.Helper()
	t.Cleanup(OpenLegacyReadWindow())
}

// Legacy AES-CFB values are read by the sweep, and by normal reads only while
// a legacy read window is open (start-up until the sweep ends).
func TestLegacyCFBValuesReadOnlyInWindowOrSweep(t *testing.T) {
	if fipsEnforced() {
		t.Skip("under fips140=only legacy values are read only by the re-encryption sweep")
	}
	legacy := legacyCFBEncrypt(t, "legacy-key", "old-secret-value")

	_, err := decrypt("legacy-key", legacy)
	require.ErrorIs(t, err, errLegacyRefused, "a normal read outside the window is refused")
	assert.Contains(t, err.Error(), "re-encryption")

	dec, err := decryptForMigration("legacy-key", legacy)
	require.NoError(t, err, "the sweep reads it")
	assert.Equal(t, "old-secret-value", dec)

	closeWindow := OpenLegacyReadWindow()
	dec, err = decrypt("legacy-key", legacy)
	require.NoError(t, err, "a normal read inside the window works")
	assert.Equal(t, "old-secret-value", dec)
	closeWindow()
	closeWindow() // idempotent: does not close another window
	_, err = decrypt("legacy-key", legacy)
	assert.ErrorIs(t, err, errLegacyRefused, "refused again once the window closes")
}

func TestDecryptValueHandlesBothFormats(t *testing.T) {
	t.Setenv(midsommarSecret, "env-key")

	// Legacy "$ENC/" value written by the old code
	legacy := "$ENC/" + legacyCFBEncrypt(t, "env-key", "legacy-payload")
	assert.Equal(t, RefusedCredential, DecryptValue(legacy), "a legacy value is refused outside the sweep or the start-up window")
	if !fipsEnforced() {
		openLegacyReads(t)
		assert.Equal(t, "legacy-payload", DecryptValue(legacy))
	}

	// New value written by the current code
	fresh := MustEncryptValue(t, "fresh-payload")
	writtenPrefix(t, strings.TrimPrefix(fresh, "$ENC/"))
	assert.Equal(t, "fresh-payload", DecryptValue(fresh))
}

func TestScryptKeyDerivation(t *testing.T) {
	salt := []byte("0123456789abcdef")
	k1, err := deriveKeyScrypt("password", salt)
	require.NoError(t, err)
	assert.Len(t, k1, 32)

	// Deterministic for same input+salt
	k2, err := deriveKeyScrypt("password", salt)
	require.NoError(t, err)
	assert.Equal(t, k1, k2)

	// Different salt -> different key
	k3, err := deriveKeyScrypt("password", []byte("fedcba9876543210"))
	require.NoError(t, err)
	assert.NotEqual(t, k1, k3)

	// Different password -> different key
	k4, err := deriveKeyScrypt("other-password", salt)
	require.NoError(t, err)
	assert.NotEqual(t, k1, k4)
}

func TestReencryptLegacySecrets(t *testing.T) {
	t.Setenv(midsommarSecret, "migrate-key")

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Secret{}))

	// Seed: one legacy-format secret, one new-format secret, one empty
	legacyVal := legacyCFBEncrypt(t, "migrate-key", "legacy-secret")
	require.NoError(t, db.Create(&Secret{VarName: "LEGACY", Value: legacyVal}).Error)

	newVal, err := encrypt("migrate-key", "new-secret")
	require.NoError(t, err)
	require.NoError(t, db.Create(&Secret{VarName: "FRESH", Value: newVal}).Error)

	require.NoError(t, db.Create(&Secret{VarName: "EMPTY", Value: ""}).Error)

	migrated, err := ReencryptLegacySecrets(db)
	require.NoError(t, err)
	assert.Equal(t, 1, migrated, "only the legacy-format secret should be rewritten")

	// The legacy secret is now stored in GCM format and still decrypts
	var s Secret
	require.NoError(t, db.Where("var_name = ?", "LEGACY").First(&s).Error)
	writtenPrefix(t, s.Value) // migrated to the format this process writes

	got, err := GetSecretByVarName(db, "LEGACY", false)
	require.NoError(t, err)
	assert.Equal(t, "legacy-secret", got.Value)

	// The fresh secret is untouched
	var f Secret
	require.NoError(t, db.Where("var_name = ?", "FRESH").First(&f).Error)
	assert.Equal(t, newVal, f.Value)
}

func TestReencryptLegacySecretsInBatches(t *testing.T) {
	t.Setenv(midsommarSecret, "batch-key")

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&Secret{}))

	// Use a small batch size so the test exercises multiple batches without
	// paying for hundreds of scrypt derivations.
	orig := reencryptBatchSize
	reencryptBatchSize = 4
	defer func() { reencryptBatchSize = orig }()

	// Seed more legacy secrets than one batch holds so the batched path is
	// exercised end to end.
	total := reencryptBatchSize*2 + 3
	for i := 0; i < total; i++ {
		val := legacyCFBEncrypt(t, "batch-key", fmt.Sprintf("value-%d", i))
		require.NoError(t, db.Create(&Secret{VarName: fmt.Sprintf("S%d", i), Value: val}).Error)
	}

	migrated, err := ReencryptLegacySecrets(db)
	require.NoError(t, err)
	assert.Equal(t, total, migrated)

	// Every row is now v2 format and still decrypts to its original value
	var remaining int64
	current := encVersionPrefix
	if fipsEnabled() {
		current = encV3Prefix
	}
	require.NoError(t, db.Model(&Secret{}).Where("value NOT LIKE ?", current+"%").Count(&remaining).Error)
	assert.Zero(t, remaining, "no legacy-format rows should remain")

	got, err := GetSecretByVarName(db, fmt.Sprintf("S%d", total-1), false)
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("value-%d", total-1), got.Value)

	// Second run is a no-op
	migrated, err = ReencryptLegacySecrets(db)
	require.NoError(t, err)
	assert.Zero(t, migrated)
}

// AES-CFB has no integrity check: under another key a legacy value
// "decrypts" to random bytes. Those are refused, by normal reads inside the
// start-up window and by the sweep alike, so they never reach a vendor and
// the sweep never re-encrypts them as if they were authentic.
func TestLegacyCFBUnderAnotherKeyIsRefused(t *testing.T) {
	if fipsEnforced() {
		t.Skip("under fips140=only normal legacy reads are refused before decryption")
	}
	legacy := legacyCFBEncrypt(t, "the-key-it-was-written-with", "sk-proj-0123456789abcdefghijklmnopqrstuv")
	openLegacyReads(t)

	_, err := decrypt("another-key", legacy)
	assert.ErrorIs(t, err, errLegacyWrongKey, "a normal read inside the window")
	_, err = decryptForMigration("another-key", legacy)
	assert.ErrorIs(t, err, errLegacyWrongKey, "the sweep's read")

	dec, err := decryptForMigration("the-key-it-was-written-with", legacy)
	require.NoError(t, err)
	assert.Equal(t, "sk-proj-0123456789abcdefghijklmnopqrstuv", dec)

	assert.True(t, legacyPlaintext(`{"a":"b",`+"\n\t"+`"c":"ü"}`+"\r\n"), "JSON documents and non-ASCII text are text")
	assert.False(t, legacyPlaintext("sk-\x00abc"), "a control byte")
	assert.False(t, legacyPlaintext("sk-\xffabc"), "invalid UTF-8")
}
