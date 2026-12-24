// Package authidentity carries who authenticated a gateway request, and how,
// on the request context: the identity context of the agent identity
// contract (IdentityContext, contract v1 section 3) and the Studio
// authentication method. The proxy's credential validator records it; the
// analytics writers, the post-auth hook and the plugins read it. It is a leaf
// package so analytics can read it without importing the proxy.
package authidentity

import "context"

// Authentication methods (Identity.Method).
const (
	MethodAppKey = "app_key" // an app secret, as a bearer token or an API key
	MethodOAuth  = "oauth"   // a Studio OAuth access token (MCP)
	MethodPlugin = "plugin"  // an auth plugin
	MethodToken  = "token"   // native token auth: an external IdP's JWT (TAS-51)
)

// ClaimActor is the claim an auth plugin, or native token auth, sets to the
// agent acting for the subject (a delegated token's act or azp). It is
// recorded with the request as the acting agent.
const ClaimActor = "auth_actor"

// Identity is who authenticated a request and how: the contract identity
// context (IdentityContext, which carries AppID and UserID), and how Studio
// authenticated it.
type Identity struct {
	IdentityContext
	Method string // Method*
	// The plugin that authenticated the request (MethodPlugin).
	PluginID   uint
	PluginName string
	// AgentName is the resolved Agent's name (the agent App's), for
	// tyk.identity.agent.name; not part of the contract's JSON shape.
	AgentName string
	// AgentMinAssurance is the resolved Agent's own minimum assurance (the
	// agent App's min_assurance); empty is none. Enforced with the
	// resource's requirements; not part of the contract's JSON shape.
	AgentMinAssurance Assurance
	// AgentMayAssertSubject: the resolved Agent may name the subject it
	// acts for (R9), one that AgentSubjectPattern permits (empty: any).
	// Not part of the contract's JSON shape.
	AgentMayAssertSubject bool
	AgentSubjectPattern   string
	// SubjectFromHint: the subject is the request's on-behalf-of hint,
	// asserted or declared. The loopback hands it to the inner hop with
	// the context. Not part of the contract's JSON shape.
	SubjectFromHint bool
	// HintReplaced is the id of the subject the hint took the place of: a
	// declared one, such as the user an auth plugin named. VouchedSubject
	// keeps it.
	HintReplaced string
	// Claims are the auth plugin's claims (or native token auth's), for
	// post-auth plugins and audit. ClaimActor among them is also the actor.
	Claims map[string]string
	// Delegated: the request's access is narrowed to UserID's entitlements
	// (contract section 5, the delegation policy, TAS-84 znqr.25): an
	// agent token acting for a resolved user, a Studio ID-JAG token, or a
	// token acting as its user (R12). Personal keys, sign-in tokens and
	// OAuth consent tokens are not narrowed. Not part of the contract's
	// JSON shape; the loopback hands it to the inner hop with the context.
	Delegated bool
}

// OnBehalfOf is the subject the request was made for, as recorded in
// analytics (on_behalf_of: the subject id); empty with no subject.
func (id *Identity) OnBehalfOf() string {
	if id == nil || id.Subject == nil {
		return ""
	}
	return id.Subject.ID
}

// VouchedSubject is OnBehalfOf as it is without the on-behalf-of hint: the
// subject the credential or an auth plugin named, never the one the caller
// named itself, permitted or not. For what takes the subject as who the
// request belongs to.
func (id *Identity) VouchedSubject() string {
	if id != nil && id.SubjectFromHint {
		return id.HintReplaced
	}
	return id.OnBehalfOf()
}

// ActingAgent is the agent acting for the subject, as recorded in analytics
// (acting_agent): the actor id, or the client id when there is no actor
// (contract section 9, rule R4); empty with neither.
func (id *Identity) ActingAgent() string {
	if id == nil {
		return ""
	}
	if id.Actor != nil && id.Actor.ID != "" {
		return id.Actor.ID
	}
	if id.Client != nil {
		return id.Client.ID
	}
	return ""
}

// Context returns the request's identity context, or nil.
func (id *Identity) Context() *IdentityContext {
	if id == nil {
		return nil
	}
	return &id.IdentityContext
}

type key struct{}

// With returns ctx carrying id.
func With(ctx context.Context, id *Identity) context.Context {
	return context.WithValue(ctx, key{}, id)
}

// From returns the identity recorded on ctx, or nil.
func From(ctx context.Context) *Identity {
	if ctx == nil {
		return nil
	}
	id, _ := ctx.Value(key{}).(*Identity)
	return id
}

// FromPlugin is a subject or actor an auth plugin returned, as the identity
// records it. "verified" is kept only when the plugin was given a
// credential to validate; "asserted" counts as "declared", since a plugin
// is not an Agent allowed to assert subjects (R9); anything else is
// "declared". Nil when p names no one. p is not changed.
func FromPlugin(p *Principal, credential bool) *Principal {
	if p == nil || p.ID == "" {
		return nil
	}
	out := *p
	if out.Verification != VerificationVerified || !credential {
		out.Verification = VerificationDeclared
	}
	return &out
}
