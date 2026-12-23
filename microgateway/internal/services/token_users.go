package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/rs/zerolog/log"
)

// Tokens that act as their user (TAS-84 znqr.27, identity contract R12).
//
// A validated token whose client the binding table does not name, and
// whose verified subject is linked to a Studio user (the token user links
// the control plane sends with the table, token_user_links.go), is that
// user's own access: it follows the rules of the user's personal key
// (resolveMemberApp): the user's project member App in the project
// X-Tyk-Project names, or in the user's default project, charged and
// attributed to the user. A client the table names keeps its App (TAS-51);
// an asserted subject and a client id are never a user.
//
// A verified subject with no link here (or linked to a user with no
// project member App) is refused with subject_not_provisioned (403),
// unless the unbound client is auto-provisioned an App (TAS-51) instead.
// When its issuer has just-in-time provisioning on, the edge also asks the
// hub to provision the user (tokenauth.UserProvisionTopic, with the token,
// which the hub validates itself), once per subject per
// userProvisionInterval; the hub creates and links it, and the link reaches
// this edge with the table. The client's retry then succeeds once the user
// has a project member App the edge may serve; until then the subject
// stays not provisioned here.
//
// Whether the membership is active is read off the edge's synced credential
// list, as for personal keys, so an edge without full credential sync
// (EDGE_CREDENTIAL_SYNC=full) refuses these tokens with
// user_tokens_unavailable, and one whose list is not current answers a
// retryable 503 (userTokensReady).
//
// A client bound to an agent App acts for the user its verified subject is
// linked to (bound, TAS-84 znqr.25), member App or not. So does an unbound
// client's token whose verified actor is bound to one (actorApp): it runs as
// that agent, not as the user's own access. An unlinked subject is refused,
// and asked about, the same way.

// userProvisionInterval is how often the edge asks the hub to provision one
// subject: a client retrying while the user is created asks once.
const userProvisionInterval = 30 * time.Second

// userProvisionAsksMax bounds the subjects remembered. At the bound the
// subjects asked about longer than userProvisionInterval ago are dropped;
// if every one is that recent (a burst of more new subjects in 30 s), all
// are, and the hub's per-subject dedupe and slots bound the requests.
const userProvisionAsksMax = 10000

// userProvisionAsks is when the edge last asked about each subject.
type userProvisionAsks struct {
	mu   sync.Mutex
	last map[userLinkKey]time.Time
}

// due reports whether the subject may be asked about now, and records it.
func (u *userProvisionAsks) due(k userLinkKey, now time.Time) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if t, ok := u.last[k]; ok && now.Sub(t) < userProvisionInterval {
		return false
	}
	if u.last == nil || len(u.last) >= userProvisionAsksMax {
		next := map[userLinkKey]time.Time{}
		for key, t := range u.last {
			if now.Sub(t) < userProvisionInterval {
				next[key] = t
			}
		}
		if len(next) >= userProvisionAsksMax {
			next = map[userLinkKey]time.Time{}
		}
		u.last = next
	}
	u.last[k] = now
	return true
}

// SetUserProvisionRequester has the authenticator ask the hub, through
// request, to provision users for verified subjects it has none for
// (tokenauth.UserProvisionTopic; the edge client's RequestUserProvision,
// which writes on the control stream, never on the event bus). Without one
// it does not ask.
func (a *TokenAuthenticator) SetUserProvisionRequester(request func(tokenauth.UserProvisionRequest)) {
	a.requestUser = request
}

// installedIssuer is the installed configuration of an issuer.
func installedIssuer(id uint) *pb.TokenIssuerConfig {
	snap := installedTokenAuth.Load()
	if snap == nil {
		return nil
	}
	for _, is := range snap.issuers {
		if uint(is.Id) == id {
			return is
		}
	}
	return nil
}

// tokenUser is the user a validated token's subject is linked to, under
// the key of the issuer this edge verified it against; ok false when it
// has none (no verified subject, no link, or a link made under another
// key of the issuer).
func (a *TokenAuthenticator) tokenUser(res *tokenauth.Result) (subject string, link UserLink, ok bool) {
	if res == nil {
		return "", UserLink{}, false
	}
	subject, ok = tokenauth.UserSubject(res.Identity, res.ClientID)
	if !ok || a.bindings == nil {
		return subject, UserLink{}, false
	}
	link, ok = a.bindings.LookupUser(uint32(res.IssuerID), subject)
	if !ok {
		return subject, UserLink{}, false
	}
	is := installedIssuer(res.IssuerID)
	if is == nil {
		return subject, UserLink{}, false
	}
	key := models.TokenIssuerLinkKey(is.IssuerUrl, is.SubjectClaim, is.Adapter)
	if key == "" || key != link.IssuerKey {
		log.Debug().Uint("issuer_id", res.IssuerID).Msg("Token auth: the subject's link was made under another key of its issuer; not a user here")
		return subject, UserLink{}, false
	}
	return subject, link, true
}

// SetCredentialSync gives the authenticator the edge's synced credential
// list; nil (the default) on an edge without full credential sync.
func (a *TokenAuthenticator) SetCredentialSync(list *CredentialSync) { a.credentials = list }

// userTokensReady reports whether this edge can tell at now if a user's
// membership is active: nil when its credential list may answer (Trusted).
// Without the list a suspended membership and one the edge knows nothing
// about look the same, so an edge that runs no full credential sync, or
// whose control plane does not offer it, refuses with
// projects.ErrUserTokensUnavailable; one whose list is past
// EDGE_CREDENTIAL_SYNC_MAX_AGE, or has not synced yet, answers
// coresvc.ErrCredentialCheckUnavailable (a retryable 503).
func (a *TokenAuthenticator) userTokensReady(now time.Time) error {
	list := a.credentials
	switch {
	case list == nil:
		if a.warnings.Allow("user-tokens-on-demand") {
			log.Warn().Str("code", string(projects.CodeUserTokensUnavailable)).
				Msg("Token auth: refusing tokens that act as their user: this edge validates credentials on demand; set EDGE_CREDENTIAL_SYNC=full (Enterprise) to serve them")
		}
		return projects.ErrUserTokensUnavailable
	case list.Trusted(now):
		return nil
	case list.Unavailable():
		if a.warnings.Allow("user-tokens-not-offered") {
			log.Warn().Str("code", string(projects.CodeUserTokensUnavailable)).
				Msg("Token auth: refusing tokens that act as their user: EDGE_CREDENTIAL_SYNC=full is set, but the control plane does not offer credential sync")
		}
		return projects.ErrUserTokensUnavailable
	}
	last := list.LastSuccess()
	if last.IsZero() {
		return fmt.Errorf("token acting as its user: %w: the credential list has not synced yet", coresvc.ErrCredentialCheckUnavailable)
	}
	return fmt.Errorf("token acting as its user: %w: the credential list last synced at %s, longer ago than EDGE_CREDENTIAL_SYNC_MAX_AGE",
		coresvc.ErrCredentialCheckUnavailable, last.UTC().Format(time.RFC3339))
}

// authenticateUser serves a token as its user: the user's member App in
// the project code names, or in the user's default project. A refusal is a
// *projects.Error; coresvc.ErrCredentialCheckUnavailable when the edge
// cannot tell right now (userTokensReady).
func (a *TokenAuthenticator) authenticateUser(ctx context.Context, res *tokenauth.Result, link UserLink, code string) (*TokenAuthentication, error) {
	if !installedPersonalKeysEnabled() {
		return nil, projects.ErrProjectNotAllowed.WithMessage("personal access is turned off")
	}
	if a.db == nil {
		return nil, projects.ErrProjectNotAllowed
	}
	if err := a.userTokensReady(a.now()); err != nil {
		return nil, err
	}
	app, err := resolveMemberApp(ctx, a.db, link.UserID, link.DefaultProjectID, code, "you have no default project")
	if err != nil {
		return nil, err
	}
	return &TokenAuthentication{
		AppID:   app.ID,
		Result:  res,
		UserID:  link.UserID,
		Project: &projects.Resolution{ProjectID: app.ProjectID, BudgetCode: app.ProjectCode},
	}, nil
}

// BoundRefusal is an identity refusal of a token that validated, with its
// client and identity and the App its client (or actor) is bound to (AppID 0:
// none), for the gateway's log and agent trace: an admin can tell
// which client's tokens are refused (a service-only issuer in subject_mode
// auto, whose app tokens name a sub other than the client, is refused as
// an unlinked user). Err is the refusal (an *authidentity.Error).
type BoundRefusal struct {
	ClientID   string
	AppID      uint
	IssuerSlug string
	Identity   *authidentity.IdentityContext
	Err        error
}

// refusedToken is the BoundRefusal of res's token for err.
func refusedToken(res *tokenauth.Result, appID uint, err error) *BoundRefusal {
	return &BoundRefusal{ClientID: res.ClientID, AppID: appID, IssuerSlug: res.IssuerSlug, Identity: res.Identity, Err: err}
}

func (e *BoundRefusal) Error() string { return e.Err.Error() }
func (e *BoundRefusal) Unwrap() error { return e.Err }

// notProvisioned is the refusal of a verified subject this edge has no user
// for. When its issuer has just-in-time provisioning on, the hub is asked
// to provision one (at most once per subject per userProvisionInterval),
// with the token: the hub validates it itself and reads the user's claims
// from it, so it never takes this edge's word for them.
//
// A subject linked under another key of its issuer (the issuer's URL,
// subject claim or adapter changed since) is not asked about: the hub
// provisions only unlinked subjects, so it would never succeed.
func (a *TokenAuthenticator) notProvisioned(res *tokenauth.Result, subject, credential string) error {
	if is := installedIssuer(res.IssuerID); is != nil && is.JitProvisioning && a.requestUser != nil &&
		!a.linkedElsewhere(res.IssuerID, subject) &&
		a.userAsks.due(userLinkKey{uint32(res.IssuerID), subject}, time.Now()) {
		a.requestUser(tokenauth.UserProvisionRequest{IssuerID: res.IssuerID, Token: tokenauth.BearerToken(credential)})
		log.Info().Uint("issuer_id", res.IssuerID).Str("issuer", res.IssuerSlug).
			Msg("Token auth: asked the control plane to provision a user for a verified subject")
	}
	return authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "no user is linked to the subject on this gateway")
}

// linkedElsewhere reports whether subject has a link of the issuer on this
// edge (tokenUser found it made under another key of the issuer).
func (a *TokenAuthenticator) linkedElsewhere(issuerID uint, subject string) bool {
	if a.bindings == nil {
		return false
	}
	_, ok := a.bindings.LookupUser(uint32(issuerID), subject)
	return ok
}

// installedPersonalKeysEnabled is the installed projects settings' personal
// keys switch, which turns a user's own access by token off with it.
func installedPersonalKeysEnabled() bool {
	s := installedProjectSettings.Load()
	return s != nil && s.PersonalKeysEnabled
}

// isUnknownClient reports whether err refuses a client as unknown (not
// bound, not provisioned), the case a verified subject answers instead.
func isUnknownClient(err error) bool {
	var r *tokenauth.RefusalError
	return errors.As(err, &r) && r.Reason == tokenauth.ReasonUnknownClient
}

// agentApp reports whether appID is an agent App. The binding table says
// so with the binding itself (TokenBindingTable.agent_apps), so a binding
// that arrives before the snapshot listing the agent is narrowed all the
// same; the snapshot's registry is asked too.
func (a *TokenAuthenticator) agentApp(appID uint32) bool {
	if a.bindings != nil && a.bindings.AgentApp(appID) {
		return true
	}
	return InstalledAgents().IsAgent(uint(appID))
}

// actorApp is the agent App that the verified actor of an unbound client's
// token is bound to (contract section 2, TAS-84 znqr.308), 0 when there is
// none. A suspended or revoked agent is refused; one whose App this edge
// does not hold is a retryable 503, never the user's own access, and so is
// any verified actor while the edge cannot read the agents it last held.
func (a *TokenAuthenticator) actorApp(res *tokenauth.Result) (uint32, error) {
	registry := InstalledAgents()
	agent, kind := registry.ActorAgent(agentregistry.Request{Identity: res.Identity, IssuerID: res.IssuerID, TenantID: res.TenantID})
	if agent != nil && !agent.Usable() {
		return 0, refusedToken(res, agent.AppID, agentSuspended(agent.AppID))
	}
	if registry.Unchecked() && res.Identity != nil && res.Identity.Actor.Verified() {
		return 0, fmt.Errorf("the token's actor may be an agent, and the agents this gateway last held cannot be read: %w", coresvc.ErrCredentialCheckUnavailable)
	}
	var appID uint32
	if agent != nil && kind != models.AppBindingTokenClient {
		appID = uint32(agent.AppID)
	} else if res.Identity != nil && res.Identity.Actor.Verified() {
		// An actor that is a client: the binding table decides, as for the
		// token's own client. It changes before the registry does.
		id, ok := a.bindings.Lookup(uint32(res.IssuerID), res.TenantID, res.Identity.Actor.ID)
		if ok && a.agentApp(id) {
			appID = id
		}
	}
	if appID == 0 {
		return 0, nil
	}
	held, err := a.hasApp(appID)
	if err != nil {
		return 0, err
	}
	if !held {
		return 0, fmt.Errorf("the acting agent's App %d is not on this gateway yet: %w", appID, coresvc.ErrCredentialCheckUnavailable)
	}
	return appID, nil
}

// bound serves a token whose client, or whose actor, is bound to appID. When
// that App is an agent and the token's verified subject is a user (not the
// client itself), the agent acts for the user (TAS-84 znqr.25, contract section
// 5): the subject must be linked to a user on this edge, or the token is
// refused with subject_not_provisioned (and the hub asked to provision the
// user, as for a token acting as its user); once linked, the request is
// the agent App's, narrowed to the user's entitlements. A token with no
// verified user subject (the agent's own, or one whose subject is only
// asserted, R12) is the agent App's own access.
func (a *TokenAuthenticator) bound(ctx context.Context, res *tokenauth.Result, appID uint32, credential string) (*TokenAuthentication, error) {
	auth := &TokenAuthentication{AppID: uint(appID), Result: res}
	if !a.agentApp(appID) {
		return auth, nil
	}
	subject, link, ok := a.tokenUser(res)
	if subject == "" {
		return auth, nil
	}
	if !ok {
		return nil, refusedToken(res, uint(appID), a.notProvisioned(res, subject, credential))
	}
	link, err := a.followGroups(ctx, res, link, credential)
	if err != nil {
		return nil, &BoundRefusal{ClientID: res.ClientID, AppID: uint(appID), IssuerSlug: res.IssuerSlug, Err: err}
	}
	auth.ForUserID = link.UserID
	return auth, nil
}
