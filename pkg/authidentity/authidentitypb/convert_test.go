package authidentitypb

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func full() *authidentity.IdentityContext {
	return &authidentity.IdentityContext{
		Subject:        &authidentity.Principal{Issuer: "https://idp", ID: "alice", Verification: authidentity.VerificationVerified, ACR: "mfa", AMR: []string{"pwd", "otp"}},
		Actor:          &authidentity.Principal{Issuer: "https://idp", ID: "bot", Verification: authidentity.VerificationVerified, Parent: "blueprint", AgentUserID: "agent-user-oid"},
		PriorActors:    []authidentity.Principal{{Issuer: "https://idp", ID: "orchestrator"}},
		Client:         &authidentity.Client{ID: "chat-ui"},
		AgentID:        "17",
		AgentType:      &authidentity.AgentType{ID: "claude_code", Version: "2.3.1", Source: authidentity.AgentTypeToken},
		ManagedPolicy:  &authidentity.ManagedPolicy{ID: "eng", Version: "7", Checksum: "sha256:ab", Verification: authidentity.VerificationVerified},
		UserID:         118,
		AppID:          42,
		CredentialType: authidentity.CredentialJWT,
		TokenJTIHash:   "hmac-sha256:9b1f",
		SessionID:      "s-1",

		AgentTypeConflict: true,
	}
}

func TestRoundTrip(t *testing.T) {
	c := full()
	p := ToProto(c)
	assert.Equal(t, "1", p.ContractVersion)
	assert.Equal(t, uint32(2), p.DelegationDepth)
	assert.Equal(t, "on_behalf_of", p.DelegationMode)
	assert.Equal(t, "delegated", p.Assurance)
	assert.False(t, p.SubjectAsserted)
	assert.Equal(t, "chat-ui", p.ClientId)

	// Through the wire.
	b, err := proto.Marshal(p)
	require.NoError(t, err)
	var back pb.IdentityContextProto
	require.NoError(t, proto.Unmarshal(b, &back))
	assert.Equal(t, c, FromProto(&back))

	assert.Nil(t, ToProto(nil))
	assert.Nil(t, FromProto(nil))
	assert.Equal(t, &authidentity.IdentityContext{}, FromProto(&pb.IdentityContextProto{}), "an empty context from an edge that sent no version")
}

// The derived values an edge sends are not believed: the hub recomputes
// them from the inputs.
func TestFromProtoRecomputesDerived(t *testing.T) {
	c := FromProto(&pb.IdentityContextProto{
		ContractVersion: "1", CredentialType: "api_key",
		Assurance: "attested", DelegationDepth: 7, DelegationMode: "on_behalf_of", SubjectAsserted: true,
	})
	require.NotNil(t, c)
	assert.Equal(t, authidentity.AssuranceKey, c.Assurance())
	assert.Equal(t, 0, c.DelegationDepth())
	assert.Equal(t, authidentity.DelegationAsSelf, c.DelegationMode())
	assert.False(t, c.SubjectAsserted())
}

// Edge values are untrusted: unknown enum values read as the least trusted,
// strings and lists are bounded, a foreign contract version is dropped.
func TestFromProtoBounds(t *testing.T) {
	long := strings.Repeat("é", 200) // 400 bytes
	var amr []string
	var prior []*pb.IdentityPrincipalProto
	for i := 0; i < 40; i++ {
		amr = append(amr, "m")
		prior = append(prior, &pb.IdentityPrincipalProto{Id: "p", Verification: "verified", Acr: "x"})
	}
	c := FromProto(&pb.IdentityContextProto{
		ContractVersion: "1",
		Subject:         &pb.IdentityPrincipalProto{Id: long, Verification: "super-verified", Amr: amr},
		Actor:           &pb.IdentityPrincipalProto{Verification: "verified"}, // no id: no actor
		PriorActors:     append(prior, nil),
		CredentialType:  "root",
		AgentType:       &pb.IdentityAgentTypeProto{Id: "claude_code", Source: "trusted"},
		ManagedPolicy:   &pb.IdentityManagedPolicyProto{Id: "eng", Verification: "certain"},
		UserId:          1 << 40,
		AppId:           1 << 33,
	})
	require.NotNil(t, c)
	assert.LessOrEqual(t, len(c.Subject.ID), 255)
	assert.True(t, strings.HasPrefix(long, c.Subject.ID))
	assert.Equal(t, authidentity.VerificationNone, c.Subject.Verification)
	assert.False(t, c.Subject.Verified())
	assert.Len(t, c.Subject.AMR, 16)
	assert.Nil(t, c.Actor)
	assert.Len(t, c.PriorActors, 16)
	assert.Equal(t, authidentity.Principal{ID: "p"}, c.PriorActors[0], "a prior actor keeps its issuer and id only")
	assert.Equal(t, authidentity.CredentialType(""), c.CredentialType)
	assert.Equal(t, authidentity.Assurance(""), c.Assurance())
	assert.Equal(t, authidentity.AgentTypeSource(""), c.AgentType.Source)
	assert.False(t, c.AgentType.Verified())
	assert.Equal(t, authidentity.VerificationNone, c.ManagedPolicy.Verification)
	assert.Zero(t, c.UserID)
	assert.Zero(t, c.AppID)

	assert.Nil(t, FromProto(&pb.IdentityContextProto{ContractVersion: "2", AppId: 1}))
	// An agent type or policy with no id is dropped.
	c = FromProto(&pb.IdentityContextProto{AgentType: &pb.IdentityAgentTypeProto{Source: "token"}, ManagedPolicy: &pb.IdentityManagedPolicyProto{Verification: "verified"}})
	assert.Nil(t, c.AgentType)
	assert.Nil(t, c.ManagedPolicy)
}

// No token or raw jti crosses the wire: the proto has no field for one,
// and the jti travels only as its HMAC.
func TestNoRawJTIOnTheWire(t *testing.T) {
	const jti = "raw-jti-value-123"
	c := full()
	c.SetTokenJTI([]byte("k"), jti)
	b, err := proto.Marshal(ToProto(c))
	require.NoError(t, err)
	assert.NotContains(t, string(b), jti)
}
