package grpc

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/warnlimit"
	"github.com/TykTechnologies/midsommar/v2/services"
	svctokenauth "github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TokenUserResolver resolves verified token subjects to Studio users
// (services.Service.ResolveTokenUser, identity contract R12).
type TokenUserResolver interface {
	ResolveTokenUser(ctx context.Context, req services.TokenUserRequest) (*services.TokenUserResult, error)
}

// TokenUserValidator validates the token an edge sends with a request to
// provision a user, against the hub's own configuration of its issuer
// (Enterprise).
type TokenUserValidator = svctokenauth.UserTokenValidator

// tokenUserProvisionTimeout bounds one request: the token's validation
// (its issuer's keys may be fetched) and the resolution.
const tokenUserProvisionTimeout = 30 * time.Second

// tokenUserProvisionsMax bounds the requests handled at once on this
// replica; more are dropped (the edge asks again after a while).
const tokenUserProvisionsMax = 8

// tokenUserProvisioner is what this replica provisions users with.
type tokenUserProvisioner struct {
	users  TokenUserResolver
	tokens TokenUserValidator
	slots  chan struct{}
	// syncs bounds SyncTokenUser's requests, on which edges wait: apart
	// from slots, which a slow identity provider may fill.
	syncs chan struct{}
	// reports bounds those on which none waits (SyncTokenUserRequest.report).
	reports chan struct{}
	// faults limits how often a fault of SyncTokenUser is logged.
	faults warnlimit.Limiter
	// running holds the subjects being provisioned, so the requests of
	// several edges for one subject run once.
	running sync.Map
}

// SetTokenUserResolver has this replica provision the users edges ask for
// (tokenauth.UserProvisionTopic, TAS-84 znqr.27): users resolves the
// subjects, after tokens has validated the token the edge sent. Without
// both the requests are dropped, and the subjects stay not provisioned:
// a user is never created from claims the hub has not verified.
func (s *ControlServer) SetTokenUserResolver(users TokenUserResolver, tokens TokenUserValidator) {
	if users == nil || tokens == nil {
		s.tokenUserProvision.Store(nil)
		return
	}
	s.tokenUserProvision.Store(&tokenUserProvisioner{users: users, tokens: tokens, slots: make(chan struct{}, tokenUserProvisionsMax),
		syncs: make(chan struct{}, tokenUserSyncsMax), reports: make(chan struct{}, tokenUserReportsMax)})
}

// handleTokenUserProvisionFrame handles an edge's request to provision a
// user. It is taken off the edge's stream before the event bus: the token
// it carries reaches no plugin, webhook or other replica. An edge in an
// unlicensed namespace gets no issuers or user links, so its requests are
// dropped too (as ProvisionTokenClient refuses it).
func (s *ControlServer) handleTokenUserProvisionFrame(edgeID, namespace string, payload []byte) {
	p := s.tokenUserProvision.Load()
	if p == nil {
		logger.Log.Debug().Str("edge_id", edgeID).Msg("Token user provisioning: not available on this control plane; request dropped")
		return
	}
	if !s.namespaceLicensed(namespace) {
		logger.Log.Warn().Str("edge_id", edgeID).Str("namespace", namespace).Msg("Token user provisioning: request from an edge in an unlicensed namespace; dropped")
		return
	}
	var req tokenauth.UserProvisionRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		logger.Log.Warn().Str("edge_id", edgeID).Msg("Token user provisioning: unreadable request from an edge")
		return
	}
	select {
	case p.slots <- struct{}{}:
	default:
		logger.Log.Warn().Str("edge_id", edgeID).Uint("issuer_id", req.IssuerID).Msg("Token user provisioning: busy; request dropped")
		return
	}
	go func() {
		defer func() { <-p.slots }()
		s.provisionTokenUser(p, edgeID, req)
	}()
}

// provisionTokenUser handles an edge's request to provision a user for the
// subject of a token. The hub validates the token itself, against its own
// configuration of the issuer, which must have just-in-time provisioning
// on; the subject, email, name and groups are read from the claims it
// verified, never from the edge. Only an unlinked subject is resolved: an
// edge asks because it holds no link, and a subject linked here already
// reaches it with the next table. So a request never changes a linked user
// (its groups follow the claims only on the hub's own resolutions).
// Whether a user is created is ResolveTokenUser's decision (the account
// rules); it audits the creation.
func (s *ControlServer) provisionTokenUser(p *tokenUserProvisioner, edgeID string, req tokenauth.UserProvisionRequest) {
	token := tokenauth.BearerToken(req.Token)
	if req.IssuerID == 0 || token == "" {
		return
	}
	log := logger.Log.With().Str("edge_id", edgeID).Uint("issuer_id", req.IssuerID).Logger()
	var issuer models.TokenIssuer
	if err := s.db.First(&issuer, req.IssuerID).Error; err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			log.Warn().Err(err).Msg("Token user provisioning: could not read the issuer")
		}
		return
	}
	if !issuer.Enabled || !issuer.JITProvisioning {
		log.Debug().Msg("Token user provisioning: the issuer is disabled or has just-in-time provisioning off")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), tokenUserProvisionTimeout)
	defer cancel()
	res, err := p.tokens.ValidateUserToken(ctx, token, req.IssuerID)
	if err != nil {
		log.Warn().Str("reason", string(tokenauth.ReasonOf(err))).Msg("Token user provisioning: the hub refused the token an edge sent; no user is provisioned")
		return
	}
	if res == nil || res.IssuerID != req.IssuerID {
		log.Warn().Msg("Token user provisioning: the token is not the issuer's; no user is provisioned")
		return
	}
	if unproven, err := unprovenAgent(s.db.WithContext(ctx), res); err != nil {
		log.Warn().Err(err).Msg("Token user provisioning: could not read whether the token's client is an agent; no user is provisioned")
		return
	} else if unproven {
		log.Warn().Str("reason", string(tokenauth.ReasonAgentUnproven)).Str("client_id", res.UnprovenAgent.ClientID).Str("detail", res.UnprovenAgent.Detail).
			Msg("Token user provisioning: the token lacks the claims that identify its agent; it is refused")
		return
	}
	subject, ok := tokenauth.UserSubject(res.Identity, res.ClientID)
	if !ok {
		log.Info().Msg("Token user provisioning: the token has no verified user subject")
		return
	}

	key := struct {
		issuer  uint
		subject string
	}{req.IssuerID, subject}
	if _, busy := p.running.LoadOrStore(key, true); busy {
		return
	}
	defer p.running.Delete(key)

	if _, err := models.FindExternalIdentity(s.db, req.IssuerID, subject); err == nil {
		log.Debug().Msg("Token user provisioning: the subject is linked already; edges get the link with the token binding table")
		return
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		log.Warn().Err(err).Msg("Token user provisioning: could not read the subject's link")
		return
	}
	issuer.ApplyDefaults()
	r, err := p.users.ResolveTokenUser(ctx, tokenUserRequest(&issuer, subject, res))
	switch {
	case err != nil:
		log.Error().Err(err).Msg("Token user provisioning failed")
	case r.Status == services.TokenUserResolved && r.Created:
		log.Info().Uint("user_id", r.User.ID).Msg("Token user provisioned at an edge's request")
	case r.Status != services.TokenUserResolved:
		log.Info().Str("reason", r.Reason).Msg("Token user not provisioned at an edge's request")
	}
}

// unprovenAgent reports whether res is refused as the edge does it: its client
// is bound as an Entra agent of the issuer, whatever tenant the binding names,
// and the token lacks the claims that identify the agent
// (tokenauth.UnprovenAgent). The bindings that count are those edges get: the
// approved ones of agent Apps (snapshotAgentApps), here of any namespace.
func unprovenAgent(db *gorm.DB, res *tokenauth.Result) (bool, error) {
	if res.UnprovenAgent == nil {
		return false, nil
	}
	var n int64
	err := db.Model(&models.AppTokenBinding{}).
		Joins("JOIN apps ON apps.id = app_token_bindings.app_id AND apps.deleted_at IS NULL AND apps.kind = ?", models.AppKindAgent).
		Where("app_token_bindings.kind = ? AND app_token_bindings.issuer_id = ? AND app_token_bindings.client_id = ? AND app_token_bindings.approval_status = ?",
			models.AppBindingEntraAgent, res.IssuerID, res.UnprovenAgent.ClientID, models.TokenBindingApproved).Count(&n).Error
	return n > 0, err
}

// tokenUserRequest is the request to resolve subject from a token of issuer
// (its defaults applied) that the hub has validated.
func tokenUserRequest(issuer *models.TokenIssuer, subject string, res *tokenauth.Result) services.TokenUserRequest {
	groups := tokenauth.GroupsOf(res, issuer.GroupsClaim)
	return services.TokenUserRequest{
		IssuerID:   issuer.ID,
		Subject:    subject,
		Email:      strings.TrimSpace(tokenauth.ClaimText(res.Claims, issuer.EmailClaim)),
		Name:       strings.TrimSpace(tokenauth.ClaimText(res.Claims, issuer.NameClaim)),
		Groups:     groups.Values,
		KeepGroups: groups.Keep,
		IssuedAt:   groups.IssuedAt,
	}
}
