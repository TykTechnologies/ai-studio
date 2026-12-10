package proxy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/fips140"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/secrets"
)

// legacyCFBAPIKey returns plaintext as a legacy AES-CFB "$ENC/" value under
// key, as releases before the GCM format (2.3.1 and older) wrote it.
func legacyCFBAPIKey(t *testing.T, key, plaintext string) string {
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

// TAS-92 QA defect 1 (C-L7). A 2.3.1 database holds an LLM api_key as a
// legacy AES-CFB value. Studio starts with the right key: the start-up sweep
// moves it to v2 (AES-GCM) and the vendor gets the key. Studio restarts with
// a wrong key: the value no longer decrypts and nothing credential-shaped
// reaches the vendor. And if the very first start uses a wrong key, the CFB
// value (which has no integrity check) is neither sent nor re-encrypted, so
// a later start with the right key still migrates it.
func TestLegacyCFBLLMKeyAcrossUpgradeAndWrongKeyRestart(t *testing.T) {
	if fips140.Enabled() {
		t.Skip("a standard build; FIPS mode has its own sweep tests")
	}
	const rightKey, wrongKey = "the-right-secret-key-for-cfb", "a-wrong-secret-key-for-cfb!!"
	const vendorKey = "sk-proj-legacy-cfb-vendor-key-0123456789"
	t.Setenv("TYK_AI_SECRET_KEY", rightKey)

	h := newFailoverHarness(t, serveOpenAIText("ok"), serveOpenAIText("unused"), func(primary, _ *models.LLM) {
		primary.Failover = models.LLMFailover{}
	})
	// The row as 2.3.1 left it.
	legacy := legacyCFBAPIKey(t, rightKey, vendorKey)
	require.NoError(t, h.db.Exec("UPDATE llms SET api_key = ? WHERE id = ?", legacy, h.primary.ID).Error)

	rawKey := func() string {
		var v string
		require.NoError(t, h.db.Raw("SELECT api_key FROM llms WHERE id = ?", h.primary.ID).Scan(&v).Error)
		return v
	}
	// start is what Studio does at start-up: legacy reads are allowed until
	// the background sweep ends, then the proxy loads its LLMs.
	setKey := func(key string) {
		t.Setenv("TYK_AI_SECRET_KEY", key)
		// App credentials are looked up by a hash keyed with the secret key;
		// re-key the App's so the request authenticates and reaches the
		// LLM's credential, which is what this test checks.
		require.NoError(t, h.db.Exec("UPDATE credentials SET secret_hash = ? WHERE id = ?", secrets.LookupHash(h.apiKey), h.app.CredentialID).Error)
	}
	start := func(key string) {
		setKey(key)
		closeWindow := secrets.OpenLegacyReadWindow()
		defer closeWindow()
		_, err := models.ReencryptStoredCredentials(h.db)
		require.NoError(t, err)
		require.NoError(t, h.proxy.loadResources())
	}
	// call sends one chat request and returns the Authorization header the
	// vendor received, if the request reached it.
	call := func() (auth string, reached bool) {
		before := len(h.primaryVendor.calls())
		h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
		calls := h.primaryVendor.calls()
		if len(calls) == before {
			return "", false
		}
		return calls[len(calls)-1].Headers.Get("Authorization"), true
	}
	// assertNothingCredentialShaped: the App authenticates, the LLM's key is
	// refused with a 502, and the vendor gets no request (so neither the key
	// nor what a wrong key decrypts it to).
	assertNothingCredentialShaped := func(stage string) {
		t.Helper()
		before := len(h.primaryVendor.calls())
		resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody)
		assert.Equal(t, http.StatusBadGateway, resp.StatusCode, "%s: %s", stage, body)
		assert.Contains(t, string(body), "credential", stage)
		assert.Len(t, h.primaryVendor.calls(), before, "%s: a request reached the vendor", stage)
	}

	// First start with a wrong key while the value is still CFB: refused,
	// and left as it was for the right key.
	start(wrongKey)
	assert.Equal(t, legacy, rawKey(), "the sweep must not re-encrypt what a wrong key decrypts to")
	assertNothingCredentialShaped("first start, wrong key")

	// Upgrade with the right key: the sweep moves the value to v2 and the
	// vendor gets the key.
	start(rightKey)
	require.True(t, strings.HasPrefix(rawKey(), "$ENC/v2:"), "swept to v2: %q", rawKey())
	auth, reached := call()
	require.True(t, reached)
	assert.Equal(t, "Bearer "+vendorKey, auth)

	// Restart with a wrong key: v2 does not decrypt; nothing goes upstream
	// but the refusal marker.
	start(wrongKey)
	assertNothingCredentialShaped("restart, wrong key")

	// A legacy value read normally after the sweep (outside the window) is
	// refused too, even under the right key.
	setKey(rightKey)
	require.NoError(t, h.db.Exec("UPDATE llms SET api_key = ? WHERE id = ?", legacyCFBAPIKey(t, rightKey, vendorKey), h.primary.ID).Error)
	require.NoError(t, h.proxy.loadResources())
	assertNothingCredentialShaped("legacy value after the sweep")
}
