package eventbridge

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOAuthTokensRevokedWireFormat(t *testing.T) {
	hash := strings.Repeat("ab", 32)
	b, err := json.Marshal(OAuthTokensRevoked{Hashes: []string{hash}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"hashes":["`+hash+`"]}`, string(b))
	assert.Equal(t, "oauth.tokens.revoked", OAuthTokensRevokedTopic)

	r, err := ParseOAuthTokensRevoked(b)
	require.NoError(t, err)
	assert.Equal(t, []string{hash}, r.Hashes)

	for _, bad := range []string{`nope`, `{}`, `{"hashes":[]}`, `{"hashes":["short"]}`, `{"hashes":["` + strings.Repeat("zz", 32) + `"]}`, `{"hashes":["sha256:` + hash + `"]}`} {
		_, err := ParseOAuthTokensRevoked(json.RawMessage(bad))
		assert.Error(t, err, bad)
	}
}

// Only Studio raises oauth.tokens.revoked: plugins cannot publish it.
func TestOAuthTokensRevokedIsReserved(t *testing.T) {
	assert.True(t, IsCredentialTopic(OAuthTokensRevokedTopic))
	assert.Contains(t, PluginPublishRefusal(OAuthTokensRevokedTopic), OAuthTokensRevokedTopic)
	assert.Contains(t, PluginPublishRefusal(CredentialChangedTopic), CredentialChangedTopic)
}

// TAS-84 znqr.198: plugins cannot send provision requests (they carry a
// token, and use up the hub's provisioning slots).
func TestPluginPublishRefusal_TokenUserProvision(t *testing.T) {
	assert.Contains(t, PluginPublishRefusal(TokenUserProvisionTopic), "Microgateway only")
	assert.Contains(t, PluginPublishRefusal(IdentityDenialTopic), "Microgateway only")
	assert.Equal(t, "tokenauth.user.provision", TokenUserProvisionTopic)
}
