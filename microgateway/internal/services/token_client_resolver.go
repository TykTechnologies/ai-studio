package services

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TokenClientResolver asks the control plane about a token client the edge
// cannot serve from its binding table and database (TAS-51): an App for an
// unbound client (auto-provisioning), or the App of a bound one the edge
// does not hold yet (*grpc.SimpleEdgeClient).
type TokenClientResolver interface {
	ProvisionTokenClient(ctx context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error)
}

// How long an answer about a client is kept, so a client is not asked
// about on every request.
const (
	// A client whose App awaits approval is asked about again at most this
	// often (or at once when the approval setting changes): until then it is
	// refused without asking. Approving it brings its binding.
	tokenClientPendingTTL = 10 * time.Minute
	// A refused client (no mapping matched, auto-provisioning off on the
	// hub, a hub that does not resolve clients).
	tokenClientRefusedTTL = time.Minute
	// The hub could not be asked; asked again soon.
	tokenClientErrorTTL = 10 * time.Second
	// A client the hub resolved is served on its word only to bridge the
	// push of its binding (debounced a second on the hub), and only while
	// the binding table is unchanged since the hub was asked. Then the
	// table decides, so a revocation takes effect within the push. A client
	// revoked before its binding was ever pushed does not change the table;
	// it is refused within this bound (criterion 6), when the hub is asked
	// again.
	tokenClientReadyTTL = time.Second
	// defaultProvisionTimeout bounds the call when the settings give none.
	defaultProvisionTimeout = 10 * time.Second
	// tokenClientAnswersMax bounds the answers kept; expired ones are
	// dropped first.
	tokenClientAnswersMax = 10000
)

// tokenClientAnswer is the hub's last answer about a client.
type tokenClientAnswer struct {
	status pb.ProvisionTokenClientResponse_Status
	appID  uint32
	until  time.Time
	// requireApproval is the approval setting the answer was given under:
	// a pending client is asked about again once it changes.
	requireApproval bool
	// tableVersion is the binding table's version when the hub was asked:
	// a READY answer, or any answer about a client the table named, stands
	// only while no table has been applied since.
	tableVersion uint64
	// bound: the table named the client when the hub was asked.
	bound bool
	err   error
}

// tokenClients is the edge's side of ProvisionTokenClient.
type tokenClients struct {
	resolver TokenClientResolver

	// flights make the requests about one client share one resolution, so
	// the hub is asked once while they wait; other clients do not wait.
	flights singleflight.Group

	mu      sync.RWMutex
	answers map[tokenbinding.Key]tokenClientAnswer
	// present holds Apps known to be in the database as of generation gen.
	present map[uint32]bool
	gen     uint64
}

func (c *tokenClients) answer(key tokenbinding.Key, now time.Time) (tokenClientAnswer, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	a, ok := c.answers[key]
	if !ok || now.After(a.until) {
		return tokenClientAnswer{}, false
	}
	return a, true
}

func (c *tokenClients) remember(key tokenbinding.Key, a tokenClientAnswer, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.answers == nil {
		c.answers = map[tokenbinding.Key]tokenClientAnswer{}
	}
	if len(c.answers) >= tokenClientAnswersMax {
		for k, old := range c.answers {
			if now.After(old.until) {
				delete(c.answers, k)
			}
		}
		if len(c.answers) >= tokenClientAnswersMax {
			c.answers = map[tokenbinding.Key]tokenClientAnswer{}
		}
	}
	c.answers[key] = a
}

// provisionSettings are the installed auto-provisioning settings.
func provisionSettings() (enabled, requireApproval bool, timeout time.Duration) {
	timeout = defaultProvisionTimeout
	snap := installedTokenAuth.Load()
	if snap == nil || snap.settings == nil {
		return false, false, timeout
	}
	s := snap.settings
	if s.ProvisionTimeoutSeconds > 0 {
		timeout = time.Duration(s.ProvisionTimeoutSeconds) * time.Second
	}
	return s.AutoProvisionEnabled, s.RequireApproval, timeout
}

// SetTokenClientResolver has the authenticator ask the control plane about
// token clients it cannot serve (an edge's client); without one an unbound
// client is refused and a bound one is served from the database only.
func (a *TokenAuthenticator) SetTokenClientResolver(r TokenClientResolver) {
	a.clients.resolver = r
}

// hasApp reports whether the App is in this edge's database. Both answers
// are kept for the configuration generation (any configuration write
// starts a new one), so a missing App is not looked up on every request.
func (a *TokenAuthenticator) hasApp(appID uint32) (bool, error) {
	if a.db == nil {
		return true, nil
	}
	c := &a.clients
	gen := database.ConfigGeneration()
	c.mu.RLock()
	held, seen := false, false
	if c.gen == gen && c.present != nil {
		held, seen = c.present[appID]
	}
	c.mu.RUnlock()
	if seen {
		return held, nil
	}
	var n int64
	if err := a.db.Model(&database.App{}).Where("id = ?", appID).Count(&n).Error; err != nil {
		return false, err
	}
	c.mu.Lock()
	if c.present == nil || c.gen < gen {
		c.present, c.gen = map[uint32]bool{}, gen
	}
	if c.gen == gen { // not when a newer generation is kept already
		c.present[appID] = n > 0
	}
	c.mu.Unlock()
	return n > 0, nil
}

// appStored records an App just stored from the control plane. The
// generation is moved on first, after the store's commit: a lookup that
// ran during the store (and found nothing) recorded its answer under an
// older generation, so it cannot hide the App.
func (a *TokenAuthenticator) appStored(appID uint32) {
	database.BumpConfigGeneration()
	c := &a.clients
	gen := database.ConfigGeneration()
	c.mu.Lock()
	if c.present == nil || c.gen < gen {
		c.present, c.gen = map[uint32]bool{}, gen
	}
	if c.gen == gen {
		c.present[appID] = true
	}
	c.mu.Unlock()
}

// cachedAnswer is the kept answer about the client, if it still holds
// (ok): the App to serve, or err to refuse it. Without one (ok false) the
// control plane is asked.
func (a *TokenAuthenticator) cachedAnswer(res *tokenauth.Result, key tokenbinding.Key, bound, requireApproval bool) (appID uint32, ok bool, err error) {
	ans, found := a.clients.answer(key, time.Now())
	if !found {
		return 0, false, nil
	}
	version := a.bindings.Version()
	// A pending or refused answer about a client the table did not name
	// holds while it still does not, and not once it does (approved, bound
	// since): the hub is asked. One given while the table named it holds
	// only while the table is unchanged (not once the binding is removed),
	// so a bound client whose App the hub refuses is not asked about on
	// every request.
	holds := ans.status == pb.ProvisionTokenClientResponse_READY ||
		(!ans.bound && !bound) || (ans.bound && ans.tableVersion == version)
	if !holds ||
		(ans.status == pb.ProvisionTokenClientResponse_PENDING && ans.requireApproval != requireApproval) {
		return 0, false, nil
	}
	switch ans.status {
	case pb.ProvisionTokenClientResponse_READY:
		if ans.tableVersion != version {
			return 0, false, nil // the table changed since: the hub is asked again
		}
		if held, err := a.hasApp(ans.appID); err == nil && held {
			return ans.appID, true, nil
		}
		return 0, false, nil
	case pb.ProvisionTokenClientResponse_PENDING:
		return 0, true, &tokenauth.RefusalError{Reason: tokenauth.ReasonPendingApproval, IssuerSlug: res.IssuerSlug}
	default:
		return 0, true, &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownClient, IssuerSlug: res.IssuerSlug, Err: ans.err}
	}
}

// resolveClient answers for a validated token whose client the binding
// table does not name (bound false), or names as an App this edge does not
// hold (bound true, appID): it asks the control plane, once per client at a
// time, and keeps the answer for a while. It returns the App to serve, or
// a refusal.
func (a *TokenAuthenticator) resolveClient(ctx context.Context, res *tokenauth.Result, key tokenbinding.Key, bound bool, appID uint32) (uint32, error) {
	refuse := func(reason tokenauth.Reason, err error) (uint32, error) {
		return 0, &tokenauth.RefusalError{Reason: reason, IssuerSlug: res.IssuerSlug, Err: err}
	}
	c := &a.clients
	enabled, requireApproval, timeout := provisionSettings()
	if c.resolver == nil {
		if bound {
			// The proxy refuses it (unknown_client) if the App is missing.
			return appID, nil
		}
		return refuse(tokenauth.ReasonUnknownClient, nil)
	}
	if !bound && (!enabled || len(res.Permissions) == 0) {
		return refuse(tokenauth.ReasonUnknownClient, nil)
	}

	// A kept answer needs no flight.
	if id, ok, err := a.cachedAnswer(res, key, bound, requireApproval); ok {
		return id, err
	}
	flight := fmt.Sprintf("%d\x00%s\x00%s", key.IssuerID, key.TenantID, key.ClientID)
	// The resolution runs to its own timeout (detached from any one
	// request, so its answer is kept for the others); a request that ends
	// meanwhile stops waiting for it at once.
	ch := c.flights.DoChan(flight, func() (any, error) {
		return a.resolveClientOnce(ctx, res, key, requireApproval, timeout)
	})
	select {
	case r := <-ch:
		if r.Err != nil {
			return 0, r.Err
		}
		return r.Val.(uint32), nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// resolveClientOnce is resolveClient's one resolution for the client.
func (a *TokenAuthenticator) resolveClientOnce(ctx context.Context, res *tokenauth.Result, key tokenbinding.Key, requireApproval bool, timeout time.Duration) (uint32, error) {
	refuse := func(reason tokenauth.Reason, err error) (uint32, error) {
		return 0, &tokenauth.RefusalError{Reason: reason, IssuerSlug: res.IssuerSlug, Err: err}
	}
	c := &a.clients
	// A request just resolved it, or its binding arrived meanwhile.
	b, bound := a.bindings.Lookup(key.IssuerID, key.TenantID, key.ClientID)
	if bound {
		if b.Off {
			return 0, &clientOffError{b.AppID}
		}
		if held, err := a.hasApp(b.AppID); err != nil {
			return 0, err
		} else if held {
			return b.AppID, nil
		}
	}
	// Another request's answer, kept meanwhile.
	if id, ok, err := a.cachedAnswer(res, key, bound, requireApproval); ok {
		return id, err
	}

	// Read before asking, so a table change while the hub answers (a
	// revocation) voids the answer.
	tableVersion := a.bindings.Version()
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
	defer cancel()
	resp, err := c.resolver.ProvisionTokenClient(callCtx, &pb.ProvisionTokenClientRequest{
		IssuerId: key.IssuerID, TenantId: key.TenantID, ClientId: key.ClientID, Permissions: res.Permissions,
	})
	// Kept answers run from when the hub answered, so a slow answer is
	// not kept already expired.
	now := time.Now()
	if err != nil {
		ttl := tokenClientErrorTTL
		if status.Code(err) == codes.Unimplemented {
			// A control plane that predates auto-provisioning.
			ttl = tokenClientRefusedTTL
		}
		log.Warn().Err(err).Uint32("issuer_id", key.IssuerID).Str("client_id", key.ClientID).
			Msg("Token auth: the control plane could not resolve a token client")
		c.remember(key, tokenClientAnswer{status: pb.ProvisionTokenClientResponse_REFUSED, until: now.Add(ttl), err: err, bound: bound, tableVersion: tableVersion}, now)
		return refuse(tokenauth.ReasonUnknownClient, err)
	}

	switch resp.Status {
	case pb.ProvisionTokenClientResponse_READY:
		if resp.App == nil || resp.AppId == 0 {
			err := errors.New("the control plane resolved the client without its App")
			c.remember(key, tokenClientAnswer{status: pb.ProvisionTokenClientResponse_REFUSED, until: now.Add(tokenClientErrorTTL), err: err, bound: bound, tableVersion: tableVersion}, now)
			return refuse(tokenauth.ReasonUnknownClient, err)
		}
		if err := storePulledApp(a.db, resp.App); errors.Is(err, errNoAppStore) {
			// Without a database the App could not be served.
			c.remember(key, tokenClientAnswer{status: pb.ProvisionTokenClientResponse_REFUSED, until: now.Add(tokenClientRefusedTTL), err: err, bound: bound, tableVersion: tableVersion}, now)
			return refuse(tokenauth.ReasonUnknownClient, err)
		} else if err != nil {
			return 0, err
		}
		a.appStored(resp.AppId)
		if resp.Agent {
			a.bindings.noteAgentApp(resp.AppId)
		}
		c.remember(key, tokenClientAnswer{status: resp.Status, appID: resp.AppId, until: now.Add(tokenClientReadyTTL), tableVersion: tableVersion}, now)
		log.Info().Uint32("app_id", resp.AppId).Uint32("issuer_id", key.IssuerID).Str("client_id", key.ClientID).
			Msg("Token auth: the control plane resolved a token client")
		return resp.AppId, nil
	case pb.ProvisionTokenClientResponse_PENDING:
		c.remember(key, tokenClientAnswer{status: resp.Status, until: now.Add(tokenClientPendingTTL), requireApproval: requireApproval, bound: bound, tableVersion: tableVersion}, now)
		return refuse(tokenauth.ReasonPendingApproval, nil)
	default:
		err := errors.New(resp.Reason)
		c.remember(key, tokenClientAnswer{status: resp.Status, until: now.Add(tokenClientRefusedTTL), err: err, bound: bound, tableVersion: tableVersion}, now)
		return refuse(tokenauth.ReasonUnknownClient, err)
	}
}

// fetchAgentApp gets an agent's App, which this edge does not hold, from the
// control plane and stores it, with resolveClient's limits: one question per
// App at a time, and an answer that brought no App is kept for a while. nil
// means that the App is stored. The control plane's refusal is invalid_token,
// as is the lack of a control plane; one that cannot answer is a retryable
// 503. The caller has checked that the control plane lists the agent as live.
func (a *TokenAuthenticator) fetchAgentApp(ctx context.Context, appID uint) error {
	c := &a.clients
	if c.resolver == nil {
		return refuseWorkload(tokenauth.ReasonUnboundSPIFFEID, fmt.Sprintf("the agent App %d is not on this gateway", appID))
	}
	// No issuer: the key of no client.
	key := tokenbinding.Key{ClientID: fmt.Sprintf("agent App %d", appID)}
	kept := func() error {
		if ans, ok := c.answer(key, time.Now()); ok && ans.tableVersion == a.bindings.Version() {
			return ans.err
		}
		return nil
	}
	if err := kept(); err != nil {
		return err
	}
	_, _, timeout := provisionSettings()
	ch := c.flights.DoChan(key.ClientID, func() (any, error) {
		// A request just fetched it, or was just refused.
		if held, err := a.hasApp(uint32(appID)); err != nil {
			return nil, fmt.Errorf("the agent App %d could not be looked up: %w: %w", appID, coresvc.ErrCredentialCheckUnavailable, err)
		} else if held {
			return nil, nil
		}
		if err := kept(); err != nil {
			return nil, err
		}
		tableVersion := a.bindings.Version()
		callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		ttl, err := a.fetchAgentAppOnce(callCtx, uint32(appID))
		if err != nil {
			now := time.Now()
			c.remember(key, tokenClientAnswer{status: pb.ProvisionTokenClientResponse_REFUSED, until: now.Add(ttl), tableVersion: tableVersion, err: err}, now)
			log.Warn().Err(err).Uint("app_id", appID).Msg("Token auth: could not get an agent's App from the control plane")
			return nil, err
		}
		log.Info().Uint("app_id", appID).Msg("Token auth: got an agent's App from the control plane")
		return nil, nil
	})
	select {
	case r := <-ch:
		return r.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fetchAgentAppOnce is fetchAgentApp's question; ttl is how long an error is
// kept.
func (a *TokenAuthenticator) fetchAgentAppOnce(ctx context.Context, appID uint32) (ttl time.Duration, err error) {
	refused := func(why string) (time.Duration, error) {
		return tokenClientRefusedTTL, refuseWorkload(tokenauth.ReasonUnboundSPIFFEID, fmt.Sprintf("the agent App %d is not on this gateway: %s", appID, why))
	}
	resp, err := a.clients.resolver.ProvisionTokenClient(ctx, &pb.ProvisionTokenClientRequest{AgentAppId: appID})
	switch {
	case status.Code(err) == codes.Unimplemented:
		return refused("the control plane does not send Apps on demand")
	case err != nil:
		return tokenClientErrorTTL, fmt.Errorf("the agent App %d is not on this gateway, and the control plane could not be asked: %w: %w", appID, coresvc.ErrCredentialCheckUnavailable, err)
	case resp.Status != pb.ProvisionTokenClientResponse_READY:
		return refused(resp.Reason)
	case resp.App == nil || resp.App.Id != appID:
		return tokenClientErrorTTL, fmt.Errorf("the agent App %d is not on this gateway, and the control plane answered with another App or none: %w", appID, coresvc.ErrCredentialCheckUnavailable)
	}
	if err := storePulledApp(a.db, resp.App); err != nil {
		return tokenClientErrorTTL, fmt.Errorf("the agent App %d could not be stored: %w: %w", appID, coresvc.ErrCredentialCheckUnavailable, err)
	}
	// Not noteAgentApp: the control plane's agent list has it already and
	// decides, also once it no longer does.
	a.appStored(appID)
	return 0, nil
}
