package sdk

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/authidentitypb"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// Plugins built on this SDK read the identity context and can return a
// typed subject and actor.
func TestConversions_Identity(t *testing.T) {
	id := &authidentity.IdentityContext{
		Subject:        &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified},
		AppID:          7,
		CredentialType: authidentity.CredentialAPIKey,
	}
	got := convertPBPluginContext(&pb.PluginContext{Identity: authidentitypb.ToProto(id)})
	require.NotNil(t, got.Identity)
	assert.Equal(t, id, got.Identity)
	assert.Equal(t, authidentitypb.ToProto(id), convertPluginContext(got).Identity)

	wire := convertInterfaceAuthResponse(&interfaces.AuthResponse{Authenticated: true,
		Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified},
		Actor:   &authidentity.Principal{ID: "bot"}})
	assert.Equal(t, "alice", wire.Subject.Id)
	assert.Equal(t, "verified", wire.Subject.Verification)
	assert.Equal(t, "bot", wire.Actor.Id)
	assert.Nil(t, convertInterfaceAuthResponse(&interfaces.AuthResponse{}).Subject)
}
