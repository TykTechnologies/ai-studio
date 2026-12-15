package api

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// Response plugins get the request's identity context.
func TestResponsePluginContext_CarriesTheIdentity(t *testing.T) {
	id := &authidentity.IdentityContext{
		Subject:        &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified},
		Client:         &authidentity.Client{ID: "chat-ui"},
		AppID:          7,
		CredentialType: authidentity.CredentialOAuthOpaque,
	}
	pbCtx := convertPluginContextToPB(&proxy.PluginContext{RequestID: "r", AppID: 7, Identity: id})
	require.NotNil(t, pbCtx.Identity)
	assert.Equal(t, "alice", pbCtx.Identity.Subject.Id)
	assert.Equal(t, "chat-ui", pbCtx.Identity.ClientId)
	assert.Equal(t, "delegated", pbCtx.Identity.Assurance)

	assert.Nil(t, convertPluginContextToPB(&proxy.PluginContext{RequestID: "r"}).Identity)
}
