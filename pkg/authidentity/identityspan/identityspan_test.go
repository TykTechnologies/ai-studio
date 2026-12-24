package identityspan

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// withUserIDPolicy sets the user-id policy for one test and restores the
// default (hashed, no hasher) afterwards.
func withUserIDPolicy(t *testing.T, mode string, hash func(string) string) {
	t.Helper()
	SetUserIDMode(mode)
	SetUserIDHasher(hash)
	t.Cleanup(func() {
		SetUserIDMode(UserIDModeHashed)
		SetUserIDHasher(nil)
	})
}

func attrMap(kvs []attribute.KeyValue) map[string]attribute.Value {
	out := map[string]attribute.Value{}
	for _, kv := range kvs {
		out[string(kv.Key)] = kv.Value
	}
	return out
}

// delegated is the contract's rfc8693-delegated-nested vector, resolved to
// an Agent App and a Studio user, with a session and a hashed jti.
func delegated() *authidentity.Identity {
	id := &authidentity.Identity{Method: authidentity.MethodToken}
	id.Subject = &authidentity.Principal{Issuer: "https://idp.example", ID: "alice", Verification: authidentity.VerificationVerified}
	id.Actor = &authidentity.Principal{Issuer: "https://idp.example", ID: "support-bot", Verification: authidentity.VerificationVerified}
	id.PriorActors = []authidentity.Principal{{Issuer: "https://idp.example", ID: "orchestrator"}}
	id.Client = &authidentity.Client{ID: "chat-ui"}
	id.AgentID = "17"
	id.AgentType = &authidentity.AgentType{ID: "claude_code", Version: "2.3.1", Source: authidentity.AgentTypeToken}
	id.ManagedPolicy = &authidentity.ManagedPolicy{ID: "eng-default", Version: "7", Checksum: "sha256:4be1", Verification: authidentity.VerificationVerified}
	id.UserID = 118
	id.AppID = 42
	id.CredentialType = authidentity.CredentialJWT
	id.SessionID = "sess-1"
	id.SetTokenJTI([]byte("k"), "raw-jti-value")
	return id
}

func TestAttributes_Delegated(t *testing.T) {
	withUserIDPolicy(t, UserIDModeRaw, nil)
	got := attrMap(Attributes(delegated(), "Support bot"))

	want := map[string]string{
		AttrUserID:                    "alice",
		AttrContractVersion:           "1",
		AttrAppID:                     "42",
		AttrAgentID:                   "17",
		AttrAgentName:                 "Support bot",
		AttrAgentTypeID:               "claude_code",
		AttrAgentTypeVersion:          "2.3.1",
		AttrAgentTypeSource:           "token",
		AttrManagedPolicyID:           "eng-default",
		AttrManagedPolicyVersion:      "7",
		AttrManagedPolicyVerification: "verified",
		AttrDelegationMode:            "on_behalf_of",
		AttrIdentityUserID:            "118",
		AttrConversationID:            "sess-1",
		AttrSubjectIssuer:             "https://idp.example",
		AttrSubjectVerification:       "verified",
		AttrActorID:                   "support-bot",
		AttrActorIssuer:               "https://idp.example",
		AttrClientID:                  "chat-ui",
		AttrAssurance:                 "delegated",
		AttrCredentialType:            "jwt",
		AttrPriorActors:               `[{"iss":"https://idp.example","id":"orchestrator"}]`,
	}
	for k, v := range want {
		require.Contains(t, got, k)
		assert.Equal(t, v, got[k].AsString(), k)
	}
	require.Contains(t, got, AttrDelegationDepth)
	assert.Equal(t, attribute.INT64, got[AttrDelegationDepth].Type())
	assert.EqualValues(t, 2, got[AttrDelegationDepth].AsInt64())
	assert.Len(t, got, len(want)+1)

	// Never the jti (raw or hashed), and never a checksum or anything that
	// is not a section 8 attribute.
	for k, v := range got {
		assert.NotContains(t, v.Emit(), "raw-jti-value", k)
		assert.NotContains(t, v.Emit(), "hmac-sha256:", k)
		assert.NotContains(t, v.Emit(), "sha256:4be1", k)
	}
}

func TestAttributes_AppSecretAsSelf(t *testing.T) {
	id := &authidentity.Identity{Method: authidentity.MethodAppKey}
	id.AppID = 7
	id.CredentialType = authidentity.CredentialAppSecret
	got := attrMap(Attributes(id, "ignored without an agent"))

	assert.Equal(t, "none", got[AttrSubjectVerification].AsString())
	assert.Equal(t, "as_self", got[AttrDelegationMode].AsString())
	assert.Equal(t, "key", got[AttrAssurance].AsString())
	assert.Equal(t, "app_secret", got[AttrCredentialType].AsString())
	assert.EqualValues(t, 0, got[AttrDelegationDepth].AsInt64())
	assert.Equal(t, "7", got[AttrAppID].AsString())
	for _, k := range []string{AttrUserID, AttrIdentityUserID, AttrSubjectIssuer, AttrActorID, AttrActorIssuer,
		AttrClientID, AttrAgentID, AttrAgentName, AttrAgentTypeID, AttrManagedPolicyID, AttrConversationID} {
		assert.NotContains(t, got, k)
	}
}

func TestAttributes_AssertedSubject(t *testing.T) {
	id := &authidentity.Identity{Method: authidentity.MethodAppKey}
	id.CredentialType = authidentity.CredentialAPIKey
	id.AgentID = "9"
	require.True(t, id.AssertSubject("bob@acme.com"))
	got := attrMap(Attributes(id, ""))
	assert.Equal(t, "asserted", got[AttrSubjectVerification].AsString())
	assert.Equal(t, "key", got[AttrAssurance].AsString())
	assert.Equal(t, "9", got[AttrAgentID].AsString())
	assert.NotContains(t, got, AttrAgentName)
}

func TestAttributes_NilIdentity(t *testing.T) {
	assert.Nil(t, Attributes(nil, "x"))
	assert.Nil(t, Fields(nil, "x"))
	assert.Nil(t, Attributes((*authidentity.Identity)(nil), "x"))
}

// user.id follows AGENT_TRACING_EXPORT_USER_ID_MODE; tyk.identity.user.id
// (the Studio user id) is sent in every mode.
func TestAttributes_UserIDModes(t *testing.T) {
	hash := func(s string) string { return "pseudo(" + s + ")" }
	cases := []struct {
		name, mode string
		hash       func(string) string
		want       string // "" = no user.id
	}{
		{"hashed with the Enterprise pseudonymiser", UserIDModeHashed, hash, "pseudo(alice)"},
		{"hashed without one (CE) fails closed", UserIDModeHashed, nil, ""},
		{"raw is an admin opt-in", UserIDModeRaw, nil, "alice"},
		{"raw ignores the pseudonymiser", UserIDModeRaw, hash, "alice"},
		{"off", UserIDModeOff, hash, ""},
		{"an unknown mode is hashed", "bogus", nil, ""},
		{"an unknown mode is hashed (with a pseudonymiser)", "bogus", hash, "pseudo(alice)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withUserIDPolicy(t, tc.mode, tc.hash)
			got := attrMap(Attributes(delegated(), ""))
			if tc.want == "" {
				assert.NotContains(t, got, AttrUserID)
			} else {
				assert.Equal(t, tc.want, got[AttrUserID].AsString())
			}
			assert.Equal(t, "118", got[AttrIdentityUserID].AsString())
		})
	}
}

func recorder(t *testing.T) (*tracetest.SpanRecorder, *sdktrace.TracerProvider) {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	return rec, sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
}

func TestRecordDeny(t *testing.T) {
	rec, tp := recorder(t)
	_, span := tp.Tracer("t").Start(context.Background(), "hop")
	RecordDeny(span, delegated(), authidentity.NewError(authidentity.ErrAgentSuspended, "agent 17 suspended by admin"))
	span.End()

	got := attrMap(rec.Ended()[0].Attributes())
	assert.Equal(t, DecisionDeny, got[AttrDecision].AsString())
	assert.Equal(t, "agent_suspended", got[AttrDenyReason].AsString())
	assert.Equal(t, "17", got[AttrAgentID].AsString())
	for k, v := range got {
		assert.False(t, strings.Contains(v.Emit(), "suspended by admin"), "%s carries the refusal detail", k)
	}
}

func TestRecordDeny_NoIdentity(t *testing.T) {
	rec, tp := recorder(t)
	_, span := tp.Tracer("t").Start(context.Background(), "hop")
	RecordDeny(span, nil, authidentity.NewError(authidentity.ErrInvalidToken, "bad signature"))
	span.End()

	got := attrMap(rec.Ended()[0].Attributes())
	assert.Equal(t, DecisionDeny, got[AttrDecision].AsString())
	assert.Equal(t, "invalid_token", got[AttrDenyReason].AsString())
	assert.Len(t, got, 2)
}

// A span that is not recording (tracing off) gets nothing, and nothing
// panics on nil inputs.
func TestRecordDeny_NotRecording(t *testing.T) {
	_, span := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.NeverSample())).Tracer("t").Start(context.Background(), "hop")
	RecordDeny(span, delegated(), authidentity.NewError(authidentity.ErrSubjectRequired, ""))
	RecordDeny(nil, nil, nil)
	span.End()
}

// A declared value that differed from the verified one is flagged, as a
// bool, and only then (TAS-84 znqr.320).
func TestAttributes_Conflicts(t *testing.T) {
	id := delegated()
	got := attrMap(Attributes(id, ""))
	assert.NotContains(t, got, AttrAgentTypeConflict)
	assert.NotContains(t, got, AttrManagedPolicyConflict)

	id.AgentTypeConflict = true
	got = attrMap(Attributes(id, ""))
	require.Contains(t, got, AttrAgentTypeConflict)
	assert.Equal(t, attribute.BOOL, got[AttrAgentTypeConflict].Type())
	assert.True(t, got[AttrAgentTypeConflict].AsBool())
	assert.NotContains(t, got, AttrManagedPolicyConflict)

	id.AgentTypeConflict, id.ManagedPolicyConflict = false, true
	got = attrMap(Attributes(id, ""))
	assert.NotContains(t, got, AttrAgentTypeConflict)
	require.Contains(t, got, AttrManagedPolicyConflict)
	assert.True(t, got[AttrManagedPolicyConflict].AsBool())
}
