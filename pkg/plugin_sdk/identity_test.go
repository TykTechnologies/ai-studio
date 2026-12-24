package plugin_sdk

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/authidentitypb"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// identityPlugin records the identity its PostAuth and response hooks saw.
type identityPlugin struct {
	BasePlugin
	postAuth, headers, body *authidentity.IdentityContext
}

func (p *identityPlugin) HandlePostAuth(ctx Context, _ *pb.EnrichedRequest) (*pb.PluginResponse, error) {
	p.postAuth = ctx.Identity
	return &pb.PluginResponse{}, nil
}

func (p *identityPlugin) OnBeforeWriteHeaders(ctx Context, _ *pb.HeadersRequest) (*pb.HeadersResponse, error) {
	p.headers = ctx.Identity
	return &pb.HeadersResponse{}, nil
}

func (p *identityPlugin) OnBeforeWrite(ctx Context, _ *pb.ResponseWriteRequest) (*pb.ResponseWriteResponse, error) {
	p.body = ctx.Identity
	return &pb.ResponseWriteResponse{}, nil
}

func sdkTestIdentity() *authidentity.IdentityContext {
	return &authidentity.IdentityContext{
		Subject:        &authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified},
		Actor:          &authidentity.Principal{Issuer: "https://idp", ID: "bot", Verification: authidentity.VerificationVerified},
		Client:         &authidentity.Client{ID: "chat-ui"},
		AgentType:      &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeDeclared},
		AppID:          7,
		CredentialType: authidentity.CredentialJWT,
	}
}

// A plugin sees the request's identity context in its PostAuth and
// response hooks, in both runtimes.
func TestPluginSeesIdentity(t *testing.T) {
	for _, rt := range []RuntimeType{RuntimeStudio, RuntimeGateway} {
		t.Run(string(rt), func(t *testing.T) {
			want := sdkTestIdentity()
			wire := authidentitypb.ToProto(want)
			p := &identityPlugin{}
			w := newPluginServerWrapper(p, rt, nil)
			ctx := context.Background()

			_, err := w.ProcessPostAuth(ctx, &pb.EnrichedRequest{
				Request:  &pb.PluginRequest{Context: &pb.PluginContext{AppId: 7, Identity: wire}},
				Identity: wire,
			})
			require.NoError(t, err)
			assert.Equal(t, want, p.postAuth)
			assert.Equal(t, authidentity.AssuranceDelegated, p.postAuth.Assurance())
			assert.Equal(t, "alice", p.postAuth.Subject.ID)
			assert.Equal(t, "bot", p.postAuth.Actor.ID)

			_, err = w.OnBeforeWriteHeaders(ctx, &pb.HeadersRequest{Context: &pb.PluginContext{Identity: wire}})
			require.NoError(t, err)
			assert.Equal(t, want, p.headers)

			_, err = w.OnBeforeWrite(ctx, &pb.ResponseWriteRequest{Context: &pb.PluginContext{Identity: wire}})
			require.NoError(t, err)
			assert.Equal(t, want, p.body)
		})
	}
}

// A host that sets the identity only on the EnrichedRequest, or not at all.
func TestPostAuthIdentityFallbacks(t *testing.T) {
	p := &identityPlugin{}
	w := newPluginServerWrapper(p, RuntimeGateway, nil)
	_, err := w.ProcessPostAuth(context.Background(), &pb.EnrichedRequest{Identity: authidentitypb.ToProto(sdkTestIdentity())})
	require.NoError(t, err)
	require.NotNil(t, p.postAuth)
	assert.Equal(t, "alice", p.postAuth.Subject.ID)

	_, err = w.ProcessPostAuth(context.Background(), &pb.EnrichedRequest{Request: &pb.PluginRequest{}})
	require.NoError(t, err)
	assert.Nil(t, p.postAuth, "no identity before authentication")
}

func TestIdentityPrincipal(t *testing.T) {
	got := IdentityPrincipal(authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified})
	assert.Equal(t, &pb.IdentityPrincipalProto{Iss: "https://idp", Id: "alice", Verification: "verified"}, got)
}
