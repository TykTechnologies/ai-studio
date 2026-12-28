package identityvectors

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// deriveRequest is the core derivation of a request vector: a key bound to
// an Agent (R7), and an X-Tyk-User-Id hint that the pattern of the Agent's
// may_assert_subject permits (R9).
func deriveRequest(v Vector) (*authidentity.IdentityContext, error) {
	r := v.Request
	c := &authidentity.IdentityContext{CredentialType: authidentity.CredentialType(r.CredentialType), AgentID: r.AgentID}
	if r.AgentID != "" {
		c.Actor = &authidentity.Principal{ID: r.AgentID, Verification: authidentity.VerificationVerified}
	}
	if hint := r.Headers["X-Tyk-User-Id"]; r.MayAssertSubject != "" && authidentity.SubjectPatternPermits(r.MayAssertSubject, hint) {
		c.AssertSubject(hint)
	}
	return c, nil
}

// The contract vectors that need no token adapter run; the rest are skipped
// naming the bead that enables them.
func TestContractVectors(t *testing.T) {
	vectors, err := Contract()
	require.NoError(t, err)
	require.Len(t, vectors, 38)
	Run(t, vectors, map[string]Deriver{AdapterRequest: deriveRequest})
}

func TestAdapterAndPending(t *testing.T) {
	vectors, err := Contract()
	require.NoError(t, err)
	got := map[string]string{}
	for _, v := range vectors {
		got[v.Name] = v.Adapter()
	}
	assert.Equal(t, map[string]string{
		"okta-client-credentials":                           AdapterGeneric,
		"rfc8693-delegated-nested":                          AdapterGeneric,
		"entra-agent-obo":                                   AdapterEntra,
		"api-key-with-permitted-hint":                       AdapterRequest,
		"act-without-sub":                                   AdapterGeneric,
		"entra-live-app-only-nonagent-v2-custom-api":        AdapterEntra,
		"entra-live-app-only-nonagent-v1-facets-without-11": AdapterEntra,
		"entra-live-app-only-nonagent-v2-facets-without-11": AdapterEntra,
		"entra-agent-app-only":                              AdapterEntra,
		"entra-agent-obo-v1-appid":                          AdapterEntra,
		"entra-live-agent-app-only":                         AdapterEntra,
		"entra-live-agent-user":                             AdapterEntra,
		"entra-live-agent-obo":                              AdapterEntra,
		"entra-live-human-user-no-agent":                    AdapterEntra,
		"r12-generic-subject-linked":                        AdapterUser,
		"r12-entra-keyed-by-oid":                            AdapterUser,
		"r12-key-includes-issuer":                           AdapterUser,
		"r12-unlinked-subject-without-jit":                  AdapterUser,
		"r12-email-never-the-key":                           AdapterUser,
		"r12-jit-never-takes-over-by-email":                 AdapterUser,
		"r12-jit-creates-user":                              AdapterUser,
		"r12-jit-needs-email":                               AdapterUser,
		"r12-client-id-never-a-user":                        AdapterUser,
		"r12-asserted-subject-never-resolved":               AdapterUser,
		"r7-member-app-key":                                 AdapterAppKey,
		"r7-agent-app-key":                                  AdapterAppKey,
		"r7-shared-app-key":                                 AdapterAppKey,
		"r7-unknown-kind-app-key":                           AdapterAppKey,
		"keycloak-live-client-credentials":                  AdapterGeneric,
		"keycloak-live-person-same-client":                  AdapterGeneric,
		"auth0-live-client-credentials-rfc9068":             AdapterGeneric,
		"auth0-client-credentials-azp":                      AdapterGeneric,
		"auth0-person":                                      AdapterGeneric,
		"entra-generic-live-app-only-v2":                    AdapterGeneric,
		"entra-generic-live-app-only-v2-idtyp":              AdapterGeneric,
		"entra-generic-live-app-only-v1":                    AdapterGeneric,
		"entra-generic-live-person-v2":                      AdapterGeneric,
		"entra-generic-live-person-v1":                      AdapterGeneric,
	}, got)
	assert.Contains(t, pending(AdapterGeneric), "znqr.22")
	assert.Contains(t, pending(AdapterEntra), "znqr.23")
	assert.Contains(t, pending(AdapterUser), "znqr.27")
	assert.Equal(t, "an unplanned bead", pending("spiffe"))
}

// Check reports a context that does not match, field by field.
func TestCheckMismatches(t *testing.T) {
	v := Vector{Expect: map[string]any{
		"subject":          map[string]any{"id": "alice", "verification": "verified"},
		"actor":            nil,
		"prior_actors":     []any{map[string]any{"id": "orchestrator"}},
		"delegation_depth": float64(0),
	}}
	ok := &authidentity.IdentityContext{
		Subject:     &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified},
		PriorActors: []authidentity.Principal{{ID: "orchestrator"}},
	}
	assert.Empty(t, Check(v, ok, nil))

	for name, tc := range map[string]struct {
		got  *authidentity.IdentityContext
		err  error
		want string
	}{
		"wrong verification": {&authidentity.IdentityContext{
			Subject:     &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationAsserted},
			PriorActors: ok.PriorActors,
		}, nil, ".subject.verification"},
		"missing subject": {&authidentity.IdentityContext{PriorActors: ok.PriorActors}, nil, ".subject: want"},
		"unexpected actor": {&authidentity.IdentityContext{
			Subject: ok.Subject, PriorActors: ok.PriorActors,
			Actor: &authidentity.Principal{ID: "bot"},
		}, nil, ".actor: want absent"},
		"prior actors length": {&authidentity.IdentityContext{Subject: ok.Subject}, nil, ".prior_actors"},
		"error not context":   {nil, authidentity.NewError(authidentity.ErrInvalidToken, ""), "want a context, got error"},
		"nil context":         {nil, nil, "want a context, got nil"},
	} {
		t.Run(name, func(t *testing.T) { assert.Contains(t, Check(v, tc.got, tc.err), tc.want) })
	}

	refusal := Vector{Expect: map[string]any{"error": "invalid_token", "http": float64(401)}}
	assert.Empty(t, Check(refusal, nil, authidentity.NewError(authidentity.ErrInvalidToken, "act without sub")))
	assert.Contains(t, Check(refusal, ok, nil), "want refusal invalid_token")
	assert.Contains(t, Check(refusal, nil, authidentity.NewError(authidentity.ErrSubjectRequired, "")), "got subject_required")
	wrongStatus := Vector{Expect: map[string]any{"error": "invalid_token", "http": float64(403)}}
	assert.Contains(t, Check(wrongStatus, nil, authidentity.NewError(authidentity.ErrInvalidToken, "")), "want HTTP 403")
}

// An unpermitted hint leaves no asserted subject, so the permitted-hint
// vector fails: the runner catches a derivation that ignores permission.
func TestRequestVectorNeedsPermission(t *testing.T) {
	vectors, err := Contract()
	require.NoError(t, err)
	for _, v := range vectors {
		if v.Adapter() != AdapterRequest {
			continue
		}
		v.Request.MayAssertSubject = ""
		got, err := deriveRequest(v)
		assert.Contains(t, Check(v, got, err), ".subject")
	}
}
