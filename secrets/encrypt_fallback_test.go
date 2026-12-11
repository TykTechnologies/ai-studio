package secrets

import (
	"strings"
	"testing"

	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// C-M4: nothing is stored unencrypted, and a value that does not decrypt is
// never handed out as its ciphertext.

func TestEncryptionKeyConfigured(t *testing.T) {
	t.Setenv(midsommarSecret, "")
	assert.False(t, EncryptionKeyConfigured())

	t.Setenv(midsommarSecret, "some-key")
	assert.True(t, EncryptionKeyConfigured())
}

func TestEncryptValueWithoutKeyIsAnError(t *testing.T) {
	t.Setenv(midsommarSecret, "")
	got, err := EncryptValue("my-plaintext-secret")
	assert.ErrorIs(t, err, ErrEncryptionKeyRequired)
	assert.Empty(t, got, "no plaintext fallback")

	// Empty and redacted values have nothing to encrypt.
	for _, v := range []string{"", "[redacted]"} {
		got, err := EncryptValue(v)
		assert.NoError(t, err)
		assert.Equal(t, v, got)
	}
}

func TestEncryptValueRefusesTheRefusedMarker(t *testing.T) {
	t.Setenv(midsommarSecret, "a-real-key")
	_, err := EncryptValue(RefusedCredential)
	assert.ErrorIs(t, err, ErrRefusedCredentialSave)
}

func TestEncryptValueRoundTrip(t *testing.T) {
	t.Setenv(midsommarSecret, "a-real-key")
	got, err := EncryptValue("my-secret")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(got, "$ENC/"))
	assert.Equal(t, "my-secret", DecryptValue(got))
}

func TestDecryptValueFailureIsRefused(t *testing.T) {
	t.Setenv(midsommarSecret, "key-one")
	enc := MustEncryptValue(t, "upstream-api-key")

	hook := logtest.NewGlobal()
	defer hook.Reset()

	t.Setenv(midsommarSecret, "key-two")
	assert.Equal(t, RefusedCredential, DecryptValue(enc), "another key")
	t.Setenv(midsommarSecret, "")
	assert.Equal(t, RefusedCredential, DecryptValue(enc), "no key")
	t.Setenv(midsommarSecret, "key-one")
	assert.Equal(t, RefusedCredential, DecryptValue("$ENC/v2:not-base64!"), "tampered")

	for _, e := range hook.AllEntries() {
		assert.NotContains(t, e.Message, enc, "the stored value is never logged")
		assert.NotContains(t, e.Message, "upstream-api-key")
	}
	assert.Equal(t, "plain", DecryptValue("plain"), "an unencrypted value reads as is")
}

func TestCheckEncryptionKey(t *testing.T) {
	assert.ErrorIs(t, CheckEncryptionKey(""), ErrEncryptionKeyRequired)
	assert.ErrorIs(t, CheckEncryptionKey("   "), ErrEncryptionKeyRequired)
	for _, p := range append([]string{"__REPLACE_WITH_RANDOM_SECRET_KEY__"}, placeholderKeys...) {
		err := CheckEncryptionKey(p)
		if assert.Error(t, err, p) {
			assert.Contains(t, err.Error(), "openssl rand -hex 32")
			assert.NotContains(t, err.Error(), "\n", "one line")
		}
	}
	assert.Contains(t, ErrEncryptionKeyRequired.Error(), "openssl rand -hex 32")
	assert.Error(t, CheckEncryptionKey("dev-secret-key-change-in-production"), "the dev and UI-test compose fallback (TAS-92 QA)")
	assert.NoError(t, CheckEncryptionKey("ad115047f87092ae29e1270b6323ea71"), "the dev template key is not refused (lead decision 2026-12-09)")
	assert.NoError(t, CheckEncryptionKey("3f1c0e9a7b2d4c6e8f0a1b2c3d4e5f60"))
}

// The implicit test-binary key is public: accepted in tests, where it is
// the default, and refused by a real Studio.
func TestCheckEncryptionKey_TestBinaryKey(t *testing.T) {
	assert.NoError(t, CheckEncryptionKey(testEncryptionKey))
	orig := inTestBinary
	inTestBinary = func() bool { return false }
	t.Cleanup(func() { inTestBinary = orig })
	err := CheckEncryptionKey(testEncryptionKey)
	if assert.Error(t, err) {
		assert.Contains(t, err.Error(), "openssl rand -hex 32")
		assert.NotContains(t, err.Error(), "\n", "one line")
	}
}
