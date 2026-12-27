package authidentity

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func verified(id string) *Principal { return &Principal{ID: id, Verification: VerificationVerified} }

func TestDelegationDepthAndMode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		c     IdentityContext
		depth int
		mode  DelegationMode
	}{
		{"nothing", IdentityContext{}, 0, DelegationAsSelf},
		{"subject only", IdentityContext{Subject: verified("alice")}, 0, DelegationOnBehalfOf},
		{"actor only", IdentityContext{Actor: verified("bot")}, 1, DelegationAsSelf},
		{"subject and actor", IdentityContext{Subject: verified("alice"), Actor: verified("bot")}, 1, DelegationOnBehalfOf},
		{"two prior actors", IdentityContext{Actor: verified("bot"), PriorActors: []Principal{{ID: "a"}, {ID: "b"}}}, 3, DelegationAsSelf},
		// Prior actors without an actor are malformed: no depth from them.
		{"prior actors, no actor", IdentityContext{PriorActors: []Principal{{ID: "a"}}}, 0, DelegationAsSelf},
		{"empty subject id", IdentityContext{Subject: &Principal{}}, 0, DelegationAsSelf},
		// A declared subject is still a subject for the mode (it is
		// recorded), never for policy.
		{"declared subject", IdentityContext{Subject: &Principal{ID: "x", Verification: VerificationDeclared}}, 0, DelegationOnBehalfOf},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.depth, tc.c.DelegationDepth())
			assert.Equal(t, tc.mode, tc.c.DelegationMode())
		})
	}
	var nilCtx *IdentityContext
	assert.Equal(t, 0, nilCtx.DelegationDepth())
	assert.Equal(t, DelegationAsSelf, nilCtx.DelegationMode())
}

func TestAssurance(t *testing.T) {
	asserted := &Principal{ID: "bob", Verification: VerificationAsserted}
	for _, tc := range []struct {
		name string
		c    IdentityContext
		want Assurance
	}{
		{"app secret", IdentityContext{CredentialType: CredentialAppSecret}, AssuranceKey},
		{"personal key with its owner verified (R7)", IdentityContext{CredentialType: CredentialAPIKey, Subject: verified("118")}, AssuranceKey},
		{"key with an asserted subject", IdentityContext{CredentialType: CredentialAPIKey, Subject: asserted}, AssuranceKey},
		{"jwt, client only", IdentityContext{CredentialType: CredentialJWT, Actor: verified("c"), Client: &Client{ID: "c"}}, AssuranceJWT},
		{"jwt, subject and client", IdentityContext{CredentialType: CredentialJWT, Subject: verified("alice"), Client: &Client{ID: "c"}}, AssuranceDelegated},
		{"jwt, subject and actor", IdentityContext{CredentialType: CredentialJWT, Subject: verified("alice"), Actor: verified("bot")}, AssuranceDelegated},
		{"jwt, subject alone", IdentityContext{CredentialType: CredentialJWT, Subject: verified("alice")}, AssuranceJWT},
		{"jwt, asserted subject and actor", IdentityContext{CredentialType: CredentialJWT, Subject: asserted, Actor: verified("bot")}, AssuranceJWT},
		{"opaque token (R6)", IdentityContext{CredentialType: CredentialOAuthOpaque, Subject: verified("118"), Client: &Client{ID: "mcp"}}, AssuranceDelegated},
		{"session (R8)", IdentityContext{CredentialType: CredentialSession, Subject: verified("118")}, AssuranceDelegated},
		{"session, no user", IdentityContext{CredentialType: CredentialSession}, AssuranceJWT},
		{"jwt-svid", IdentityContext{CredentialType: CredentialSVIDJWT, Actor: verified("spiffe://x/y")}, AssuranceAttested},
		{"x509-svid", IdentityContext{CredentialType: CredentialSVIDX509}, AssuranceAttested},
		{"mtls", IdentityContext{CredentialType: CredentialMTLS}, AssuranceAttested},
		{"no credential type", IdentityContext{Subject: verified("alice")}, ""},
		{"unknown credential type", IdentityContext{CredentialType: "magic"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { assert.Equal(t, tc.want, tc.c.Assurance()) })
	}
	var nilCtx *IdentityContext
	assert.Equal(t, Assurance(""), nilCtx.Assurance())
}

func TestAssuranceAtLeast(t *testing.T) {
	levels := []Assurance{AssuranceKey, AssuranceJWT, AssuranceDelegated, AssuranceAttested}
	for i, have := range levels {
		for j, min := range levels {
			assert.Equal(t, i >= j, have.AtLeast(min), "%s >= %s", have, min)
		}
	}
	// Unknown or empty levels fail closed, both ways.
	assert.False(t, Assurance("").AtLeast(AssuranceKey))
	assert.False(t, Assurance("root").AtLeast(AssuranceKey))
	assert.False(t, AssuranceAttested.AtLeast(""))
	assert.False(t, AssuranceAttested.AtLeast("bogus"))
}

func TestAssertSubject(t *testing.T) {
	c := IdentityContext{CredentialType: CredentialAPIKey, AgentID: "agt_1"}
	require.True(t, c.AssertSubject("bob@acme.com"))
	assert.Equal(t, &Principal{ID: "bob@acme.com", Verification: VerificationAsserted}, c.Subject)
	assert.True(t, c.SubjectAsserted())
	assert.Equal(t, AssuranceKey, c.Assurance(), "an asserted subject never raises the level")

	// It never replaces a verified subject (R9).
	v := IdentityContext{CredentialType: CredentialJWT, Subject: verified("alice")}
	assert.False(t, v.AssertSubject("mallory"))
	assert.Equal(t, "alice", v.Subject.ID)
	assert.False(t, v.SubjectAsserted())

	// A declared subject gives way to an asserted one; an empty id does
	// nothing.
	d := IdentityContext{Subject: &Principal{ID: "x", Verification: VerificationDeclared}}
	assert.False(t, d.AssertSubject(""))
	assert.True(t, d.AssertSubject("bob"))
	assert.Equal(t, VerificationAsserted, d.Subject.Verification)

	var nilCtx *IdentityContext
	assert.False(t, nilCtx.AssertSubject("bob"))
}

func TestVerifiedHelpers(t *testing.T) {
	assert.True(t, verified("a").Verified())
	assert.False(t, (&Principal{ID: "a", Verification: VerificationAsserted}).Verified())
	assert.False(t, (&Principal{Verification: VerificationVerified}).Verified())
	var p *Principal
	assert.False(t, p.Verified())

	assert.True(t, (&AgentType{ID: "claude_code", Source: AgentTypeRegistry}).Verified())
	assert.True(t, (&AgentType{ID: "claude_code", Source: AgentTypeToken}).Verified())
	assert.False(t, (&AgentType{ID: "claude_code", Source: AgentTypeDeclared}).Verified())
	assert.False(t, (&AgentType{ID: "claude_code", Source: AgentTypeDetected}).Verified())
	var at *AgentType
	assert.False(t, at.Verified())
}

// The contract section 3 example, as this package writes it.
func TestMarshalContractShape(t *testing.T) {
	c := IdentityContext{
		Subject:       &Principal{Issuer: "https://login.example.com/tenant", ID: "00u1abcd", Verification: VerificationVerified, ACR: "mfa", AMR: []string{"pwd", "otp"}},
		Actor:         &Principal{Issuer: "https://login.example.com/tenant", ID: "agent-support-bot", Verification: VerificationVerified, Parent: "blueprint-id", AgentUserID: "agent-user-oid"},
		PriorActors:   []Principal{{Issuer: "https://login.example.com/tenant", ID: "orchestrator"}},
		Client:        &Client{ID: "0oa9client"},
		AgentID:       "agt_7f3c",
		AgentType:     &AgentType{ID: "claude_code", Version: "2.3.1", Source: AgentTypeToken},
		ManagedPolicy: &ManagedPolicy{ID: "eng-default", Version: "7", Checksum: "sha256:4be1", Verification: VerificationVerified},
		UserID:        118, AppID: 42,
		CredentialType: CredentialJWT,
		TokenJTIHash:   "hmac-sha256:9b1f",
		SessionID:      "optional",

		ManagedPolicyConflict: true,
	}
	b, err := json.Marshal(c)
	require.NoError(t, err)
	assert.JSONEq(t, `{
	  "contract_version": "1",
	  "subject": {"iss": "https://login.example.com/tenant", "id": "00u1abcd", "verification": "verified", "acr": "mfa", "amr": ["pwd", "otp"]},
	  "actor": {"iss": "https://login.example.com/tenant", "id": "agent-support-bot", "verification": "verified", "parent": "blueprint-id", "agent_user_id": "agent-user-oid"},
	  "prior_actors": [{"iss": "https://login.example.com/tenant", "id": "orchestrator"}],
	  "delegation_depth": 2,
	  "delegation_mode": "on_behalf_of",
	  "client": {"id": "0oa9client"},
	  "agent_id": "agt_7f3c",
	  "agent_type": {"id": "claude_code", "version": "2.3.1", "source": "token"},
	  "managed_policy": {"id": "eng-default", "version": "7", "checksum": "sha256:4be1", "verification": "verified"},
	  "user_id": "118",
	  "app_id": "42",
	  "credential_type": "jwt",
	  "assurance": "delegated",
	  "flags": {"sender_constrained": false, "subject_asserted": false, "agent_type_conflict": false, "managed_policy_conflict": true},
	  "token_jti_hash": "hmac-sha256:9b1f",
	  "session_id": "optional"
	}`, string(b))

	// Through a pointer too, and the empty context still has the required
	// fields.
	b, err = json.Marshal(&IdentityContext{})
	require.NoError(t, err)
	assert.JSONEq(t, `{"contract_version":"1","prior_actors":[],"delegation_depth":0,"delegation_mode":"as_self",
	  "credential_type":"","flags":{"sender_constrained":false,"subject_asserted":false,"agent_type_conflict":false,"managed_policy_conflict":false}}`, string(b))

	var back IdentityContext
	require.NoError(t, json.Unmarshal(mustJSON(t, c), &back))
	assert.Equal(t, c, back)
}

// Derived values on the wire are ignored: a peer cannot raise the level,
// the depth or the mode, or set subject_asserted.
func TestUnmarshalRecomputesDerived(t *testing.T) {
	var c IdentityContext
	require.NoError(t, json.Unmarshal([]byte(`{
	  "contract_version": "1", "credential_type": "api_key",
	  "assurance": "attested", "delegation_depth": 9, "delegation_mode": "on_behalf_of",
	  "flags": {"sender_constrained": true, "subject_asserted": true}
	}`), &c))
	assert.Equal(t, AssuranceKey, c.Assurance())
	assert.Equal(t, 0, c.DelegationDepth())
	assert.Equal(t, DelegationAsSelf, c.DelegationMode())
	assert.False(t, c.SubjectAsserted())
	assert.True(t, c.SenderConstrained, "sender_constrained is an input")
}

func TestUnmarshalRefusals(t *testing.T) {
	var c IdentityContext
	assert.ErrorContains(t, json.Unmarshal([]byte(`{"contract_version":"2"}`), &c), "unsupported contract version")
	assert.ErrorContains(t, json.Unmarshal([]byte(`{"app_id":"x"}`), &c), "app_id")
	assert.ErrorContains(t, json.Unmarshal([]byte(`{"user_id":"-1"}`), &c), "user_id")
	assert.ErrorContains(t, json.Unmarshal([]byte(`{"app_id":"99999999999"}`), &c), "app_id")
	assert.Error(t, json.Unmarshal([]byte(`[]`), &c))
	// No version is read as this one.
	require.NoError(t, json.Unmarshal([]byte(`{"app_id":"7"}`), &c))
	assert.Equal(t, uint(7), c.AppID)
}

// No token or raw jti is stored anywhere: the context keeps only the jti's
// HMAC, and an unkeyed hash is never made.
func TestTokenJTIIsOnlyHashed(t *testing.T) {
	const jti = "jti-7f3c-raw-value"
	key := []byte("0123456789abcdef0123456789abcdef")

	c := IdentityContext{CredentialType: CredentialJWT}
	c.SetTokenJTI(key, jti)
	assert.True(t, strings.HasPrefix(c.TokenJTIHash, "hmac-sha256:"))
	assert.Len(t, c.TokenJTIHash, len("hmac-sha256:")+64)
	assert.NotContains(t, c.TokenJTIHash, jti)
	assert.Equal(t, c.TokenJTIHash, HashJTI(key, jti), "stable for one key")
	assert.NotEqual(t, c.TokenJTIHash, HashJTI([]byte("another key"), jti), "keyed")

	b := mustJSON(t, c)
	assert.NotContains(t, string(b), jti)

	assert.Empty(t, HashJTI(nil, jti), "no key, no hash")
	assert.Empty(t, HashJTI(key, ""))
	c.SetTokenJTI(nil, jti)
	assert.Empty(t, c.TokenJTIHash)
}

func TestIdentityAccessors(t *testing.T) {
	var nilID *Identity
	assert.Empty(t, nilID.OnBehalfOf())
	assert.Empty(t, nilID.ActingAgent())
	assert.Nil(t, nilID.Context())

	id := &Identity{}
	assert.Empty(t, id.OnBehalfOf())
	assert.Empty(t, id.ActingAgent())

	// acting_agent is the actor, or the client when there is no actor
	// (contract section 9).
	id.Client = &Client{ID: "client-1"}
	assert.Equal(t, "client-1", id.ActingAgent())
	id.Actor = verified("agent-7")
	assert.Equal(t, "agent-7", id.ActingAgent())
	id.Subject = verified("alice")
	assert.Equal(t, "alice", id.OnBehalfOf())

	id.AppID = 3
	assert.Same(t, &id.IdentityContext, id.Context())
	assert.Equal(t, uint(3), id.Context().AppID)
}

func TestErrorStatus(t *testing.T) {
	for code, status := range map[string]int{
		ErrInvalidToken:                  http.StatusUnauthorized,
		ErrInsufficientUserAuthn:         http.StatusUnauthorized,
		ErrInsufficientIdentityAssurance: http.StatusForbidden,
		ErrSubjectRequired:               http.StatusForbidden,
		ErrDelegationDepthExceeded:       http.StatusForbidden,
		ErrOnBehalfOfNotPermitted:        http.StatusForbidden,
		ErrAgentSuspended:                http.StatusForbidden,
		ErrSubjectNotEntitled:            http.StatusForbidden,
		ErrSubjectNotProvisioned:         http.StatusForbidden,
		"something_else":                 http.StatusForbidden,
	} {
		assert.Equal(t, status, NewError(code, "").Status(), code)
	}
	assert.Equal(t, "invalid_token", NewError(ErrInvalidToken, "").Error())
	assert.Equal(t, "invalid_token: act without sub", NewError(ErrInvalidToken, "act without sub").Error())
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}

// An auth plugin's subject or actor keeps "verified" only with a
// credential it validated; "asserted" and anything else is declared.
func TestFromPlugin(t *testing.T) {
	v := &Principal{Issuer: "https://idp", ID: "alice", Verification: VerificationVerified, ACR: "mfa"}
	assert.Equal(t, v, FromPlugin(v, true))
	assert.NotSame(t, v, FromPlugin(v, true))
	assert.Equal(t, VerificationDeclared, FromPlugin(v, false).Verification)
	assert.Equal(t, VerificationVerified, v.Verification, "the input is not changed")
	for _, in := range []Verification{VerificationAsserted, VerificationDeclared, VerificationNone, "", "trusted"} {
		assert.Equal(t, VerificationDeclared, FromPlugin(&Principal{ID: "x", Verification: in}, true).Verification, "%q", in)
	}
	assert.Nil(t, FromPlugin(nil, true))
	assert.Nil(t, FromPlugin(&Principal{Verification: VerificationVerified}, true))
}

func TestPrincipal_IssuedBy(t *testing.T) {
	const idp = "https://idp.example"
	for _, tc := range []struct {
		names, issuer string
		want          bool
	}{
		{idp, idp, true},
		{idp + "/", idp, true},
		{idp, idp + "//", true},
		{" " + idp + " ", idp, true},
		{idp, "https://other.example", false},
		{idp + "/realm", idp, false},
		{"HTTPS://IDP.EXAMPLE", idp, false},
		{"", idp, false},
		{idp, "", false},
		{"", "", false},
		{"/", "/", false},
	} {
		assert.Equal(t, tc.want, (&Principal{Issuer: tc.names, ID: "bot"}).IssuedBy(tc.issuer), "%q by %q", tc.names, tc.issuer)
	}
	assert.False(t, (*Principal)(nil).IssuedBy(idp))
}
