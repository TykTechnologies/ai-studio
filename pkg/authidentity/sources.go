package authidentity

import (
	"net/http"
	"strings"
)

// The identity headers a client sends about itself (contract section 7.1).
// They are always declared, never policy inputs, and are stripped before a
// request goes upstream.
const (
	// HeaderAgentType is an agent type id such as claude_code (an id only).
	HeaderAgentType = "X-Tyk-Agent-Type"
	// HeaderPolicy is the policy pack the client says it was set up with:
	// policy-id@version;checksum.
	HeaderPolicy = "X-Tyk-Policy"
	// HeaderSessionID is the client's session id, read when the harness has
	// no native session header.
	HeaderSessionID = "X-Tyk-Session-Id"
	// HeaderVCSType, HeaderVCSRepository and HeaderVCSRevision are the
	// repository the client's agent works on (pkg/vcsref).
	HeaderVCSType       = "X-Tyk-Vcs-Type"
	HeaderVCSRepository = "X-Tyk-Vcs-Repository"
	HeaderVCSRevision   = "X-Tyk-Vcs-Revision"
)

// DeclaredHeaders are the headers about itself a client sends that are stripped
// before upstream, in every configuration.
// X-Tyk-Session-Id is an agent tracing header too; agent tracing strips it.
var DeclaredHeaders = []string{HeaderAgentType, HeaderPolicy, HeaderVCSType, HeaderVCSRepository, HeaderVCSRevision}

const (
	maxAgentTypeID = 64
	maxPolicyPart  = 128
	maxSessionID   = 200
)

// Sources are the inputs, besides the credential, that fill a context's
// agent_type, managed_policy and session_id (contract section 3).
//
// Precedence for agent_type is registry > token > declared > detected: a
// verified value (registry, token) wins, and a declared one that differs
// sets flags.agent_type_conflict. managed_policy is verified only from a
// gateway-issued token's binding (R13); the X-Tyk-Policy header alone is
// declared, and one that differs from the binding sets
// flags.managed_policy_conflict: another id, or a version or checksum that both
// have and that differs. The flags are information only, never policy inputs.
type Sources struct {
	// Registry is the Agent's type from the registry (the agent App).
	Registry *AgentType
	// Token is the agent type a gateway-issued sign-in token is bound to.
	Token *AgentType
	// TokenPolicy is the policy pack a gateway-issued token is bound to.
	TokenPolicy *ManagedPolicy
	// Detected is the agent type harness detection found (TAS-83); never
	// verified.
	Detected *AgentType
	// HarnessSessionID is the harness's native session id (for example
	// x-claude-code-session-id, from the TAS-83 extractors). It is preferred
	// to X-Tyk-Session-Id.
	HarnessSessionID string
	// Header is the request's headers: X-Tyk-Agent-Type, X-Tyk-Policy and
	// X-Tyk-Session-Id are read from it.
	Header http.Header
}

// ApplySources fills the context's agent_type, managed_policy and
// session_id from s. Values already on the context (an identity handed off
// by this process's loopback) are kept unless a verified source replaces
// them; a declared agent type or policy header also replaces a handed-off
// declared value, never a verified one. Unreadable header values are
// ignored.
//
// A verified agent type without a version takes the one detected for the
// same id, whichever call brought it; nothing else detected carries over.
func (c *IdentityContext) ApplySources(s Sources) {
	if c == nil {
		return
	}
	if s.Detected != nil {
		c.detected = withSource(s.Detected, AgentTypeDetected)
	}
	before := c.AgentType
	declaredType, _ := ParseAgentType(SingleHeader(s.Header, HeaderAgentType))
	declaredPolicy, _ := ParsePolicy(SingleHeader(s.Header, HeaderPolicy))

	switch {
	case s.Registry != nil && s.Registry.ID != "":
		c.AgentType = withSource(s.Registry, AgentTypeRegistry)
	case s.Token != nil && s.Token.ID != "":
		c.AgentType = withSource(s.Token, AgentTypeToken)
	}
	switch {
	case c.AgentType.Verified():
		if declaredType != nil && declaredType.ID != c.AgentType.ID {
			c.AgentTypeConflict = true
		}
	case declaredType != nil:
		c.AgentType = declaredType
	case c.AgentType == nil && s.Detected != nil && s.Detected.ID != "":
		c.AgentType = withSource(s.Detected, AgentTypeDetected)
	}
	c.keepDetectedVersion(before)

	if s.TokenPolicy != nil && s.TokenPolicy.ID != "" {
		p := *s.TokenPolicy
		p.Verification = VerificationVerified
		c.ManagedPolicy = &p
	}
	switch {
	case c.ManagedPolicy != nil && c.ManagedPolicy.Verification == VerificationVerified:
		if declaredPolicy != nil && !samePolicy(declaredPolicy, c.ManagedPolicy) {
			c.ManagedPolicyConflict = true
		}
	case declaredPolicy != nil:
		c.ManagedPolicy = declaredPolicy
	}

	if c.SessionID == "" {
		if id, ok := sessionID(s.HarnessSessionID); ok {
			c.SessionID = id
		} else if id, ok := sessionID(SingleHeader(s.Header, HeaderSessionID)); ok {
			c.SessionID = id
		}
	}
}

// keepDetectedVersion gives a verified agent type without a version the one
// the client reported for the same id: detected on this request, or on the
// value the type replaced (before), which is all the inner hop of the
// loopback has.
func (c *IdentityContext) keepDetectedVersion(before *AgentType) {
	if !c.AgentType.Verified() || c.AgentType.Version != "" {
		return
	}
	for _, t := range [...]*AgentType{c.detected, before} {
		if t != nil && t.ID == c.AgentType.ID && t.Version != "" {
			out := *c.AgentType
			out.Version = t.Version
			c.AgentType = &out
			return
		}
	}
}

// ParseAgentType reads an X-Tyk-Agent-Type value: an agent type id of
// lowercase letters, digits, '_', '-' and '.', at most 64 bytes. The result
// is declared.
func ParseAgentType(v string) (*AgentType, bool) {
	v = strings.TrimSpace(v)
	if !validID(v, maxAgentTypeID) || strings.ToLower(v) != v || strings.ContainsAny(v, ":/+=") {
		return nil, false
	}
	return &AgentType{ID: v, Source: AgentTypeDeclared}, true
}

// ParsePolicy reads an X-Tyk-Policy value, policy-id@version;checksum; the
// version and checksum may be left out. The result is declared.
func ParsePolicy(v string) (*ManagedPolicy, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil, false
	}
	rest, checksum, hasChecksum := strings.Cut(v, ";")
	id, version, hasVersion := strings.Cut(rest, "@")
	if !validID(id, maxPolicyPart) ||
		hasVersion && !validID(version, maxPolicyPart) ||
		hasChecksum && !validID(checksum, maxPolicyPart) {
		return nil, false
	}
	return &ManagedPolicy{ID: id, Version: version, Checksum: checksum, Verification: VerificationDeclared}, true
}

// StripDeclaredHeaders removes the identity headers a client sends about
// itself (DeclaredHeaders), however they are spelled.
func StripDeclaredHeaders(h http.Header) {
	for k := range h {
		for _, d := range DeclaredHeaders {
			if strings.EqualFold(k, d) {
				delete(h, k)
			}
		}
	}
}

func withSource(t *AgentType, src AgentTypeSource) *AgentType {
	out := *t
	out.Source = src
	return &out
}

// samePolicy reports whether two policies are the same as far as both say: a
// version or checksum that one of them leaves out is no difference, and neither
// is "sha256:" before the checksum.
func samePolicy(a, b *ManagedPolicy) bool {
	same := func(x, y string) bool { return x == "" || y == "" || x == y }
	return a.ID == b.ID && same(a.Version, b.Version) &&
		same(strings.TrimPrefix(a.Checksum, "sha256:"), strings.TrimPrefix(b.Checksum, "sha256:"))
}

// SingleHeader is the header's value when it is sent once; a repeated
// header is ignored. Keys are matched case-insensitively.
func SingleHeader(h http.Header, name string) string {
	var vals []string
	for k, v := range h {
		if strings.EqualFold(k, name) {
			vals = append(vals, v...)
		}
	}
	if len(vals) != 1 {
		return ""
	}
	return vals[0]
}

// SessionID is a session id as a call has it, and false if no call can have it.
func SessionID(v string) (string, bool) { return sessionID(v) }

func sessionID(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > maxSessionID {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x21 || v[i] > 0x7e {
			return "", false
		}
	}
	return v, true
}

// validID: 1..max bytes of letters, digits, '_', '-', '.', ':', '/', '+'
// or '='.
func validID(v string, max int) bool {
	if v == "" || len(v) > max {
		return false
	}
	for i := 0; i < len(v); i++ {
		b := v[i]
		switch {
		case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		case strings.IndexByte("_-.:/+=", b) >= 0:
		default:
			return false
		}
	}
	return true
}
