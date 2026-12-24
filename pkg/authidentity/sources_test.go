package authidentity

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

func TestParseAgentType(t *testing.T) {
	for v, ok := range map[string]bool{
		"claude_code": true, " codex ": true, "open-code.v2": true,
		"": false, "Claude_Code": false, "claude_code/2.3.1": false, "a b": false, "x:y": false,
		string(make([]byte, 65)): false,
	} {
		got, gotOK := ParseAgentType(v)
		assert.Equal(t, ok, gotOK, "%q", v)
		if ok {
			assert.Equal(t, AgentTypeDeclared, got.Source)
			assert.Empty(t, got.Version, "the header carries an id only")
		}
	}
}

func TestParsePolicy(t *testing.T) {
	p, ok := ParsePolicy("eng-default@7;sha256:4be1")
	require.True(t, ok)
	assert.Equal(t, &ManagedPolicy{ID: "eng-default", Version: "7", Checksum: "sha256:4be1", Verification: VerificationDeclared}, p)

	p, ok = ParsePolicy("eng-default")
	require.True(t, ok)
	assert.Equal(t, &ManagedPolicy{ID: "eng-default", Verification: VerificationDeclared}, p)

	for _, bad := range []string{"", "@7", "eng@", "eng;", "eng@7;", "e ng@7", "eng@7;sha 256"} {
		_, ok := ParsePolicy(bad)
		assert.False(t, ok, "%q", bad)
	}
}

func TestApplySources(t *testing.T) {
	declared := func(id string) *AgentType { return &AgentType{ID: id, Source: AgentTypeDeclared} }
	tokenPolicy := &ManagedPolicy{ID: "eng", Version: "7", Checksum: "sha256:ab"}

	for name, tc := range map[string]struct {
		start         IdentityContext
		src           Sources
		agentType     *AgentType
		policy        *ManagedPolicy
		session       string
		typeConflict  bool
		policyConfict bool
	}{
		// Acceptance: a header-only request is declared.
		"header only": {
			src:       Sources{Header: hdr(HeaderAgentType, "claude_code", HeaderPolicy, "eng@7;sha256:ab", HeaderSessionID, "s-1")},
			agentType: declared("claude_code"),
			policy:    &ManagedPolicy{ID: "eng", Version: "7", Checksum: "sha256:ab", Verification: VerificationDeclared},
			session:   "s-1",
		},
		"registry wins over the header and the conflict is flagged": {
			src:          Sources{Registry: &AgentType{ID: "codex"}, Header: hdr(HeaderAgentType, "claude_code")},
			agentType:    &AgentType{ID: "codex", Source: AgentTypeRegistry},
			typeConflict: true,
		},
		"registry wins over the token": {
			src:       Sources{Registry: &AgentType{ID: "codex"}, Token: &AgentType{ID: "claude_code", Version: "2"}},
			agentType: &AgentType{ID: "codex", Source: AgentTypeRegistry},
		},
		"token wins over the header": {
			src:          Sources{Token: &AgentType{ID: "claude_code", Version: "2.3.1"}, Header: hdr(HeaderAgentType, "codex")},
			agentType:    &AgentType{ID: "claude_code", Version: "2.3.1", Source: AgentTypeToken},
			typeConflict: true,
		},
		"a matching header is no conflict": {
			src:       Sources{Token: &AgentType{ID: "claude_code"}, Header: hdr(HeaderAgentType, "claude_code")},
			agentType: &AgentType{ID: "claude_code", Source: AgentTypeToken},
		},
		"declared wins over detected": {
			src:       Sources{Detected: &AgentType{ID: "codex", Version: "0.9"}, Header: hdr(HeaderAgentType, "claude_code")},
			agentType: declared("claude_code"),
		},
		"detected alone": {
			src:       Sources{Detected: &AgentType{ID: "codex", Version: "0.9", Source: AgentTypeToken}},
			agentType: &AgentType{ID: "codex", Version: "0.9", Source: AgentTypeDetected},
		},
		"token policy is verified and wins over a differing header": {
			src:           Sources{TokenPolicy: tokenPolicy, Header: hdr(HeaderPolicy, "eng@6;sha256:ab")},
			policy:        &ManagedPolicy{ID: "eng", Version: "7", Checksum: "sha256:ab", Verification: VerificationVerified},
			policyConfict: true,
		},
		"a matching policy header is no conflict": {
			src:    Sources{TokenPolicy: tokenPolicy, Header: hdr(HeaderPolicy, "eng@7;sha256:ab")},
			policy: &ManagedPolicy{ID: "eng", Version: "7", Checksum: "sha256:ab", Verification: VerificationVerified},
		},
		"the harness session wins over the header": {
			src:     Sources{HarnessSessionID: "native-1", Header: hdr(HeaderSessionID, "s-1")},
			session: "native-1",
		},
		"an unreadable harness session falls back to the header": {
			src:     Sources{HarnessSessionID: "has space", Header: hdr(HeaderSessionID, "s-1")},
			session: "s-1",
		},
		"repeated or unreadable headers are ignored": {
			src: Sources{Header: http.Header{
				HeaderAgentType: {"claude_code", "codex"},
				HeaderPolicy:    {"@7"},
				HeaderSessionID: {"has space"},
			}},
		},
		"lower-case header keys are read": {
			src:       Sources{Header: http.Header{"x-tyk-agent-type": {"codex"}}},
			agentType: declared("codex"),
		},
		// A handed-off context (this process's loopback) keeps its values.
		"handed-off values are kept": {
			start: IdentityContext{
				AgentType:     &AgentType{ID: "claude_code", Source: AgentTypeToken},
				ManagedPolicy: &ManagedPolicy{ID: "eng", Verification: VerificationVerified},
				SessionID:     "outer",
			},
			src:       Sources{Header: hdr(HeaderSessionID, "s-2"), Detected: &AgentType{ID: "codex"}},
			agentType: &AgentType{ID: "claude_code", Source: AgentTypeToken},
			policy:    &ManagedPolicy{ID: "eng", Verification: VerificationVerified},
			session:   "outer",
		},
		"a handed-off declared type is replaced by a verified one": {
			start:     IdentityContext{AgentType: declared("codex")},
			src:       Sources{Token: &AgentType{ID: "claude_code"}},
			agentType: &AgentType{ID: "claude_code", Source: AgentTypeToken},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := tc.start
			c.ApplySources(tc.src)
			assert.Equal(t, tc.agentType, c.AgentType)
			assert.Equal(t, tc.policy, c.ManagedPolicy)
			assert.Equal(t, tc.session, c.SessionID)
			assert.Equal(t, tc.typeConflict, c.AgentTypeConflict)
			assert.Equal(t, tc.policyConfict, c.ManagedPolicyConflict)
		})
	}

	var nilCtx *IdentityContext
	nilCtx.ApplySources(Sources{Header: hdr(HeaderAgentType, "codex")})
}

// The source inputs are not changed, so a registry or token value shared
// across requests stays as it was.
func TestApplySourcesCopiesInputs(t *testing.T) {
	reg := &AgentType{ID: "codex"}
	pol := &ManagedPolicy{ID: "eng"}
	var c IdentityContext
	c.ApplySources(Sources{Registry: reg, TokenPolicy: pol})
	assert.Equal(t, AgentTypeSource(""), reg.Source)
	assert.Equal(t, Verification(""), pol.Verification)
}

// What a client leaves out, or an older hub does not send, is no conflict. The
// verified policy is recorded as the token has it, never completed from the
// header.
func TestPolicyConflict(t *testing.T) {
	for _, tc := range []struct {
		name     string
		token    ManagedPolicy
		header   string
		conflict bool
	}{
		{"equal", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng@7;ab", false},
		{"prefix in the header", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng@7;sha256:ab", false},
		{"prefix in the token", ManagedPolicy{ID: "eng", Version: "7", Checksum: "sha256:ab"}, "eng@7;ab", false},
		{"no checksum in the header", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng@7", false},
		{"no checksum in the token", ManagedPolicy{ID: "eng", Version: "7"}, "eng@7;sha256:ab", false},
		{"no version in the header", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng", false},
		{"no version, equal checksum", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng;ab", false},
		{"no version in the token", ManagedPolicy{ID: "eng"}, "eng@7", false},
		{"another id", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "ops@7;ab", true},
		{"another id alone", ManagedPolicy{ID: "eng", Version: "7"}, "ops", true},
		{"another version", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng@6;ab", true},
		{"another version without a checksum", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng@6", true},
		{"another checksum", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng@7;sha256:cd", true},
		{"another checksum without a version", ManagedPolicy{ID: "eng", Version: "7", Checksum: "ab"}, "eng;cd", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var c IdentityContext
			c.ApplySources(Sources{TokenPolicy: &tc.token, Header: hdr(HeaderPolicy, tc.header)})
			assert.Equal(t, tc.conflict, c.ManagedPolicyConflict)
			want := tc.token
			want.Verification = VerificationVerified
			assert.Equal(t, &want, c.ManagedPolicy)
		})
	}
}

// The conflict flags are information only (contract v9): they change no
// policy input. A declared value never becomes verified, and the assurance,
// the verified agent type and the verified policy are the same with and
// without a conflicting header.
func TestConflictFlagsAreNotPolicyInputs(t *testing.T) {
	base := func() IdentityContext {
		return IdentityContext{
			Subject:        &Principal{ID: "alice", Verification: VerificationVerified},
			Client:         &Client{ID: "claude-code"},
			CredentialType: CredentialOAuthOpaque,
		}
	}
	src := Sources{Token: &AgentType{ID: "claude_code"}, TokenPolicy: &ManagedPolicy{ID: "eng", Version: "7"}}

	clean := base()
	clean.ApplySources(src)
	conflicted := base()
	src.Header = hdr(HeaderAgentType, "codex", HeaderPolicy, "other@1")
	conflicted.ApplySources(src)

	require.True(t, conflicted.AgentTypeConflict)
	require.True(t, conflicted.ManagedPolicyConflict)
	assert.Equal(t, clean.Assurance(), conflicted.Assurance())
	assert.Equal(t, clean.AgentType, conflicted.AgentType)
	assert.True(t, conflicted.AgentType.Verified())
	assert.Equal(t, clean.ManagedPolicy, conflicted.ManagedPolicy)
	assert.Equal(t, clean.DelegationMode(), conflicted.DelegationMode())

	// Header-only: declared, never verified, whatever the flags say.
	declaredOnly := base()
	declaredOnly.ApplySources(Sources{Header: hdr(HeaderAgentType, "claude_code", HeaderPolicy, "eng@7")})
	assert.False(t, declaredOnly.AgentType.Verified())
	assert.Equal(t, VerificationDeclared, declaredOnly.ManagedPolicy.Verification)
	assert.Equal(t, clean.Assurance(), declaredOnly.Assurance())
}

func TestStripDeclaredHeaders(t *testing.T) {
	h := http.Header{
		"X-Tyk-Agent-Type": {"claude_code"},
		"x-tyk-policy":     {"eng@7"},
		"X-Tyk-Session-Id": {"s-1"},
		"Content-Type":     {"application/json"},
	}
	StripDeclaredHeaders(h)
	assert.Equal(t, http.Header{"X-Tyk-Session-Id": {"s-1"}, "Content-Type": {"application/json"}}, h,
		"X-Tyk-Session-Id is agent tracing's to strip")
}

// A verified agent type without a version takes the version detected for
// exactly the same id, and nothing else from the detected type.
func TestApplySources_VerifiedTypeKeepsDetectedVersion(t *testing.T) {
	detected := func(id, version string) *AgentType { return &AgentType{ID: id, Version: version} }
	codex := &AgentType{ID: "codex"}
	for name, tc := range map[string]struct {
		calls    []Sources // in the order the request path makes them
		want     AgentType
		conflict bool
	}{
		"token": {[]Sources{{Token: codex, Detected: detected("codex", "0.179.0")}},
			AgentType{ID: "codex", Version: "0.179.0", Source: AgentTypeToken}, false},
		"registry": {[]Sources{{Registry: codex, Detected: detected("codex", "0.179.0")}},
			AgentType{ID: "codex", Version: "0.179.0", Source: AgentTypeRegistry}, false},
		"registry, applied after detection": {[]Sources{{Detected: detected("codex", "0.179.0")}, {Registry: codex}},
			AgentType{ID: "codex", Version: "0.179.0", Source: AgentTypeRegistry}, false},
		"registry, after the client declared the same id": {
			[]Sources{{Detected: detected("codex", "0.179.0"), Header: hdr(HeaderAgentType, "codex")}, {Registry: codex, Header: hdr(HeaderAgentType, "codex")}},
			AgentType{ID: "codex", Version: "0.179.0", Source: AgentTypeRegistry}, false},
		"registry, after the client declared another id": {
			[]Sources{{Detected: detected("codex", "0.179.0"), Header: hdr(HeaderAgentType, "goose")}, {Registry: codex, Header: hdr(HeaderAgentType, "goose")}},
			AgentType{ID: "codex", Version: "0.179.0", Source: AgentTypeRegistry}, true},
		"registry over the token": {[]Sources{{Token: codex, Detected: detected("codex", "0.179.0")}, {Registry: codex}},
			AgentType{ID: "codex", Version: "0.179.0", Source: AgentTypeRegistry}, false},
		"token, another id": {[]Sources{{Token: codex, Detected: detected("opencode", "1.19.6")}},
			AgentType{ID: "codex", Source: AgentTypeToken}, false},
		"registry, another id": {[]Sources{{Detected: detected("opencode", "1.19.6")}, {Registry: codex}},
			AgentType{ID: "codex", Source: AgentTypeRegistry}, false},
		"ids are compared exactly": {[]Sources{{Token: codex, Detected: detected("Codex", "0.179.0")}},
			AgentType{ID: "codex", Source: AgentTypeToken}, false},
		"its own version stays": {[]Sources{{Token: &AgentType{ID: "codex", Version: "0.180.0"}, Detected: detected("codex", "0.179.0")}},
			AgentType{ID: "codex", Version: "0.180.0", Source: AgentTypeToken}, false},
		"no version detected": {[]Sources{{Token: codex, Detected: detected("codex", "")}},
			AgentType{ID: "codex", Source: AgentTypeToken}, false},
		"a declared type gets none": {[]Sources{{Detected: detected("codex", "0.179.0"), Header: hdr(HeaderAgentType, "codex")}},
			AgentType{ID: "codex", Source: AgentTypeDeclared}, false},
	} {
		t.Run(name, func(t *testing.T) {
			var c IdentityContext
			for _, s := range tc.calls {
				c.ApplySources(s)
			}
			require.NotNil(t, c.AgentType)
			assert.Equal(t, tc.want, *c.AgentType)
			assert.Equal(t, tc.want.Source == AgentTypeRegistry || tc.want.Source == AgentTypeToken, c.AgentType.Verified())
			assert.Equal(t, tc.conflict, c.AgentTypeConflict)

			// The loopback hands the context off as JSON; its inner hop has no
			// harness headers and asks the registry again.
			b, err := json.Marshal(c)
			require.NoError(t, err)
			var inner IdentityContext
			require.NoError(t, json.Unmarshal(b, &inner))
			inner.ApplySources(Sources{})
			assert.Equal(t, tc.want, *inner.AgentType)
			if tc.want.Source == AgentTypeRegistry {
				inner.ApplySources(Sources{Registry: codex})
				assert.Equal(t, tc.want, *inner.AgentType)
			}
			assert.Equal(t, tc.conflict, inner.AgentTypeConflict)
		})
	}
	assert.Equal(t, AgentType{ID: "codex"}, *codex, "the inputs are not changed")
}
