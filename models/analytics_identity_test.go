package models

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A delegated token's identity context becomes the section 9 fields, with
// the derived values computed, never read.
func TestNewAnalyticsIdentity_Delegated(t *testing.T) {
	ic := &authidentity.IdentityContext{
		Subject:        &authidentity.Principal{Issuer: "https://idp.example", ID: "alice", Verification: authidentity.VerificationVerified},
		Actor:          &authidentity.Principal{Issuer: "https://idp.example", ID: "support-bot", Verification: authidentity.VerificationVerified},
		PriorActors:    []authidentity.Principal{{ID: "orchestrator"}, {Issuer: "https://idp.example", ID: "root-bot"}},
		Client:         &authidentity.Client{ID: "chat-ui"},
		AgentID:        "42",
		AgentType:      &authidentity.AgentType{ID: "claude_code", Version: "2.3.1", Source: authidentity.AgentTypeToken},
		ManagedPolicy:  &authidentity.ManagedPolicy{ID: "eng-default", Version: "7", Checksum: "sha256:x", Verification: authidentity.VerificationVerified},
		UserID:         118,
		AppID:          9,
		CredentialType: authidentity.CredentialJWT,
		TokenJTIHash:   "hmac-sha256:abc",
		SessionID:      "sess-1",
	}
	f := NewAnalyticsIdentity(ic)
	require.True(t, f.Recorded())
	assert.Equal(t, "https://idp.example", f.OnBehalfOfIssuer)
	assert.Equal(t, "verified", f.SubjectVerification)
	assert.Equal(t, "https://idp.example", f.ActingAgentIssuer)
	assert.Equal(t, "chat-ui", f.ClientID)
	require.NotNil(t, f.AgentID)
	assert.Equal(t, uint(42), *f.AgentID)
	require.NotNil(t, f.IdentityUserID)
	assert.Equal(t, uint(118), *f.IdentityUserID)
	assert.Equal(t, "on_behalf_of", f.DelegationMode)
	assert.Equal(t, "delegated", f.Assurance)
	assert.Equal(t, "jwt", f.CredentialType)
	require.NotNil(t, f.DelegationDepth)
	assert.Equal(t, 3, *f.DelegationDepth)
	require.NotNil(t, f.PriorActors)
	assert.Equal(t, `[{"id":"orchestrator"},{"iss":"https://idp.example","id":"root-bot"}]`, *f.PriorActors)
	assert.Equal(t, "claude_code", f.AgentTypeID)
	assert.Equal(t, "2.3.1", f.AgentTypeVersion)
	assert.Equal(t, "token", f.AgentTypeSource)
	assert.Equal(t, "eng-default", f.ManagedPolicyID)
	assert.Equal(t, "7", f.ManagedPolicyVersion)
	assert.Equal(t, "verified", f.ManagedPolicyVerification)
	assert.Equal(t, "sess-1", f.SessionID)
	assert.Equal(t, "1", f.IdentityContractVersion)

	e := f.Export("alice", "support-bot", 9)
	require.NotNil(t, e)
	assert.Equal(t, "alice", e.OnBehalfOf)
	assert.Equal(t, "support-bot", e.ActingAgent)
	assert.Equal(t, "42", e.AgentID)
	assert.Equal(t, "9", e.AppID)
	assert.Equal(t, "118", e.UserID, "the contract's user_id is identity_user_id")
	b, err := json.Marshal(e)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"prior_actors":[{"id":"orchestrator"},{"iss":"https://idp.example","id":"root-bot"}]`)

	// A stored value that cannot be read is left out; the rest is exported.
	broken := `[{"id":`
	f.PriorActors = &broken
	e = f.Export("alice", "support-bot", 9)
	require.NotNil(t, e)
	assert.Nil(t, e.PriorActors)
	assert.Equal(t, "118", e.UserID)
}

// An App key with no subject: as_self, key assurance, verification none;
// nothing resolved stays NULL.
func TestNewAnalyticsIdentity_AppKey(t *testing.T) {
	f := NewAnalyticsIdentity(&authidentity.IdentityContext{AppID: 3, CredentialType: authidentity.CredentialAppSecret})
	assert.Equal(t, "none", f.SubjectVerification)
	assert.Equal(t, "as_self", f.DelegationMode)
	assert.Equal(t, "key", f.Assurance)
	require.NotNil(t, f.DelegationDepth)
	assert.Zero(t, *f.DelegationDepth)
	assert.Nil(t, f.AgentID)
	assert.Nil(t, f.IdentityUserID)
	assert.Empty(t, f.ClientID)
	assert.Empty(t, f.ActingAgentIssuer)
	assert.Empty(t, f.AgentTypeID)
	assert.Empty(t, f.ManagedPolicyID)
	assert.Nil(t, f.PriorActors, "NULL without a chain")
	b, err := json.Marshal(f.Export("", "", 3))
	require.NoError(t, err)
	assert.NotContains(t, string(b), "prior_actors")
}

// No identity context: no fields at all, and no identity object.
func TestNewAnalyticsIdentity_None(t *testing.T) {
	f := NewAnalyticsIdentity(nil)
	assert.False(t, f.Recorded())
	assert.Nil(t, f.DelegationDepth)
	assert.Nil(t, f.Export("x", "y", 1))
	var zero *AnalyticsIdentity
	assert.False(t, zero.Recorded())
}

// Untrusted values are cut to their columns: long issuers, ids and session
// ids by BoundTraceIdentity (distinct values stay distinct), enum values to
// 16 bytes, and an agent id that is not an App id is dropped.
func TestNewAnalyticsIdentity_Bounded(t *testing.T) {
	long := strings.Repeat("i", 400)
	ic := &authidentity.IdentityContext{
		Subject:        &authidentity.Principal{Issuer: long, ID: "a", Verification: authidentity.Verification(strings.Repeat("v", 40))},
		Actor:          &authidentity.Principal{Issuer: long + "x", ID: "b"},
		Client:         &authidentity.Client{ID: long},
		AgentID:        "not-an-app-id",
		AgentType:      &authidentity.AgentType{ID: long, Version: long, Source: authidentity.AgentTypeSource(long)},
		ManagedPolicy:  &authidentity.ManagedPolicy{ID: long, Version: long, Verification: authidentity.Verification(long)},
		CredentialType: authidentity.CredentialType(long),
		SessionID:      long + "\xff",
	}
	f := NewAnalyticsIdentity(ic)
	for name, v := range map[string]string{
		"on_behalf_of_issuer": f.OnBehalfOfIssuer, "acting_agent_issuer": f.ActingAgentIssuer, "client_id": f.ClientID,
		"agent_type_id": f.AgentTypeID, "agent_type_version": f.AgentTypeVersion, "managed_policy_id": f.ManagedPolicyID,
		"managed_policy_version": f.ManagedPolicyVersion, "session_id": f.SessionID,
	} {
		assert.LessOrEqual(t, len(v), 255, name)
	}
	assert.NotEqual(t, f.OnBehalfOfIssuer, f.ActingAgentIssuer, "values sharing a prefix stay distinct")
	for name, v := range map[string]string{
		"subject_verification": f.SubjectVerification, "credential_type": f.CredentialType,
		"agent_type_source": f.AgentTypeSource, "managed_policy_verification": f.ManagedPolicyVerification,
	} {
		assert.LessOrEqual(t, len(v), 16, name)
	}
	assert.Nil(t, f.AgentID)
	assert.Nil(t, NewAnalyticsIdentity(&authidentity.IdentityContext{AgentID: "0"}).AgentID)
	assert.Nil(t, NewAnalyticsIdentity(&authidentity.IdentityContext{AgentID: "99999999999"}).AgentID)
}

// NUL bytes, which Postgres refuses in text, are dropped from every stored
// identity string (midsommar-clean-znqr.111).
func TestBoundTraceIdentity_DropsNUL(t *testing.T) {
	assert.Equal(t, "alice", BoundTraceIdentity("al\x00ice\x00"))
	long := strings.Repeat("a\x00", 300)
	assert.Equal(t, BoundTraceIdentity(strings.Repeat("a", 300)), BoundTraceIdentity(long), "an erasure for the same subject still matches")
	assert.NotContains(t, BoundTraceIdentity(long), "\x00")
}

// Context gives back a context the same fields are derived from, for each
// kind of caller.
func TestAnalyticsIdentity_ContextRoundTrip(t *testing.T) {
	verified := func(id string) *authidentity.Principal {
		return &authidentity.Principal{Issuer: "https://idp.example", ID: id, Verification: authidentity.VerificationVerified}
	}
	for name, ic := range map[string]*authidentity.IdentityContext{
		"delegated": {Subject: verified("alice"), Actor: verified("bot"), PriorActors: []authidentity.Principal{{Issuer: "https://idp.example", ID: "a"}, {ID: "b"}},
			Client: &authidentity.Client{ID: "chat-ui"}, AgentID: "42", UserID: 118, AppID: 9, CredentialType: authidentity.CredentialJWT, SessionID: "s",
			AgentType:     &authidentity.AgentType{ID: "claude_code", Version: "2.3.1", Source: authidentity.AgentTypeToken},
			ManagedPolicy: &authidentity.ManagedPolicy{ID: "eng", Version: "7", Verification: authidentity.VerificationVerified}},
		"client acting": {Subject: verified("alice"), Client: &authidentity.Client{ID: "chat-ui"}, UserID: 118, AppID: 9, CredentialType: authidentity.CredentialJWT},
		"asserted":      {Subject: &authidentity.Principal{ID: "bob", Verification: authidentity.VerificationAsserted}, AppID: 9, CredentialType: authidentity.CredentialAPIKey},
		"agent key":     {AgentID: "9", AppID: 9, CredentialType: authidentity.CredentialAPIKey, AgentType: &authidentity.AgentType{ID: "codex", Source: authidentity.AgentTypeRegistry}},
		"workload":      {Actor: verified("spiffe://td/ns/bot"), AgentID: "9", AppID: 9, CredentialType: authidentity.CredentialSVIDJWT},
	} {
		t.Run(name, func(t *testing.T) {
			id := &authidentity.Identity{IdentityContext: *ic}
			f := NewAnalyticsIdentity(ic)
			ctx := f.Context(id.OnBehalfOf(), id.ActingAgent(), ic.AppID)
			require.NotNil(t, ctx)
			assert.Equal(t, f, NewAnalyticsIdentity(ctx))
			back := &authidentity.Identity{IdentityContext: *ctx}
			assert.Equal(t, id.OnBehalfOf(), back.OnBehalfOf())
			assert.Equal(t, id.ActingAgent(), back.ActingAgent())
			assert.Equal(t, uint(9), back.AppID)
		})
	}

	// Fields from before prior actors were kept: their number still counts.
	depth := 3
	ctx := (&AnalyticsIdentity{IdentityContractVersion: "1", DelegationDepth: &depth}).Context("alice", "bot", 9)
	require.NotNil(t, ctx)
	assert.Equal(t, []authidentity.Principal{{ID: "unknown"}, {ID: "unknown"}}, ctx.PriorActors)

	assert.Nil(t, (&AnalyticsIdentity{}).Context("alice", "", 9), "never recorded")
	assert.Nil(t, (*AnalyticsIdentity)(nil).Context("alice", "", 9))
}
