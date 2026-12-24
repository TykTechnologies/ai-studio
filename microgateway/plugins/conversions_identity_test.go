package plugins

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/gatewayplugin/interfaces"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func testIdentity() *authidentity.IdentityContext {
	return &authidentity.IdentityContext{
		Subject:        &authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified},
		Actor:          &authidentity.Principal{ID: "bot", Verification: authidentity.VerificationVerified},
		Client:         &authidentity.Client{ID: "chat-ui"},
		AppID:          7,
		CredentialType: authidentity.CredentialJWT,
	}
}

// The identity context reaches a gRPC plugin as typed fields, on the
// plugin context and on the post-auth request.
func TestConversions_CarryTheIdentity(t *testing.T) {
	id := testIdentity()
	pbCtx := convertPluginContext(&interfaces.PluginContext{RequestID: "r", Identity: id})
	require.NotNil(t, pbCtx.Identity)
	assert.Equal(t, "alice", pbCtx.Identity.Subject.Id)
	assert.Equal(t, "delegated", pbCtx.Identity.Assurance)
	assert.Equal(t, id, convertPBPluginContext(pbCtx).Identity)

	enriched := convertEnrichedRequest(&interfaces.EnrichedRequest{
		PluginRequest: &interfaces.PluginRequest{Method: "POST"}, AppID: "7", Authenticated: true,
	}, pbCtx)
	assert.Same(t, pbCtx.Identity, enriched.Identity)
	assert.Same(t, pbCtx.Identity, enriched.Request.Context.Identity)

	// Before authentication there is none.
	assert.Nil(t, convertPluginContext(&interfaces.PluginContext{RequestID: "r"}).Identity)
	assert.Nil(t, convertEnrichedRequest(&interfaces.EnrichedRequest{}, nil).Identity)
}

// An auth plugin's typed subject and actor come back from the wire.
func TestConversions_AuthResponsePrincipals(t *testing.T) {
	in := &interfaces.AuthResponse{Authenticated: true, AppID: "7",
		Subject: &authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified},
		Actor:   &authidentity.Principal{ID: "bot", Verification: authidentity.VerificationDeclared}}
	wire := convertInterfaceAuthResponse(in)
	assert.Equal(t, &pb.IdentityPrincipalProto{Iss: "https://idp", Id: "alice", Verification: "verified"}, wire.Subject)
	back := convertAuthResponse(wire)
	assert.Equal(t, in.Subject, back.Subject)
	assert.Equal(t, in.Actor, back.Actor)

	// None set, none read; an unknown verification reads as none.
	assert.Nil(t, convertAuthResponse(&pb.AuthResponse{Authenticated: true}).Subject)
	odd := convertAuthResponse(&pb.AuthResponse{Subject: &pb.IdentityPrincipalProto{Id: "x", Verification: "trusted"}})
	assert.Equal(t, authidentity.VerificationNone, odd.Subject.Verification)
}
