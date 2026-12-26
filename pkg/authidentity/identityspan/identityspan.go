// Package identityspan turns a request's identity context into the span
// attributes of the agent identity contract (section 8): user.id under the
// user-id policy, tyk.identity.*, gen_ai.conversation.id and tyk.app.id.
// The live gateway spans (core) and the exported agent-trace spans
// (Enterprise) use the same names from here.
//
// Spans never carry a token, an assertion, a raw jti or message content:
// nothing here reads them, and the identity context holds none.
package identityspan

import (
	"strconv"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

// Prefix is the namespace of the identity attributes.
const Prefix = "tyk.identity."

// Attribute names (contract section 8).
const (
	AttrUserID                    = "user.id"
	AttrConversationID            = "gen_ai.conversation.id"
	AttrAppID                     = "tyk.app.id"
	AttrContractVersion           = "tyk.identity.contract_version"
	AttrAgentID                   = "tyk.identity.agent.id"
	AttrAgentName                 = "tyk.identity.agent.name"
	AttrAgentTypeID               = "tyk.identity.agent_type.id"
	AttrAgentTypeVersion          = "tyk.identity.agent_type.version"
	AttrAgentTypeSource           = "tyk.identity.agent_type.source"
	AttrAgentTypeConflict         = "tyk.identity.agent_type.conflict"
	AttrManagedPolicyID           = "tyk.identity.managed_policy.id"
	AttrManagedPolicyVersion      = "tyk.identity.managed_policy.version"
	AttrManagedPolicyVerification = "tyk.identity.managed_policy.verification"
	AttrManagedPolicyChecksum     = "tyk.identity.managed_policy.checksum"
	AttrManagedPolicyConflict     = "tyk.identity.managed_policy.conflict"
	AttrDelegationMode            = "tyk.identity.delegation_mode"
	AttrIdentityUserID            = "tyk.identity.user.id"
	AttrSubjectIssuer             = "tyk.identity.subject.issuer"
	AttrSubjectVerification       = "tyk.identity.subject.verification"
	AttrActorID                   = "tyk.identity.actor.id"
	AttrActorIssuer               = "tyk.identity.actor.issuer"
	AttrClientID                  = "tyk.identity.client.id"
	AttrAssurance                 = "tyk.identity.assurance"
	AttrCredentialType            = "tyk.identity.credential_type"
	AttrDelegationDepth           = "tyk.identity.delegation.depth"
	AttrPriorActors               = "tyk.identity.prior_actors"
	AttrDecision                  = "tyk.identity.decision"
	AttrDenyReason                = "tyk.identity.deny_reason"
	DecisionAllow                 = "allow"
	DecisionDeny                  = "deny"
	UserIDModeOff                 = "off"
	UserIDModeHashed              = "hashed"
	UserIDModeRaw                 = "raw"
)

// userIDPolicy is how user.id goes on live spans: off, hashed (a keyed
// pseudonym, the default) or raw. Hashed without a hash function sends
// nothing: a Community Edition build has no key, so it fails closed.
var userIDPolicy = struct {
	sync.RWMutex
	mode string
	hash func(string) string
}{mode: UserIDModeHashed}

// SetUserIDMode sets the user.id mode (AGENT_TRACING_EXPORT_USER_ID_MODE).
// An unknown mode is treated as hashed.
func SetUserIDMode(mode string) {
	userIDPolicy.Lock()
	defer userIDPolicy.Unlock()
	switch mode {
	case UserIDModeOff, UserIDModeRaw:
		userIDPolicy.mode = mode
	default:
		userIDPolicy.mode = UserIDModeHashed
	}
}

// UserIDMode is the user.id mode in force (off, hashed or raw).
func UserIDMode() string {
	userIDPolicy.RLock()
	defer userIDPolicy.RUnlock()
	return userIDPolicy.mode
}

// SetUserIDHasher sets the keyed pseudonym for hashed mode (the Enterprise
// agent-tracing keys, the same pseudonym as the agent-trace export). nil
// sends no user.id in hashed mode.
func SetUserIDHasher(hash func(string) string) {
	userIDPolicy.Lock()
	defer userIDPolicy.Unlock()
	userIDPolicy.hash = hash
}

// UserID is the user.id value for subject under the policy; false when none
// is sent.
func UserID(subject string) (string, bool) {
	if subject == "" {
		return "", false
	}
	userIDPolicy.RLock()
	defer userIDPolicy.RUnlock()
	switch userIDPolicy.mode {
	case UserIDModeRaw:
		return subject, true
	case UserIDModeHashed:
		if userIDPolicy.hash != nil {
			return userIDPolicy.hash(subject), true
		}
	}
	return "", false
}

// Fields are the section 8 values of an identity context, as strings, in a
// fixed order of names. user.id is not among them: it follows the user-id
// policy of whoever exports the span (UserID for live spans).
// tyk.identity.delegation.depth is a decimal integer (KeyValue makes it an
// int); a conflict flag, present only when a declared value differed from
// the verified one, is "true" (a bool). The agent-trace export stores them with the span; live spans use
// Attributes.
func Fields(c *authidentity.IdentityContext, agentName string) [][2]string {
	if c == nil {
		return nil
	}
	out := [][2]string{{AttrContractVersion, authidentity.ContractVersion}}
	add := func(k, v string) {
		if v != "" {
			out = append(out, [2]string{k, v})
		}
	}
	if c.AppID != 0 {
		add(AttrAppID, strconv.FormatUint(uint64(c.AppID), 10))
	}
	if c.AgentID != "" {
		add(AttrAgentID, c.AgentID)
		add(AttrAgentName, agentName)
	}
	if t := c.AgentType; t != nil && t.ID != "" {
		add(AttrAgentTypeID, t.ID)
		add(AttrAgentTypeVersion, t.Version)
		add(AttrAgentTypeSource, string(t.Source))
	}
	if p := c.ManagedPolicy; p != nil && p.ID != "" {
		add(AttrManagedPolicyID, p.ID)
		add(AttrManagedPolicyVersion, p.Version)
		add(AttrManagedPolicyVerification, string(p.Verification))
		add(AttrManagedPolicyChecksum, p.Checksum)
	}
	if c.AgentTypeConflict {
		add(AttrAgentTypeConflict, "true")
	}
	if c.ManagedPolicyConflict {
		add(AttrManagedPolicyConflict, "true")
	}
	add(AttrDelegationMode, string(c.DelegationMode()))
	if c.UserID != 0 {
		add(AttrIdentityUserID, strconv.FormatUint(uint64(c.UserID), 10))
	}
	add(AttrConversationID, c.SessionID)
	verification := authidentity.VerificationNone
	if s := c.Subject; s != nil && s.ID != "" {
		add(AttrSubjectIssuer, s.Issuer)
		if s.Verification != "" {
			verification = s.Verification
		}
	}
	add(AttrSubjectVerification, string(verification))
	if a := c.Actor; a != nil && a.ID != "" {
		add(AttrActorID, a.ID)
		add(AttrActorIssuer, a.Issuer)
	}
	if cl := c.Client; cl != nil {
		add(AttrClientID, cl.ID)
	}
	add(AttrAssurance, string(c.Assurance()))
	add(AttrCredentialType, string(c.CredentialType))
	add(AttrDelegationDepth, strconv.Itoa(c.DelegationDepth()))
	// One string, the JSON the analytics rows hold.
	add(AttrPriorActors, c.PriorActorsJSON())
	return out
}

// Attributes are the section 8 span attributes of id, with user.id under
// the live-span user-id policy. nil for no identity.
func Attributes(id *authidentity.Identity, agentName string) []attribute.KeyValue {
	fields := Fields(id.Context(), agentName)
	if fields == nil {
		return nil
	}
	out := make([]attribute.KeyValue, 0, len(fields)+1)
	if v, ok := UserID(id.OnBehalfOf()); ok {
		out = append(out, attribute.String(AttrUserID, v))
	}
	for _, f := range fields {
		out = append(out, KeyValue(f[0], f[1]))
	}
	return out
}

// KeyValue is the attribute for a section 8 field: an int for
// tyk.identity.delegation.depth, a bool for the conflict flags, a string
// otherwise.
func KeyValue(name, value string) attribute.KeyValue {
	switch name {
	case AttrAgentTypeConflict, AttrManagedPolicyConflict:
		return attribute.Bool(name, value == "true")
	case AttrDelegationDepth:
		if n, err := strconv.Atoi(value); err == nil {
			return attribute.Int(name, n)
		}
	}
	return attribute.String(name, value)
}

// RecordDeny marks span with an identity refusal: decision deny and the
// contract error code as deny_reason (never the detail), plus whatever
// identity the request had established (id may be nil).
func RecordDeny(span trace.Span, id *authidentity.Identity, ie *authidentity.Error) {
	if span == nil || ie == nil || !span.IsRecording() {
		return
	}
	if id != nil {
		span.SetAttributes(Attributes(id, id.AgentName)...)
	}
	span.SetAttributes(attribute.String(AttrDecision, DecisionDeny), attribute.String(AttrDenyReason, ie.Code))
}
