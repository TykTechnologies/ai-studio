// Package authidentitypb converts the identity context (pkg/authidentity) to
// and from its edge proto (IdentityContextProto), which edges send to the
// hub on analytics and agent-trace events. It is apart from authidentity so
// that package stays a leaf.
package authidentitypb

import (
	"math"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// Bounds on what the hub keeps from an edge: edge values are untrusted.
const (
	maxString      = 255
	maxPriorActors = 16
	maxAMR         = 16
)

// ToProto converts c for the wire, with its derived values; nil for nil.
func ToProto(c *authidentity.IdentityContext) *pb.IdentityContextProto {
	if c == nil {
		return nil
	}
	p := &pb.IdentityContextProto{
		ContractVersion:   authidentity.ContractVersion,
		Subject:           principalToProto(c.Subject),
		Actor:             principalToProto(c.Actor),
		DelegationDepth:   uint32(c.DelegationDepth()),
		DelegationMode:    string(c.DelegationMode()),
		AgentId:           c.AgentID,
		UserId:            uint64(c.UserID),
		AppId:             uint64(c.AppID),
		CredentialType:    string(c.CredentialType),
		Assurance:         string(c.Assurance()),
		SenderConstrained: c.SenderConstrained,
		SubjectAsserted:   c.SubjectAsserted(),
		TokenJtiHash:      c.TokenJTIHash,
		SessionId:         c.SessionID,

		AgentTypeConflict:     c.AgentTypeConflict,
		ManagedPolicyConflict: c.ManagedPolicyConflict,
	}
	for i := range c.PriorActors {
		p.PriorActors = append(p.PriorActors, principalToProto(&c.PriorActors[i]))
	}
	if c.Client != nil {
		p.ClientId = c.Client.ID
	}
	if t := c.AgentType; t != nil {
		p.AgentType = &pb.IdentityAgentTypeProto{Id: t.ID, Version: t.Version, Source: string(t.Source)}
	}
	if m := c.ManagedPolicy; m != nil {
		p.ManagedPolicy = &pb.IdentityManagedPolicyProto{Id: m.ID, Version: m.Version, Checksum: m.Checksum, Verification: string(m.Verification)}
	}
	return p
}

// FromProto reads an edge's identity context; nil for nil, or for a
// contract version this hub does not follow. The derived values on the wire
// are ignored (IdentityContext derives them from the inputs). Strings are
// cut to 255 bytes, lists are capped, and an enum value this hub does not
// know is dropped: an unknown verification becomes none, an unknown
// credential type or agent type source is cleared, so nothing an edge sends
// reads as more trusted than it is.
func FromProto(p *pb.IdentityContextProto) *authidentity.IdentityContext {
	if p == nil || (p.ContractVersion != "" && p.ContractVersion != authidentity.ContractVersion) {
		return nil
	}
	c := &authidentity.IdentityContext{
		Subject:           principalFromProto(p.Subject, true),
		Actor:             principalFromProto(p.Actor, true),
		AgentID:           bound(p.AgentId),
		UserID:            id32(p.UserId),
		AppID:             id32(p.AppId),
		CredentialType:    credentialType(p.CredentialType),
		SenderConstrained: p.SenderConstrained,
		TokenJTIHash:      bound(p.TokenJtiHash),
		SessionID:         bound(p.SessionId),

		AgentTypeConflict:     p.AgentTypeConflict,
		ManagedPolicyConflict: p.ManagedPolicyConflict,
	}
	for i, a := range p.PriorActors {
		if i == maxPriorActors {
			break
		}
		if pa := principalFromProto(a, false); pa != nil {
			c.PriorActors = append(c.PriorActors, *pa)
		}
	}
	if id := bound(p.ClientId); id != "" {
		c.Client = &authidentity.Client{ID: id}
	}
	if t := p.AgentType; t != nil && t.Id != "" {
		c.AgentType = &authidentity.AgentType{ID: bound(t.Id), Version: bound(t.Version), Source: agentTypeSource(t.Source)}
	}
	if m := p.ManagedPolicy; m != nil && m.Id != "" {
		c.ManagedPolicy = &authidentity.ManagedPolicy{
			ID: bound(m.Id), Version: bound(m.Version), Checksum: bound(m.Checksum), Verification: verification(m.Verification),
		}
	}
	return c
}

func principalToProto(p *authidentity.Principal) *pb.IdentityPrincipalProto {
	if p == nil {
		return nil
	}
	return &pb.IdentityPrincipalProto{
		Iss: p.Issuer, Id: p.ID, Verification: string(p.Verification), Acr: p.ACR, Amr: p.AMR, Parent: p.Parent,
		AgentUserId: p.AgentUserID,
	}
}

// principalFromProto reads a principal; full is false for a prior actor,
// which carries an issuer and id only.
func principalFromProto(p *pb.IdentityPrincipalProto, full bool) *authidentity.Principal {
	if p == nil || p.Id == "" {
		return nil
	}
	out := &authidentity.Principal{Issuer: bound(p.Iss), ID: bound(p.Id)}
	if !full {
		return out
	}
	out.Verification = verification(p.Verification)
	out.ACR = bound(p.Acr)
	out.Parent = bound(p.Parent)
	out.AgentUserID = bound(p.AgentUserId)
	for i, m := range p.Amr {
		if i == maxAMR {
			break
		}
		out.AMR = append(out.AMR, bound(m))
	}
	return out
}

func verification(s string) authidentity.Verification {
	switch v := authidentity.Verification(s); v {
	case authidentity.VerificationVerified, authidentity.VerificationAsserted, authidentity.VerificationDeclared:
		return v
	}
	return authidentity.VerificationNone
}

func credentialType(s string) authidentity.CredentialType {
	switch t := authidentity.CredentialType(s); t {
	case authidentity.CredentialAPIKey, authidentity.CredentialAppSecret, authidentity.CredentialJWT,
		authidentity.CredentialOAuthOpaque, authidentity.CredentialSession, authidentity.CredentialSVIDJWT,
		authidentity.CredentialSVIDX509, authidentity.CredentialMTLS:
		return t
	}
	return ""
}

func agentTypeSource(s string) authidentity.AgentTypeSource {
	switch v := authidentity.AgentTypeSource(s); v {
	case authidentity.AgentTypeRegistry, authidentity.AgentTypeToken, authidentity.AgentTypeDeclared, authidentity.AgentTypeDetected:
		return v
	}
	return ""
}

// id32 is a Studio id from the wire; 0 for one out of range.
func id32(v uint64) uint {
	if v > math.MaxUint32 {
		return 0
	}
	return uint(v)
}

// bound cuts s to maxString bytes on a rune boundary.
func bound(s string) string {
	if len(s) <= maxString {
		return s
	}
	s = s[:maxString]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// PrincipalToProto converts a subject or actor (an auth plugin's answer).
func PrincipalToProto(p *authidentity.Principal) *pb.IdentityPrincipalProto {
	return principalToProto(p)
}

// PrincipalFromProto reads a subject or actor from a peer, with the same
// bounds as FromProto. Nil when it names no one.
func PrincipalFromProto(p *pb.IdentityPrincipalProto) *authidentity.Principal {
	return principalFromProto(p, true)
}
