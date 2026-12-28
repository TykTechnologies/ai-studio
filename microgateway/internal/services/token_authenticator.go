package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	"github.com/TykTechnologies/midsommar/v2/pkg/warnlimit"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
)

// ErrTokenAuthUnavailable: an endpoint has token auth on, but this edge
// cannot run it (a Community Edition build, with no validator registered).
// The request is refused with a 503, never served with app keys.
var ErrTokenAuthUnavailable = errors.New("token auth is on for this endpoint, but this gateway has no token validator")

// EndpointTokenAuthSetting is an endpoint's token auth (database.EndpointTokenAuth).
type EndpointTokenAuthSetting struct {
	IssuerIDs    []uint
	AllowAppKeys bool
}

// TokenAuthenticator runs native token auth on the edge (TAS-51): the
// endpoint's setting from the database, the validator fed the installed
// issuers and settings, the client looked up in the binding table.
type TokenAuthenticator struct {
	db       *gorm.DB
	decrypt  func(string) (string, error)
	bindings *TokenBindingStore // nil: no table (not an edge), every client is unknown

	validator tokenauth.Validator // nil: none registered (CE)

	mu sync.Mutex // serialises the validator feed
	// fed is the installed snapshot the validator has, read without a
	// lock on every request (nil: never fed).
	fed atomic.Pointer[fedTokenAuth]

	// endpoints is the endpoints' token auth as of a config generation,
	// read without a lock on every request; reloadMu serialises reloads.
	endpoints atomic.Pointer[endpointTokenAuths]
	reloadMu  sync.Mutex
	// reloadErrAt and reloadErr are the last failed reload (under
	// reloadMu): the requests that waited for it share its error instead
	// of each reading again in turn.
	reloadErrAt time.Time
	reloadErr   error

	// clients resolves clients the table does not name, or whose App this
	// edge does not hold, with the control plane (auto-provisioning).
	clients tokenClients

	// requestUser asks the hub to provision a user (token_users.go); nil:
	// it is not asked. userAsks rate-limits it per subject.
	requestUser func(tokenauth.UserProvisionRequest)
	userAsks    userProvisionAsks
	// userSyncs brings a user's groups up to date with a token
	// (token_user_groups.go).
	userSyncs userSyncs

	// credentials is the edge's synced credential list, which says whether
	// a user's membership is active (token_users.go); nil on an edge
	// without full credential sync. warnings limits its log lines.
	credentials *CredentialSync
	warnings    warnlimit.Limiter
	now         func() time.Time // time.Now, but in tests
}

// fedTokenAuth names the installed snapshot the validator was fed (from
// is nil when nothing was installed).
type fedTokenAuth struct{ from *tokenAuthSnapshot }

// endpointTokenAuths is the endpoints' token auth read at gen.
type endpointTokenAuths struct {
	gen      uint64
	settings map[endpointKey]EndpointTokenAuthSetting
}

// NewTokenAuthenticator returns the edge's token authenticator. decrypt
// decrypts the issuers' request header values; bindings is the edge's
// binding table.
func NewTokenAuthenticator(db *gorm.DB, decrypt func(string) (string, error), bindings *TokenBindingStore) *TokenAuthenticator {
	if db != nil {
		_ = database.EnsureConfigGenerationCallbacks(db)
	}
	return &TokenAuthenticator{db: db, decrypt: decrypt, bindings: bindings, validator: tokenauth.New(), now: time.Now}
}

// endpointKey names an endpoint in endpointTokenAuths: a lookup builds no
// string.
type endpointKey struct {
	objectType string
	id         uint
}

// Endpoint returns the token auth of an endpoint (objectType is a
// database.EndpointType*, which match proxy.AuthTarget kinds); ok is false
// when it is off. An error (the database could not be read) refuses the
// request.
func (a *TokenAuthenticator) Endpoint(objectType string, id uint) (setting EndpointTokenAuthSetting, ok bool, err error) {
	if a.db == nil {
		return EndpointTokenAuthSetting{}, false, nil
	}
	gen := database.ConfigGeneration()
	cur := a.endpoints.Load()
	if cur == nil || cur.gen != gen {
		start := time.Now()
		a.reloadMu.Lock()
		defer a.reloadMu.Unlock()
		// Read again under the lock (and before the Find): a reload never
		// stores an older generation over a newer one.
		gen = database.ConfigGeneration()
		if cur = a.endpoints.Load(); cur == nil || cur.gen != gen {
			if a.reloadErrAt.After(start) {
				// A reload that began after this request arrived failed:
				// refuse with it. A later request reads again.
				return EndpointTokenAuthSetting{}, false, a.reloadErr
			}
			var rows []database.EndpointTokenAuth
			if err := a.db.Find(&rows).Error; err != nil {
				a.reloadErrAt, a.reloadErr = time.Now(), err
				return EndpointTokenAuthSetting{}, false, err
			}
			m := make(map[endpointKey]EndpointTokenAuthSetting, len(rows))
			for _, r := range rows {
				m[endpointKey{r.ObjectType, r.ObjectID}] = EndpointTokenAuthSetting{IssuerIDs: r.IssuerIDs, AllowAppKeys: r.AllowAppKeys}
			}
			cur = &endpointTokenAuths{gen: gen, settings: m}
			a.endpoints.Store(cur)
		}
	}
	setting, ok = cur.settings[endpointKey{objectType, id}]
	return setting, ok, nil
}

// TokenAuthentication is a token that authenticated: who it is for, and
// the App its client is bound to, or for a token that acts as its user
// (token_users.go) the user and the member App and project it resolved to.
type TokenAuthentication struct {
	AppID uint
	*tokenauth.Result
	UserID  uint
	Project *projects.Resolution
	// ForUserID: the client or the verified actor is bound to an agent App
	// and the token's verified subject is linked to this user, for whom the
	// agent acts (TAS-84 znqr.25). AppID is the App the client is bound to,
	// or the agent App when the client is unbound.
	ForUserID uint
}

// Authenticate validates credential (an Authorization value) against the
// issuers the endpoint accepts (and, when it names none, the SPIFFE trust
// domains) and looks its client up in the binding
// table. A refusal is a *tokenauth.RefusalError; ErrTokenAuthUnavailable
// when this edge has no validator.
func (a *TokenAuthenticator) Authenticate(ctx context.Context, credential string, setting EndpointTokenAuthSetting) (*TokenAuthentication, error) {
	return a.AuthenticateRequest(ctx, credential, setting, "")
}

// AuthenticateRequest is Authenticate for a request that names project (its
// X-Tyk-Project, "" for none), which a token acting as its user resolves
// with (token_users.go). A refusal is also an *authidentity.Error
// (subject_not_provisioned) or a *projects.Error.
func (a *TokenAuthenticator) AuthenticateRequest(ctx context.Context, credential string, setting EndpointTokenAuthSetting, project string) (*TokenAuthentication, error) {
	if a.validator == nil {
		return nil, ErrTokenAuthUnavailable
	}
	a.feed()
	res, err := a.validator.Validate(ctx, credential, setting.IssuerIDs)
	if err != nil {
		return nil, workloadRefusal(err)
	}
	if res.SPIFFEID != "" {
		// An endpoint that names its issuers accepts tokens of those only.
		// Refused before the Agent is looked up, so the answer does not
		// tell whether the SPIFFE ID is bound.
		if len(setting.IssuerIDs) > 0 {
			return nil, refuseWorkload(tokenauth.ReasonUnknownIssuer, "the endpoint accepts only the issuers it names, so no JWT-SVID")
		}
		return a.authenticateWorkload(ctx, res)
	}
	client, err := a.tokenClient(res)
	if err != nil {
		return nil, err
	}
	key, ok, appID, user := client.key, client.bound, client.appID, client.user
	if ok {
		held, err := a.hasApp(appID)
		if err != nil {
			return nil, err
		}
		if held {
			return a.bound(ctx, res, appID, user, credential)
		}
	}
	// Not bound: the token's verified actor may be an agent of its own, which
	// the request then runs as.
	if !ok {
		agentID, err := a.actorApp(ctx, res, 0)
		if err != nil {
			return nil, err
		}
		if agentID != 0 {
			return a.bound(ctx, res, agentID, user, credential)
		}
	}
	// Else a token whose verified subject is linked to a user with a
	// project member App acts as that user (TAS-84 znqr.27). A linked user
	// with none is not one this edge can serve as its own access: the
	// client may still be auto-provisioned an App, else the subject is not
	// provisioned here.
	if !ok && user.linked && user.link.HasMemberApp {
		link, err := a.followGroups(ctx, res, user.link, credential)
		if err != nil {
			return nil, refusedToken(res, 0, err)
		}
		return a.authenticateUser(ctx, res, link, project)
	}
	// Not bound here (auto-provisioning), or bound to an App this edge
	// does not hold yet: the control plane resolves it.
	appID, err = a.resolveClient(ctx, res, key, ok, appID)
	if off := (*clientOffError)(nil); errors.As(err, &off) {
		return nil, a.clientAppOff(res, off.appID)
	}
	if err != nil {
		// An unbound client the hub does not provision either: a verified
		// subject is a user this edge has none for.
		if !ok && user.subject != "" && isUnknownClient(err) {
			return nil, refusedToken(res, 0, a.notProvisioned(res, user.subject, credential))
		}
		return nil, err
	}
	return a.bound(ctx, res, appID, user, credential)
}

// tokenClient is a validated token's client, with the App the binding table
// has for it, and its verified user.
type tokenClient struct {
	key   tokenbinding.Key
	bound bool
	appID uint32
	// agent is the usable agent App the registry has the client bound to, 0
	// when there is none. It may know the client before the table does.
	agent uint32
	user  tokenUser
}

// tokenClient looks a validated token's client and user up. A client of a
// suspended agent or of an App that is switched off is refused, and so is a
// disabled user, whichever App or agent carries the token.
func (a *TokenAuthenticator) tokenClient(res *tokenauth.Result) (tokenClient, error) {
	c := tokenClient{key: tokenbinding.Key{IssuerID: uint32(res.IssuerID), TenantID: res.TenantID, ClientID: res.ClientID}}
	if err := a.bindingsReady(); err != nil {
		return c, err
	}
	// A client bound to a suspended or revoked agent App is refused as the
	// agent (TAS-84 znqr.135), also when the registry has it before the
	// binding table marks the client's App off.
	if agent := InstalledAgents().Bound(agentregistry.Key{Kind: models.AppBindingTokenClient, IssuerID: res.IssuerID, TenantID: res.TenantID, Value: res.ClientID}); agent != nil {
		if !agent.Usable() {
			return c, refusedToken(res, agent.AppID, agentSuspended(agent.AppID))
		}
		c.agent = uint32(agent.AppID)
	}
	if a.bindings == nil {
		return c, &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownClient, IssuerSlug: res.IssuerSlug, Err: errors.New("no binding table")}
	}
	binding, ok := a.bindings.Lookup(c.key.IssuerID, c.key.TenantID, c.key.ClientID)
	if binding.Off {
		// Refused, not looked at as an unbound client: its token is not the
		// user's own access, nor the actor's.
		return c, a.clientAppOff(res, binding.AppID)
	}
	c.bound, c.appID = ok, binding.AppID
	if err := a.unprovenAgent(res); err != nil {
		return c, err
	}
	if err := agentOfOtherTenant(res); err != nil {
		return c, err
	}
	if c.user = a.tokenUser(res); c.user.link.Disabled {
		return c, userDisabled(res, c.appID)
	}
	return c, nil
}

// unprovenAgent refuses a token without the claims that identify an agent
// (tokenauth.UnprovenAgent) when its client is bound as an Entra agent. The
// registry answers from memory. While the edge cannot read the agents it last
// held, or the control plane has not sent it any yet, a client it does not know
// as one gets a retryable 503.
func (a *TokenAuthenticator) unprovenAgent(res *tokenauth.Result) error {
	token := res.UnprovenAgent
	if token == nil {
		return nil
	}
	registry := InstalledAgents()
	agent := registry.EntraAgent(res.IssuerID, token.ClientID)
	if agent == nil {
		switch {
		case registry.Unchecked():
			return fmt.Errorf("the token's client may be an agent, and the agents this gateway last held cannot be read: %w", coresvc.ErrCredentialCheckUnavailable)
		case registry.Untold():
			return fmt.Errorf("the token's client may be an agent, and the control plane has not sent this gateway its agents yet: %w", coresvc.ErrCredentialCheckUnavailable)
		}
		return nil
	}
	// The refusal names the agent, and no subject.
	refused := *res
	refused.Identity = &authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT, Client: &authidentity.Client{ID: res.ClientID},
		Actor: &authidentity.Principal{Issuer: installedIssuer(res.IssuerID).GetIssuerUrl(), ID: token.ClientID, Verification: authidentity.VerificationVerified}}
	if !agent.Usable() {
		return refusedToken(&refused, agent.AppID, agentSuspended(agent.AppID))
	}
	return agentTokenRefused(&refused, agent, tokenauth.ReasonAgentUnproven, token.Detail)
}

// agentOfOtherTenant refuses a token that names an agent whose binding has
// another tenant than the token, or none (agentregistry.Registry.OtherTenant).
// While the edge cannot read the agents it last held, one it does not find is
// left to the checks of the actor.
func agentOfOtherTenant(res *tokenauth.Result) error {
	agent := InstalledAgents().OtherTenant(agentregistry.Request{Identity: res.Identity, IssuerID: res.IssuerID,
		IssuerURL: installedIssuer(res.IssuerID).GetIssuerUrl(), TenantID: res.TenantID})
	switch {
	case agent == nil:
		return nil
	case !agent.Usable():
		return refusedToken(res, agent.AppID, agentSuspended(agent.AppID))
	}
	return agentTokenRefused(res, agent, tokenauth.ReasonAgentTenant,
		"the tenant ID of the agent's identity binding is not the token's: check the binding, and if it is wrong, remove it and add it with the agent's tenant ID")
}

// agentTokenRefused is the refusal of a token of agent's as invalid_token,
// which the audit trail records with detail.
func agentTokenRefused(res *tokenauth.Result, agent *agentregistry.Agent, reason tokenauth.Reason, detail string) error {
	answer := authidentity.NewError(authidentity.ErrInvalidToken, string(reason)+": "+detail).ForApp(agent.AppID)
	answer.Audit = true
	return refusedToken(res, agent.AppID, &answeredRefusal{answer: answer,
		refusal: &tokenauth.RefusalError{Reason: reason, IssuerSlug: res.IssuerSlug, Err: errors.New(detail)}})
}

// clientAppOff refuses a client bound to an App that is not served now: an
// agent as every other credential of it is, any other App's as an unknown
// client; only the log says why.
func (a *TokenAuthenticator) clientAppOff(res *tokenauth.Result, appID uint32) error {
	if a.agentApp(appID) {
		return refusedToken(res, uint(appID), agentSuspended(uint(appID)))
	}
	return refusedToken(res, uint(appID), &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownClient, IssuerSlug: res.IssuerSlug,
		Err: fmt.Errorf("the client's App %d, its credential or its owner is switched off", appID)})
}

// clientOffError is resolveClient's answer for a client whose App was
// switched off meanwhile. Requests share the answer, and each refuses its own
// token with clientAppOff.
type clientOffError struct{ appID uint32 }

func (e *clientOffError) Error() string {
	return fmt.Sprintf("the client's App %d is switched off", e.appID)
}

// feed gives the validator the installed issuers and settings when they
// changed since it was last fed. Unchanged (every request but the first
// after an install), it takes no lock.
func (a *TokenAuthenticator) feed() {
	snap := installedTokenAuth.Load()
	if f := a.fed.Load(); f != nil && f.from == snap {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Read again under the lock: a feed that ran while this one waited
	// may already have fed the newer snapshot.
	snap = installedTokenAuth.Load()
	if f := a.fed.Load(); f != nil && f.from == snap {
		return
	}
	a.validator.Update(InstalledTokenAuth(a.decrypt))
	a.fed.Store(&fedTokenAuth{from: snap})
	if snap != nil {
		log.Debug().Int("issuers", len(snap.issuers)).Msg("Token validator updated with the installed issuers")
	}
}
