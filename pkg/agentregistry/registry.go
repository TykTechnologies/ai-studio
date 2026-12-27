// Package agentregistry resolves the Agent of an authenticated gateway
// request on a Microgateway (TAS-84 znqr.12, identity contract sections 2
// and 5). In AI Studio an Agent is an App of kind agent; the snapshot
// carries each agent App the edge may serve, with its status and identity
// bindings (pb.AgentAppConfig), and an edge builds a Registry from them.
package agentregistry

import (
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// Agent is an agent App as the registry holds it.
type Agent struct {
	AppID     uint
	Name      string
	AgentType string
	Status    string
	// MinAssurance is the agent's own minimum assurance; Apply puts it on
	// the identity and the proxy enforces it (midsommar-clean-znqr.37).
	MinAssurance string
	// MayAssertSubject: the agent may name the subject it acts for (R9),
	// one SubjectPattern permits (authidentity.SubjectPatternPermits).
	MayAssertSubject bool
	SubjectPattern   string
}

// Usable reports whether calls may be made as the agent: only while it is
// active (models.App.AgentUsable).
func (a *Agent) Usable() bool { return a != nil && a.Status == models.AgentStatusActive }

// Key is an identity binding (models.AppTokenBinding): its kind, the token
// issuer and tenant for the token kinds, and the bound value.
type Key struct {
	Kind     string
	IssuerID uint
	TenantID string
	Value    string
}

// Registry is the agent Apps of one snapshot and what their bindings
// resolve. It is never modified once built.
type Registry struct {
	agents   map[uint]*Agent
	bindings map[Key]*Agent
	// anyTenant is the token subject and Entra agent bindings without their
	// tenant (EntraAgent, OtherTenant).
	anyTenant map[Key]*Agent
	// unresolved is the Apps known to be agents that agents does not hold.
	unresolved map[uint]bool
	// unchecked: the gateway could not read which agents are suspended
	// (NewUnchecked).
	unchecked bool
	// untold: the control plane has not sent its agents yet (NewUntold).
	untold bool
}

// ErrUnresolved: the request's App is an agent, but its registry entry (its
// status and minimum assurance) has not reached this gateway. The request
// is refused as one that cannot be checked right now, never served as an
// ordinary App's.
var ErrUnresolved = errors.New("the App is an agent whose configuration has not reached this gateway")

// New builds the registry of a snapshot's agent Apps. Entries without an
// App id are left out, and a binding repeated across agents (the hub keeps
// them unique) resolves to none of them.
func New(cfgs []*pb.AgentAppConfig) *Registry {
	r := &Registry{agents: map[uint]*Agent{}, bindings: map[Key]*Agent{}, anyTenant: map[Key]*Agent{}}
	repeated := map[Key]bool{}
	for _, c := range cfgs {
		if c == nil || c.AppId == 0 {
			continue
		}
		a := &Agent{AppID: uint(c.AppId), Name: c.Name, AgentType: c.AgentType, Status: c.Status, MinAssurance: c.MinAssurance,
			MayAssertSubject: c.MayAssertSubject, SubjectPattern: c.AssertSubjectPattern}
		r.agents[a.AppID] = a
		for _, b := range c.Bindings {
			if b == nil || b.Value == "" {
				continue
			}
			k := Key{Kind: b.Kind, IssuerID: uint(b.IssuerId), TenantID: b.TenantId, Value: b.Value}
			if prev, ok := r.bindings[k]; ok && prev != a {
				repeated[k] = true
			}
			r.bindings[k] = a
			if slices.Contains(subjectKinds, k.Kind) {
				k.TenantID = ""
				if r.anyTenant[k] == nil {
					r.anyTenant[k] = a
				}
			}
		}
	}
	for k := range repeated {
		delete(r.bindings, k)
	}
	return r
}

// NewKnowing is New for a gateway that also knows which Apps are agents: one
// of known without an entry in cfgs is Unresolved.
func NewKnowing(cfgs []*pb.AgentAppConfig, known map[uint32]bool) *Registry {
	r := New(cfgs)
	for id := range known {
		if r.agents[uint(id)] != nil {
			continue
		}
		if r.unresolved == nil {
			r.unresolved = map[uint]bool{}
		}
		r.unresolved[uint(id)] = true
	}
	return r
}

// NewUnchecked is NewKnowing for a gateway that could not read the agents
// it last held, so an agent it does not know, or one suspended since, may
// be behind any request with a verified actor: those, and every agent
// App's, are Unresolved. Agents it holds as suspended are refused as such.
func NewUnchecked(cfgs []*pb.AgentAppConfig, known map[uint32]bool) *Registry {
	r := NewKnowing(cfgs, known)
	r.unchecked = true
	return r
}

// NewUntold is NewKnowing for a gateway that has only a snapshot's agents, as
// the control plane has not sent it any others yet. Those it has are resolved
// as in NewKnowing.
func NewUntold(cfgs []*pb.AgentAppConfig, known map[uint32]bool) *Registry {
	r := NewKnowing(cfgs, known)
	r.untold = true
	return r
}

// Unresolved reports whether appID is known to be an agent App that the
// registry has no entry for, or cannot vouch for (ErrUnresolved).
func (r *Registry) Unresolved(appID uint) bool {
	return r != nil && (r.unresolved[appID] || r.unchecked && r.agents[appID] != nil)
}

// IsAgent reports whether appID is an agent App, with an entry or not.
func (r *Registry) IsAgent(appID uint) bool { return r.Agent(appID) != nil || r.Unresolved(appID) }

// Unchecked reports whether the registry cannot say who is an agent
// (NewUnchecked): an actor it does not know may be one.
func (r *Registry) Unchecked() bool { return r != nil && r.unchecked }

// Untold reports whether agents may be missing because the control plane has
// not sent them yet (NewUntold).
func (r *Registry) Untold() bool { return r == nil || r.untold }

// Agent returns the agent App with id appID, or nil when it is not one.
func (r *Registry) Agent(appID uint) *Agent {
	if r == nil {
		return nil
	}
	return r.agents[appID]
}

// Bound returns the agent App k is bound to, or nil.
func (r *Registry) Bound(k Key) *Agent {
	if r == nil || k.Value == "" {
		return nil
	}
	return r.bindings[k]
}

// EntraAgent returns the agent App that value is bound to as an Entra agent of
// the issuer, whatever tenant the binding names, or nil. An identity is bound
// once per issuer; of several bindings, the first counts.
func (r *Registry) EntraAgent(issuerID uint, value string) *Agent {
	if r == nil || value == "" {
		return nil
	}
	return r.anyTenant[Key{Kind: models.AppBindingEntraAgent, IssuerID: issuerID, Value: value}]
}

// subjectKinds are the bindings that name an agent by its ID from the issuer.
var subjectKinds = []string{models.AppBindingTokenSubject, models.AppBindingEntraAgent}

// OtherTenant returns the agent App that the request's verified actor or its
// verified subject is bound to with another tenant than the token's, or with
// none, or nil. The actor comes first. If a binding with the token's tenant, of
// any kind, names the actor, it is that binding's agent, and only the subject
// is looked at.
//
// It is for refusing the token: only a binding with the token's tenant makes a
// request run as the agent (Resolve).
func (r *Registry) OtherTenant(req Request) *Agent {
	if r == nil || req.Identity == nil || req.IssuerID == 0 {
		return nil
	}
	if actor := req.Identity.Actor; actor.Verified() && actor.IssuedBy(req.IssuerURL) {
		if a, _ := r.fromActor(req); a == nil {
			if a := r.otherTenant(req, actor.ID); a != nil {
				return a
			}
		}
	}
	if subject := req.Identity.Subject; subject.Verified() {
		return r.otherTenant(req, subject.ID)
	}
	return nil
}

func (r *Registry) otherTenant(req Request, id string) *Agent {
	var other *Agent
	for _, kind := range subjectKinds {
		if r.Bound(Key{Kind: kind, IssuerID: req.IssuerID, TenantID: req.TenantID, Value: id}) != nil {
			return nil
		}
		if other == nil && id != "" {
			other = r.anyTenant[Key{Kind: kind, IssuerID: req.IssuerID, Value: id}]
		}
	}
	return other
}

// Request is what an authenticated request presents, for resolving its
// Agent.
type Request struct {
	// Identity is the request's identity context.
	Identity *authidentity.IdentityContext
	// IssuerID, IssuerURL and TenantID are the token issuer and tenant of a
	// natively token-authenticated request (0 and "" otherwise). An actor
	// that another issuer names matches none of this issuer's bindings.
	// IssuerID without IssuerURL is an issuer the gateway no longer has: whose
	// a verified actor is cannot be told (IssuerUnknown).
	IssuerID  uint
	IssuerURL string
	TenantID  string
	// OAuthClient is set when Identity.Client is a client of Studio's own
	// OAuth server (oauth_client and cimd bindings) rather than a token
	// issuer's client.
	OAuthClient bool
}

// IssuerUnknown reports whether the request has a verified actor and a token
// issuer whose URL is not known, so that the actor may be an agent that
// nothing here recognizes. Such a request is not served (ErrUnresolved).
func (req Request) IssuerUnknown() bool {
	return req.IssuerID != 0 && req.IssuerURL == "" && req.Identity != nil && req.Identity.Actor.Verified()
}

// Refusal reasons, for logs only (contract section 5: the client gets the
// code alone).
const (
	ReasonAgentSuspended = "agent_suspended"
	ReasonSubjectIsAgent = "subject_is_agent"
)

// Resolve returns the request's Agent (nil when it has none), the refusal
// to answer with (*authidentity.Error), or ErrUnresolved.
//
// The Agent comes from the verified actor, else the client, else the App
// the request authenticated as when that is an agent App (its own key,
// token client or OAuth token: the key binding). An actor and a client
// bound to different agents is not a conflict: the actor wins (contract
// section 2).
//
// A human subject (one the credential's rules recorded as the subject, so
// not the client acting for itself) that is bound as an agent is refused
// with invalid_token: the token says human, the registry says agent, a
// misconfiguration never resolved silently.
//
// A suspended or revoked Agent is refused with agent_suspended, and so is a
// request authenticated as a suspended or revoked agent App whatever Agent
// it resolves to: the App's access is the agent's.
func (r *Registry) Resolve(req Request) (*Agent, error) {
	id := req.Identity
	if r == nil || id == nil {
		return nil, nil
	}
	if req.IssuerID != 0 && id.Subject.Verified() {
		for _, kind := range subjectKinds {
			if r.Bound(Key{Kind: kind, IssuerID: req.IssuerID, TenantID: req.TenantID, Value: id.Subject.ID}) != nil {
				return nil, authidentity.NewError(authidentity.ErrInvalidToken, ReasonSubjectIsAgent)
			}
		}
	}
	if req.IssuerUnknown() {
		return nil, ErrUnresolved
	}
	agent, _ := r.fromActor(req)
	if agent == nil {
		agent = r.fromClient(req)
	}
	if agent == nil {
		agent = r.Agent(id.AppID)
	}
	if app := r.Agent(id.AppID); app != nil && !app.Usable() {
		return nil, authidentity.NewError(authidentity.ErrAgentSuspended, ReasonAgentSuspended+": app "+strconv.FormatUint(uint64(app.AppID), 10)).ForApp(app.AppID)
	}
	if agent != nil && !agent.Usable() {
		return nil, authidentity.NewError(authidentity.ErrAgentSuspended, ReasonAgentSuspended+": agent "+strconv.FormatUint(uint64(agent.AppID), 10)).ForApp(agent.AppID)
	}
	if r.Unresolved(id.AppID) || r.unchecked && (agent != nil || id.Actor.Verified()) {
		return nil, ErrUnresolved
	}
	return agent, nil
}

// ActorAgent returns the agent the request's verified actor is bound to,
// usable or not, and the kind of the binding; nil when there is none.
func (r *Registry) ActorAgent(req Request) (agent *Agent, kind string) {
	if r == nil || req.Identity == nil {
		return nil, ""
	}
	return r.fromActor(req)
}

// fromActor is the agent the verified actor is bound to: under the token
// issuer, when that is the issuer that names the actor, as a token subject,
// an Entra agent or a client (a client acting for itself is the actor); as a
// SPIFFE ID when a workload identity authenticated.
func (r *Registry) fromActor(req Request) (*Agent, string) {
	actor := req.Identity.Actor
	if !actor.Verified() {
		return nil, ""
	}
	if req.IssuerID != 0 && actor.IssuedBy(req.IssuerURL) {
		for _, kind := range []string{models.AppBindingTokenSubject, models.AppBindingEntraAgent, models.AppBindingTokenClient} {
			if a := r.Bound(Key{Kind: kind, IssuerID: req.IssuerID, TenantID: req.TenantID, Value: actor.ID}); a != nil {
				return a, kind
			}
		}
	}
	switch req.Identity.CredentialType {
	case authidentity.CredentialSVIDJWT, authidentity.CredentialSVIDX509:
		if a := r.Bound(Key{Kind: models.AppBindingSPIFFE, Value: actor.ID}); a != nil {
			return a, models.AppBindingSPIFFE
		}
	}
	return nil, ""
}

// fromClient is the agent the token's client is bound to: an issuer's
// client, or a client of Studio's OAuth server (by client id, or by its
// metadata document URL).
func (r *Registry) fromClient(req Request) *Agent {
	client := req.Identity.Client
	if client == nil || client.ID == "" {
		return nil
	}
	if req.OAuthClient {
		if a := r.Bound(Key{Kind: models.AppBindingOAuthClient, Value: client.ID}); a != nil {
			return a
		}
		return r.Bound(Key{Kind: models.AppBindingCIMD, Value: client.ID})
	}
	if req.IssuerID != 0 {
		return r.Bound(Key{Kind: models.AppBindingTokenClient, IssuerID: req.IssuerID, TenantID: req.TenantID, Value: client.ID})
	}
	return nil
}

// Apply records agent on id: agent_id is the agent App's id, the agent
// name its name, and the registry's agent type (when it has one) is the
// verified agent_type (authidentity.Sources.Registry). header is the
// request's headers, so a declared X-Tyk-Agent-Type that differs marks
// agent_type_conflict.
func Apply(id *authidentity.Identity, agent *Agent, header http.Header) {
	if id == nil || agent == nil {
		return
	}
	id.AgentID = strconv.FormatUint(uint64(agent.AppID), 10)
	id.AgentName = agent.Name
	id.AgentMinAssurance = authidentity.Assurance(agent.MinAssurance)
	id.AgentMayAssertSubject, id.AgentSubjectPattern = agent.MayAssertSubject, agent.SubjectPattern
	if agent.AgentType != "" {
		id.ApplySources(authidentity.Sources{Registry: &authidentity.AgentType{ID: agent.AgentType}, Header: header})
	}
}
