package authidentity

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// ContractVersion is the identity contract version this package follows
// (contract section 13): identity_contract_version in analytics and audit,
// tyk.identity.contract_version on spans.
const ContractVersion = "1"

// Verification is how a value in the identity context was established
// (contract section 2). Only verified values, and asserted subjects an Agent
// is allowed to assert, are policy inputs (R11).
type Verification string

const (
	// VerificationVerified: from a validated token, session or key binding.
	VerificationVerified Verification = "verified"
	// VerificationAsserted: named by an authenticated Agent that is allowed
	// to assert it (R9).
	VerificationAsserted Verification = "asserted"
	// VerificationDeclared: supplied by the client and unchecked; for traces
	// only.
	VerificationDeclared Verification = "declared"
	// VerificationNone: absent.
	VerificationNone Verification = "none"
)

// CredentialType is the kind of credential a request authenticated with
// (contract section 3).
type CredentialType string

const (
	CredentialAPIKey      CredentialType = "api_key"      // a key: a user's personal key, or any credential an auth plugin vouches for
	CredentialAppSecret   CredentialType = "app_secret"   // an App's secret, as a bearer token or an API key
	CredentialJWT         CredentialType = "jwt"          // a validated token from a trusted issuer
	CredentialOAuthOpaque CredentialType = "oauth_opaque" // a Studio-issued opaque OAuth token (R6, R13)
	CredentialSession     CredentialType = "session"      // an interactive Studio session (R8)
	CredentialSVIDJWT     CredentialType = "svid_jwt"     // a SPIFFE JWT-SVID (R10)
	CredentialSVIDX509    CredentialType = "svid_x509"    // a SPIFFE X.509-SVID (R10)
	CredentialMTLS        CredentialType = "mtls"         // a client certificate bound to a registered identity
)

// SVID reports whether t is a SPIFFE identity document (R10), whose SPIFFE ID
// is the actor.
func (t CredentialType) SVID() bool {
	return t == CredentialSVIDJWT || t == CredentialSVIDX509
}

// Assurance is how strongly a request's identity is established (contract
// section 6). It is derived from the context, never read from a claim.
type Assurance string

const (
	AssuranceKey       Assurance = "key"
	AssuranceJWT       Assurance = "jwt"
	AssuranceDelegated Assurance = "delegated"
	AssuranceAttested  Assurance = "attested"
)

// assuranceRank orders the levels key < jwt < delegated < attested. An
// unknown level has no rank.
var assuranceRank = map[Assurance]int{AssuranceKey: 1, AssuranceJWT: 2, AssuranceDelegated: 3, AssuranceAttested: 4}

// AtLeast reports whether a meets the minimum min (a resource's
// min_assurance). An unknown or empty level meets nothing, and an unknown
// minimum is met by nothing: both fail closed.
func (a Assurance) AtLeast(min Assurance) bool {
	have, ok := assuranceRank[a]
	need, okMin := assuranceRank[min]
	return ok && okMin && have >= need
}

// DelegationMode says whether a request is made for a subject (contract
// section 3). It is derived, never read from a claim.
type DelegationMode string

const (
	DelegationOnBehalfOf DelegationMode = "on_behalf_of"
	DelegationAsSelf     DelegationMode = "as_self"
)

// AgentTypeSource is where an agent type came from. Only registry and token
// count as verified.
type AgentTypeSource string

const (
	AgentTypeRegistry AgentTypeSource = "registry"
	AgentTypeToken    AgentTypeSource = "token"
	AgentTypeDeclared AgentTypeSource = "declared"
	AgentTypeDetected AgentTypeSource = "detected"
)

// Principal is a subject, an actor or a prior actor. Acr and Amr are for a
// subject, copied from the token when present and never inferred. Parent
// (an IdP's agent-blueprint id) and AgentUserID (the Entra agent user's oid,
// R3) are for an actor, for logging only: never policy inputs, and an
// agent user is never resolved to a Studio user. A prior actor carries
// Issuer and ID only.
type Principal struct {
	Issuer       string       `json:"iss,omitempty"`
	ID           string       `json:"id"`
	Verification Verification `json:"verification,omitempty"`
	ACR          string       `json:"acr,omitempty"`
	AMR          []string     `json:"amr,omitempty"`
	Parent       string       `json:"parent,omitempty"`
	AgentUserID  string       `json:"agent_user_id,omitempty"`
}

// Verified reports whether p is present and verified.
func (p *Principal) Verified() bool {
	return p != nil && p.ID != "" && p.Verification == VerificationVerified
}

// IssuedBy reports whether issuer, a token issuer's URL, is the one that names
// p (rule R2: act.iss, else the token's iss). It is compared as a token's iss
// is, without trailing slashes; an unknown issuer ("") names nobody. An issuer
// speaks for its own identities only: a principal it says is another issuer's
// matches none of its bindings.
func (p *Principal) IssuedBy(issuer string) bool {
	issuer = comparableIssuer(issuer)
	return p != nil && issuer != "" && comparableIssuer(p.Issuer) == issuer
}

func comparableIssuer(issuer string) string {
	return strings.TrimRight(strings.TrimSpace(issuer), "/")
}

// Client is the OAuth client a token was issued to. It is recorded apart
// from the actor and is never the actor implicitly.
type Client struct {
	ID string `json:"id"`
}

// AgentType is the software class of the caller, such as claude_code.
//
// Source speaks for the ID only. Version is always self-reported, whatever
// the source: it must never be used to allow, refuse, limit or budget
// anything.
type AgentType struct {
	ID      string          `json:"id"`
	Version string          `json:"version,omitempty"`
	Source  AgentTypeSource `json:"source"`
}

// Verified reports whether the agent type is a policy input (registry or
// token).
func (t *AgentType) Verified() bool {
	return t != nil && t.ID != "" && (t.Source == AgentTypeRegistry || t.Source == AgentTypeToken)
}

// BudgetIdentity is who a request counts towards in budgets by identity: the
// verified Studio user (0: none) and the verified agent type ("": none). An
// asserted (R9) or declared value never counts.
func (c *IdentityContext) BudgetIdentity() (userID uint, agentType string) {
	if c == nil {
		return 0, ""
	}
	if c.Subject.Verified() {
		userID = c.UserID
	}
	if c.AgentType.Verified() {
		agentType = c.AgentType.ID
	}
	return userID, agentType
}

// ManagedPolicy is the policy pack the client was set up with. It is
// verified only when a gateway-issued token carries the binding (R13).
type ManagedPolicy struct {
	ID           string       `json:"id"`
	Version      string       `json:"version,omitempty"`
	Checksum     string       `json:"checksum,omitempty"`
	Verification Verification `json:"verification"`
}

// IdentityContext is the identity of an authenticated request (contract
// section 3), built once per request on Studio and on edges. It holds only
// inputs; DelegationDepth, DelegationMode, Assurance and the
// subject_asserted flag are derived from them, so they can never come from
// a claim or a peer. Its JSON form is the contract's normative shape.
//
// It never holds a token, a key, an assertion or a raw jti: the jti is kept
// as an HMAC (SetTokenJTI).
type IdentityContext struct {
	// Subject is who the request is for, usually a human; nil when an
	// agent acts for itself.
	Subject *Principal
	// Actor is the party performing the request for the subject.
	Actor *Principal
	// PriorActors are nested act entries, most recent first; information
	// only, never policy (R11).
	PriorActors []Principal
	// Client is the OAuth client a token was issued to.
	Client *Client
	// AgentID is the resolved Agent: in Studio, the id of the App of kind
	// agent.
	AgentID       string
	AgentType     *AgentType
	ManagedPolicy *ManagedPolicy
	// UserID is the Studio user the subject resolved to (R12), or the
	// owner of a personal key, a project member App's key (R7) or an OAuth
	// token (R6).
	UserID uint
	// AppID is the App the request authenticated as.
	AppID          uint
	CredentialType CredentialType
	// SenderConstrained: a DPoP or mTLS-bound token.
	SenderConstrained bool
	// TokenJTIHash is an HMAC of the token's jti (SetTokenJTI).
	TokenJTIHash string
	// SessionID is the harness's session id; always declared.
	SessionID string
	// AgentTypeConflict and ManagedPolicyConflict: a declared value
	// differed from the verified one, which won (ApplySources). A policy's
	// version or checksum that one of the two lacks is no difference.
	// Information only, never policy inputs.
	AgentTypeConflict     bool
	ManagedPolicyConflict bool

	// detected is the agent type harness detection found, for the version of
	// a type a later ApplySources verifies. Not part of the contract, and not
	// serialized.
	detected *AgentType
}

// DelegationDepth is 0 with no actor, 1 with an actor, plus one for each
// prior actor.
func (c *IdentityContext) DelegationDepth() int {
	if c == nil || c.Actor == nil || c.Actor.ID == "" {
		return 0
	}
	return 1 + len(c.PriorActors)
}

// DelegationMode is on_behalf_of when a subject is present, else as_self.
func (c *IdentityContext) DelegationMode() DelegationMode {
	if c != nil && c.Subject != nil && c.Subject.ID != "" {
		return DelegationOnBehalfOf
	}
	return DelegationAsSelf
}

// SubjectAsserted reports whether the subject was asserted by an Agent
// allowed to assert it (R9): flags.subject_asserted.
func (c *IdentityContext) SubjectAsserted() bool {
	return c != nil && c.Subject != nil && c.Subject.ID != "" && c.Subject.Verification == VerificationAsserted
}

// Assurance derives the assurance level (contract section 6) from the
// credential type and what it established:
//   - a key or App secret is key, whatever subject it names (R7);
//   - workload identity (SPIFFE, mTLS) is attested;
//   - a token or session is delegated with a verified subject plus an
//     identified actor or client (a session's actor is Studio itself), and
//     jwt otherwise.
//
// An asserted or declared subject never raises the level. With no credential
// type there is no level: it meets no minimum.
func (c *IdentityContext) Assurance() Assurance {
	if c == nil {
		return ""
	}
	switch c.CredentialType {
	case CredentialAPIKey, CredentialAppSecret:
		return AssuranceKey
	case CredentialSVIDJWT, CredentialSVIDX509, CredentialMTLS:
		return AssuranceAttested
	case CredentialJWT, CredentialOAuthOpaque, CredentialSession:
		identified := (c.Actor != nil && c.Actor.ID != "") || (c.Client != nil && c.Client.ID != "") ||
			c.CredentialType == CredentialSession
		if c.Subject.Verified() && identified {
			return AssuranceDelegated
		}
		return AssuranceJWT
	}
	return ""
}

// AssertSubject records id as a subject an Agent asserted (R9), once the
// caller has decided the Agent may assert it. It never replaces a verified
// subject, and reports whether it recorded the assertion.
func (c *IdentityContext) AssertSubject(id string) bool {
	if c == nil || id == "" || c.Subject.Verified() {
		return false
	}
	c.Subject = &Principal{ID: id, Verification: VerificationAsserted}
	return true
}

// jtiHashPrefix names the hash algorithm in token_jti_hash.
const jtiHashPrefix = "hmac-sha256:"

// HashJTI is the token_jti_hash of jti under key: an HMAC-SHA256, never the
// raw value. It is empty for an empty jti or key, as an unkeyed hash of a
// guessable jti could be reversed.
func HashJTI(key []byte, jti string) string {
	if len(key) == 0 || jti == "" {
		return ""
	}
	m := hmac.New(sha256.New, key)
	m.Write([]byte(jti))
	return jtiHashPrefix + hex.EncodeToString(m.Sum(nil))
}

// SetTokenJTI records the token's jti as its HMAC under key (HashJTI); the
// raw jti is not kept.
func (c *IdentityContext) SetTokenJTI(key []byte, jti string) {
	c.TokenJTIHash = HashJTI(key, jti)
}

// Flags are recorded next to the assurance level.
type Flags struct {
	SenderConstrained     bool `json:"sender_constrained"`
	SubjectAsserted       bool `json:"subject_asserted"`
	AgentTypeConflict     bool `json:"agent_type_conflict"`
	ManagedPolicyConflict bool `json:"managed_policy_conflict"`
}

// wireContext is the contract section 3 JSON shape.
type wireContext struct {
	ContractVersion string         `json:"contract_version"`
	Subject         *Principal     `json:"subject,omitempty"`
	Actor           *Principal     `json:"actor,omitempty"`
	PriorActors     []Principal    `json:"prior_actors"`
	DelegationDepth int            `json:"delegation_depth"`
	DelegationMode  DelegationMode `json:"delegation_mode"`
	Client          *Client        `json:"client,omitempty"`
	AgentID         string         `json:"agent_id,omitempty"`
	AgentType       *AgentType     `json:"agent_type,omitempty"`
	ManagedPolicy   *ManagedPolicy `json:"managed_policy,omitempty"`
	UserID          string         `json:"user_id,omitempty"`
	AppID           string         `json:"app_id,omitempty"`
	CredentialType  CredentialType `json:"credential_type"`
	Assurance       Assurance      `json:"assurance,omitempty"`
	Flags           Flags          `json:"flags"`
	TokenJTIHash    string         `json:"token_jti_hash,omitempty"`
	SessionID       string         `json:"session_id,omitempty"`
}

// MarshalJSON writes the contract's JSON shape, with the derived values.
func (c IdentityContext) MarshalJSON() ([]byte, error) {
	w := wireContext{
		ContractVersion: ContractVersion,
		Subject:         c.Subject,
		Actor:           c.Actor,
		PriorActors:     c.PriorActors,
		DelegationDepth: c.DelegationDepth(),
		DelegationMode:  c.DelegationMode(),
		Client:          c.Client,
		AgentID:         c.AgentID,
		AgentType:       c.AgentType,
		ManagedPolicy:   c.ManagedPolicy,
		UserID:          idString(c.UserID),
		AppID:           idString(c.AppID),
		CredentialType:  c.CredentialType,
		Assurance:       c.Assurance(),
		Flags: Flags{SenderConstrained: c.SenderConstrained, SubjectAsserted: c.SubjectAsserted(),
			AgentTypeConflict: c.AgentTypeConflict, ManagedPolicyConflict: c.ManagedPolicyConflict},
		TokenJTIHash: c.TokenJTIHash,
		SessionID:    c.SessionID,
	}
	if w.PriorActors == nil {
		w.PriorActors = []Principal{}
	}
	return json.Marshal(w)
}

// UnmarshalJSON reads the contract's JSON shape. The derived values
// (delegation_depth, delegation_mode, assurance, flags.subject_asserted)
// are ignored and recomputed, so a peer cannot set them; a contract version
// other than this one is refused.
func (c *IdentityContext) UnmarshalJSON(b []byte) error {
	var w wireContext
	if err := json.Unmarshal(b, &w); err != nil {
		return err
	}
	if w.ContractVersion != "" && w.ContractVersion != ContractVersion {
		return fmt.Errorf("identity context: unsupported contract version %q", w.ContractVersion)
	}
	userID, err := parseID(w.UserID)
	if err != nil {
		return fmt.Errorf("identity context: user_id: %w", err)
	}
	appID, err := parseID(w.AppID)
	if err != nil {
		return fmt.Errorf("identity context: app_id: %w", err)
	}
	*c = IdentityContext{
		Subject:           w.Subject,
		Actor:             w.Actor,
		PriorActors:       w.PriorActors,
		Client:            w.Client,
		AgentID:           w.AgentID,
		AgentType:         w.AgentType,
		ManagedPolicy:     w.ManagedPolicy,
		UserID:            userID,
		AppID:             appID,
		CredentialType:    w.CredentialType,
		SenderConstrained: w.Flags.SenderConstrained,
		TokenJTIHash:      w.TokenJTIHash,
		SessionID:         w.SessionID,

		AgentTypeConflict:     w.Flags.AgentTypeConflict,
		ManagedPolicyConflict: w.Flags.ManagedPolicyConflict,
	}
	if len(c.PriorActors) == 0 {
		c.PriorActors = nil
	}
	return nil
}

func idString(id uint) string {
	if id == 0 {
		return ""
	}
	return strconv.FormatUint(uint64(id), 10)
}

func parseID(s string) (uint, error) {
	if s == "" {
		return 0, nil
	}
	n, err := strconv.ParseUint(s, 10, 32)
	return uint(n), err
}
